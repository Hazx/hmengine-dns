// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"net/netip"
	"slices"
	"strings"
)

type policyLink = viewRef
type policyRange struct {
	Start  string `json:"start"`
	End    string `json:"end"`
	Before string `json:"before"`
	After  string `json:"after"`
	Count  uint64 `json:"count,omitempty"`
}

func policyRanges(a, b model.State, now int64) []policyRange {
	before, _ := a.AccessSnapshot().Compile()
	after, _ := b.AccessSnapshot().Compile()
	cuts := []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified()}
	for _, s := range []model.State{a, b} {
		for _, r := range s.Sources() {
			p, e := netip.ParsePrefix(r.CIDR)
			if e != nil || !r.Active(now) {
				continue
			}
			cuts = append(cuts, p.Masked().Addr())
			if end := endIP(p).Next(); end.IsValid() {
				cuts = append(cuts, end)
			}
		}
	}
	slices.SortFunc(cuts, netip.Addr.Compare)
	cuts = slices.Compact(cuts)
	var out []policyRange
	for i, lo := range cuts {
		hi := endIP(netip.PrefixFrom(lo, 0))
		if i+1 < len(cuts) && cuts[i+1].BitLen() == lo.BitLen() {
			hi = cuts[i+1].Prev()
		}
		x, _ := before.Source(lo, now)
		y, _ := after.Source(lo, now)
		if x == y {
			continue
		}
		labels := map[bool]string{true: "允许", false: "拒绝"}
		out = append(out, policyRange{lo.String(), hi.String(), labels[x], labels[y], ipv4Count(lo, hi)})
	}
	return out
}
func policyCovers(p model.Policy, name string) bool {
	switch p.Mode() {
	case "default":
		return true
	case "exact":
		return p.Suffix == name
	case "sub":
		return p.Suffix != name && model.Under(name, p.Suffix)
	}
	return model.Under(name, p.Suffix)
}
func policyLinks(s model.State, p model.Policy, limit int) []policyLink {
	var out []policyLink
	add := func(kind, view, name, detail, id string) {
		if len(out) < limit {
			out = append(out, policyLink{kind, view, name, detail, id})
		}
	}
	if p.Mode() == "source" {
		prefix, _ := netip.ParsePrefix(p.CIDR)
		for _, v := range s.Views {
			for _, raw := range v.CIDRs {
				n, _ := netip.ParsePrefix(raw)
				if n.Overlaps(prefix) {
					add("解析视图", v.Name, v.Name, raw, model.ViewKey(v))
				}
			}
		}
		return out
	}
	if p.Action == "forward" {
		add("上游组", p.View, p.Value, "按需转发", p.Value)
	}
	if p.View != "" {
		add("解析视图", p.View, p.View, "视图范围", s.ViewID(p.View))
	}
	intersects := func(name, view string, tree bool) bool {
		if p.View != "" && view != "" && p.View != view {
			return false
		}
		n := strings.TrimPrefix(strings.TrimPrefix(name, "**."), "*.")
		if strings.HasPrefix(name, "*.") && p.Mode() == "exact" && p.Suffix == n {
			return false
		}
		return policyCovers(p, n) || (tree || n != name) && model.Under(p.Suffix, n)
	}
	for _, r := range s.Blocks {
		if intersects(r.Name, r.View, false) {
			add("域名屏蔽", r.View, r.Name, r.Action, r.ID)
		}
		if len(out) >= limit {
			return out
		}
	}
	for _, z := range s.Zones {
		if intersects(z.Name, z.View, true) {
			add("解析区域", z.View, z.Name, zoneType(z), model.ZoneKey(z))
		}
	}
	for _, f := range s.Forwards {
		if intersects(f.Suffix, f.View, true) {
			add("条件转发", f.View, f.Suffix, f.Group, f.Group)
		}
	}
	for _, r := range s.Records {
		if intersects(r.Name, r.View, false) || r.Type == "CNAME" && intersects(model.Name(r.Value), r.View, false) {
			add("域名记录", r.View, r.Name, r.Type+" · "+r.Value, r.ID)
		}
		if len(out) >= limit {
			return out
		}
	}
	return out
}

// 批量预览只索引本次涉及的后缀。精确规则不扫描不相关的记录或屏蔽列表。
func policyCandidates(s model.State, sets ...[]model.Policy) func(model.Policy) model.State {
	wanted := map[string]bool{}
	for _, list := range sets {
		for _, r := range list {
			if r.CIDR == "" {
				wanted[r.Suffix] = true
			}
		}
	}
	if len(wanted) < 8 || len(s.Records)+len(s.Blocks) < 128 {
		return func(model.Policy) model.State { return s }
	}
	type bucket struct{ records, blocks []int }
	below := map[string]*bucket{}
	above := map[string]*bucket{}
	add := func(name string, i int, block bool) {
		n := strings.TrimPrefix(strings.TrimPrefix(name, "**."), "*.")
		index := func(dst map[string]*bucket, suffix string) {
			if dst[suffix] == nil {
				dst[suffix] = new(bucket)
			}
			x := dst[suffix]
			if block {
				x.blocks = append(x.blocks, i)
			} else {
				x.records = append(x.records, i)
			}
		}
		if n != name {
			index(above, n)
		}
		eachParent(n, func(parent string) bool {
			if wanted[parent] {
				index(below, parent)
			}
			return false
		})
	}
	for i, r := range s.Records {
		add(r.Name, i, false)
		if r.Type == "CNAME" {
			add(model.Name(r.Value), i, false)
		}
	}
	for i, b := range s.Blocks {
		add(b.Name, i, true)
	}
	return func(p model.Policy) model.State {
		if p.CIDR != "" || p.Suffix == "." {
			return s
		}
		refs := s
		refs.Records = nil
		refs.Blocks = nil
		var rs, bs []int
		collect := func(x *bucket) {
			if x != nil {
				rs = append(rs, x.records...)
				bs = append(bs, x.blocks...)
			}
		}
		collect(below[p.Suffix])
		eachParent(p.Suffix, func(parent string) bool { collect(above[parent]); return false })
		slices.Sort(rs)
		slices.Sort(bs)
		for _, i := range slices.Compact(rs) {
			refs.Records = append(refs.Records, s.Records[i])
		}
		for _, i := range slices.Compact(bs) {
			refs.Blocks = append(refs.Blocks, s.Blocks[i])
		}
		return refs
	}
}

type policyIssue struct {
	ID     string `json:"id"`
	Level  string `json:"level"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// 逐个检查前缀的起止边界即可识别多个更长前缀合并后的完整遮挡。
func usedSourceIDs(s model.State, now int64) map[string]bool {
	index, err := s.AccessSnapshot().Compile()
	found := map[string]bool{}
	if err != nil {
		return found
	}
	test := func(ip netip.Addr) {
		if ip.IsValid() {
			if _, r := index.Source(ip, now); r != nil {
				found[r.ID] = true
			}
		}
	}
	for _, r := range s.Sources() {
		if !r.Active(now) {
			continue
		}
		prefix, err := netip.ParsePrefix(r.CIDR)
		if err != nil {
			continue
		}
		test(prefix.Masked().Addr())
		test(endIP(prefix).Next())
	}
	return found
}
func checkPolicies(s model.State, now int64) []policyIssue {
	rows := append(s.Sources(), model.AccessIDs(s.Policies)...)
	var out []policyIssue
	add := func(p model.Policy, level, kind, msg string) {
		out = append(out, policyIssue{p.ID, level, kind, p.Label(), msg})
	}
	candidates := policyCandidates(s, rows)
	used := usedSourceIDs(s, now)
	if s.SourceAction() == "refuse" && !slices.ContainsFunc(rows, func(p model.Policy) bool { return p.CIDR != "" && p.Action == "allow" && used[p.ID] }) {
		out = append(out, policyIssue{"source-default", "warning", "全局拒绝", "来源默认动作", "没有有效的允许范围，所有查询都会被拒绝"})
	}
	seen := map[string]bool{}
	legacyGlobal := map[string]bool{}
	nets := map[netip.Prefix]model.Policy{}
	for _, r := range rows {
		if r.CIDR != "" && r.Active(now) {
			pr, _ := netip.ParsePrefix(r.CIDR)
			nets[pr] = r
		}
	}
	for _, p := range rows {
		k := policyKey(p)
		if seen[k] {
			add(p, "error", "范围冲突", "同一范围存在多条规则，请合并或删除重复项")
		}
		seen[k] = true
		if p.ExpiresAt != 0 && p.ExpiresAt <= now {
			add(p, "warning", "已到期", "续期或清理此规则")
			continue
		}
		if p.Disabled {
			continue
		}
		if p.ExpiresAt > 0 && p.ExpiresAt <= now+604800 {
			add(p, "warning", "即将到期", "将在 7 天内到期")
		}
		if p.CIDR != "" {
			n, _ := netip.ParsePrefix(p.CIDR)
			if !used[p.ID] {
				add(p, "warning", "完全遮挡", "该网段当前全部被更长前缀覆盖")
			}
			parent := s.SourceAction()
			where := "默认动作"
			for l := n.Bits() - 1; l >= 0; l-- {
				if v, ok := nets[netip.PrefixFrom(n.Addr(), l).Masked()]; ok {
					parent = v.Action
					where = v.CIDR
					break
				}
			}
			if p.Action == parent {
				add(p, "info", "相同动作", "当前与 "+where+" 的动作相同，请核对有效期")
			} else if where != "默认动作" {
				add(p, "info", "局部覆盖", "优先于 "+where)
			}
			if n.Bits() == 0 {
				add(p, "warning", "全范围", "覆盖整个地址族")
			}
			continue
		}
		if p.Suffix == "." && p.Match != "default" {
			add(p, "warning", "根域规则", "旧根域规则影响全部名称，建议改用默认动作")
		}
		if p.View != "" && !slices.ContainsFunc(s.Views, func(v model.View) bool { return v.Name == p.View && !v.Disabled }) {
			add(p, "warning", "视图失效", "引用的视图不存在或已停用")
		}
		if p.Action == "forward" && !slices.ContainsFunc(s.Groups, func(g model.Group) bool { return g.Name == p.Value && !g.Disabled }) {
			add(p, "error", "上游失效", "上游组不可用")
		}
		if p.Legacy && p.View != "" && legacyGlobal[p.Suffix] {
			add(p, "warning", "旧顺序遮挡", "较早的全部视图规则可能优先匹配")
		}
		if p.Legacy && p.View == "" {
			legacyGlobal[p.Suffix] = true
		}
		if p.Mode() == "default" && p.Action != "allow" {
			add(p, "warning", "默认限制", "未显式放行的名称可能无法解析")
		}
		if p.Action != "allow" || len(s.Blocks) > 0 {
			links := policyLinks(candidates(p), p, 20)
			kinds := map[string]bool{}
			for _, l := range links {
				if !kinds[l.Kind] && l.Kind != "解析视图" && l.Kind != "上游组" {
					add(p, "info", "范围相交", l.Kind+" · "+l.Name+"，请通过匹配检查核实")
					kinds[l.Kind] = true
				}
			}
		}
	}
	return out
}
func (b *Backend) policyMatch(s model.State, q policyRequest, compare bool, now int64) ([]any, error) {
	if len(q.IPs) == 0 {
		q.IPs = []string{""}
	}
	if len(q.Names) == 0 {
		q.Names = []string{""}
	}
	if len(q.Types) == 0 {
		q.Types = []string{"A"}
	}
	views := []string{""}
	if compare {
		views = q.Views
		if len(views) == 0 {
			views = []string{""}
			for _, v := range s.Views {
				if !v.Disabled {
					views = append(views, v.Name)
				}
			}
		}
		for _, v := range views {
			if v != "" && !slices.ContainsFunc(s.Views, func(x model.View) bool { return x.Name == v && !x.Disabled }) {
				return nil, errors.New("请选择已启用的视图")
			}
		}
	}
	if len(q.IPs) > 100 || len(q.Names) > 100 || len(q.Types) > 9 || len(views) > 100 || len(q.IPs)*len(q.Names)*len(q.Types)*len(views) > 100 {
		return nil, errors.New("每次最多模拟 100 个组合")
	}
	acl, e := s.AccessSnapshot().Compile()
	if e != nil {
		return nil, e
	}
	sources, rules := s.Sources(), model.AccessIDs(s.Policies)
	out := []any{}
	for _, raw := range q.IPs {
		allowed, view, srcID := true, "", ""
		var candidates []policyLink
		if raw != "" {
			ip, e := netip.ParseAddr(strings.TrimSpace(raw))
			if e != nil || ip.Zone() != "" {
				return nil, fmt.Errorf("无效来源地址 %s", raw)
			}
			ip = ip.Unmap()
			ok, p := acl.Source(ip, now)
			allowed = ok
			view = acl.View(ip)
			if p != nil {
				srcID = p.ID
			}
			for _, r := range sources {
				n, _ := netip.ParsePrefix(r.CIDR)
				if n.Contains(ip) {
					why := "更长前缀优先"
					if !r.Active(now) {
						why = "已停用或到期"
					} else if r.ID == srcID {
						why = "命中"
					}
					candidates = append(candidates, policyLink{"来源", "", r.Label(), why, r.ID})
				}
			}
		}
		if !compare {
			views[0] = view
		}
		for _, name := range q.Names {
			for _, typ := range q.Types {
				typ = strings.ToUpper(strings.TrimSpace(typ))
				if name == "" && raw == "" {
					return nil, errors.New("请填写 IP 或查询域名")
				}
				var traces []any
				if allowed && name != "" {
					traces, e = b.Engine.PreviewViews(s, name, typ, views)
					if e != nil {
						return nil, e
					}
				}
				for i, v := range views {
					item := map[string]any{"source": raw, "view": v, "actual_view": view, "source_id": srcID, "allowed": allowed, "name": name, "type": typ, "candidates": candidates}
					if len(traces) > 0 {
						item["trace"] = traces[i]
						normalized, _ := model.RoutingSuffix(name)
						t := dns.StringToType[typ]
						winner := acl.Domain(normalized, v, t, now)
						list := slices.Clone(candidates)
						for _, r := range rules {
							if !policyCovers(r, normalized) {
								continue
							}
							why := "范围、视图、类型或旧顺序优先级较低"
							switch {
							case !r.Active(now):
								why = "已停用或到期"
							case r.View != "" && r.View != v:
								why = "视图不符"
							case !r.Applies(t):
								why = "查询类型不符"
							case winner != nil && winner.ID == r.ID:
								why = "域名候选首选，屏蔽优先"
							}
							list = append(list, policyLink{"域名", r.View, r.Label(), why, r.ID})
						}
						item["candidates"] = list
					}
					out = append(out, item)
				}
			}
		}
	}
	return out, nil
}
