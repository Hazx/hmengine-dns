// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
)

type viewRef struct {
	Kind   string `json:"kind"`
	View   string `json:"view"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Target string `json:"target,omitempty"`
}

func sortRefs(list []viewRef) {
	slices.SortFunc(list, func(a, b viewRef) int {
		return cmp.Or(cmp.Compare(a.View, b.View), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Target, b.Target), cmp.Compare(a.Detail, b.Detail))
	})
}
func viewReferences(s model.State) map[string][]viewRef {
	refs := map[string][]viewRef{}
	add := func(kind, view, name, detail, target string) {
		refs[view] = append(refs[view], viewRef{kind, view, name, detail, target})
	}
	for _, r := range s.Records {
		add("域名记录", r.View, r.Name, r.Type+" · "+r.Value, r.ID)
	}
	for _, z := range s.Zones {
		add("解析区域", z.View, z.Name, zoneType(z), model.ZoneKey(z))
	}
	for _, r := range s.Blocks {
		act := "屏蔽"
		if r.Action == "allow" {
			act = "例外"
		}
		if r.Disabled {
			act += " · 已停用"
		}
		add("域名屏蔽", r.View, r.Name, act, r.ID)
	}
	for _, f := range s.Forwards {
		add("条件转发", f.View, f.Suffix, f.Group, f.Group)
	}
	for _, p := range s.Policies {
		add("访问策略", p.View, p.Suffix, p.Action, "")
	}
	return refs
}

type viewEntry struct {
	model.ViewSnapshot
	Records    int `json:"records"`
	Zones      int `json:"zones"`
	References int `json:"references"`
	Conflicts  int `json:"conflicts"`
}

func viewList(s model.State) any {
	items := model.ViewSnapshots(s.Views)
	rows := make([]viewEntry, 0, len(items))
	counts := map[string]viewEntry{}
	add := func(name string, record, zone int) {
		c := counts[name]
		c.References++
		c.Records += record
		c.Zones += zone
		counts[name] = c
	}
	for _, r := range s.Records {
		add(r.View, 1, 0)
	}
	for _, z := range s.Zones {
		add(z.View, 0, 1)
	}
	for _, r := range s.Blocks {
		add(r.View, 0, 0)
	}
	for _, r := range s.Forwards {
		add(r.View, 0, 0)
	}
	for _, r := range s.Policies {
		add(r.View, 0, 0)
	}
	segments := viewSegments(s, s)
	_, issues := viewNetworks(s, segments, "")
	for _, v := range issues {
		c := counts[v.View]
		c.Conflicts++
		counts[v.View] = c
	}
	item := func(v model.ViewSnapshot) viewEntry {
		c := counts[v.Name]
		c.ViewSnapshot = v
		return c
	}
	for _, v := range items {
		rows = append(rows, item(v))
	}
	return map[string]any{"samples": sampleSources(segments), "views": rows, "default": item(model.ViewSnapshot{}), "revision": s.Revision, "dns_revision": s.DNSRevision}
}

func checkViews(s model.State, now int64) []viewIssue {
	_, issues := viewNetworks(s, viewSegments(s, s), "")
	refs := viewReferences(s)
	known := map[string]bool{"": true}
	for _, v := range s.Views {
		known[v.Name] = true
		n := len(refs[v.Name])
		if n == 0 {
			issues = append(issues, viewIssue{"warn", "无关联配置", v.Name, "", "该视图仍会影响后续来源匹配", ""})
		}
		if v.Disabled && n > 0 {
			issues = append(issues, viewIssue{"warn", "停用仍有引用", v.Name, "", fmt.Sprintf("保留 %d 项配置，不参与来源匹配", n), ""})
		}
	}
	for view, objects := range refs {
		if !known[view] {
			issues = append(issues, viewIssue{"error", "无效引用", view, "", fmt.Sprintf("%d 项配置的视图不存在", len(objects)), ""})
		}
	}
	// 按名称集合核对覆盖关系，不把同名不同视图的正常差异当成解析失败。
	sets := recordSets(s, now)
	first := map[string]string{}
	for _, r := range s.Records {
		if !recordActive(r, now) {
			continue
		}
		if _, ok := first[r.Name]; !ok {
			first[r.Name] = r.View
		}
	}
	seen := map[[2]string]bool{}
	for _, r := range s.Records {
		k := [2]string{r.View, r.Name}
		if seen[k] || !recordActive(r, now) {
			continue
		}
		seen[k] = true
		base := first[r.Name]
		if len(sets[[2]string{"", r.Name}]) > 0 {
			base = ""
		}
		if base == r.View {
			continue
		}
		baseTypes, values := map[string]bool{}, map[[2]string]bool{}
		for _, x := range sets[[2]string{base, r.Name}] {
			baseTypes[x.Type] = true
			values[[2]string{x.Type, x.Value}] = true
		}
		different := len(values) != len(sets[k])
		for _, x := range sets[k] {
			delete(baseTypes, x.Type)
			if !values[[2]string{x.Type, x.Value}] {
				different = true
			}
		}
		if different {
			issues = append(issues, viewIssue{"info", "同名记录差异", r.View, "", r.Name + " 有不同的记录集合", r.Name})
		}
		if base == "" && len(baseTypes) > 0 {
			var types []string
			for t := range baseTypes {
				types = append(types, t)
			}
			slices.Sort(types)
			issues = append(issues, viewIssue{"warn", "默认类型被覆盖", r.View, "", r.Name + " 不再继承 " + strings.Join(types, "、"), r.Name})
		}
	}
	return issues
}

func viewByID(s model.State, id string) (model.View, error) {
	if id == "@default" {
		return model.View{}, nil
	}
	if j := viewPosition(s.Views, id); j >= 0 {
		return s.Views[j], nil
	}
	return model.View{}, errors.New("视图不存在，请刷新页面")
}

type viewRecord struct {
	model.Record
	Origin string `json:"origin"`
}

func recordsInView(s model.State, name string, now int64) []viewRecord {
	local := map[string]bool{}
	for _, r := range s.Records {
		if r.View == name && recordActive(r, now) {
			local[r.Name] = true
		}
	}
	rows := []viewRecord{}
	for _, r := range s.Records {
		if r.View != "" && r.View != name {
			continue
		}
		origin := "专属记录"
		if r.View == "" {
			switch {
			case name == "":
				origin = "默认记录"
			case !recordActive(r, now):
				origin = "默认未生效"
			case local[r.Name]:
				origin = "被专属记录覆盖"
			default:
				origin = "继承默认"
			}
		}
		rows = append(rows, viewRecord{r, origin})
	}
	return rows
}
func viewDetail(s model.State, q viewRequest, now int64) (any, error) {
	v, err := viewByID(s, q.Target)
	if err != nil {
		return nil, err
	}
	switch q.Mode {
	case "networks":
		network, issues := viewNetworks(s, viewSegments(s, s), v.Name)
		return map[string]any{"items": network[v.Name], "issues": slices.DeleteFunc(issues, func(x viewIssue) bool { return x.View != v.Name })}, nil
	case "records":
		rows := recordsInView(s, v.Name, now)
		counts := map[string]int{}
		matches, e := recordMatcher(q.Search)
		if e != nil {
			return nil, e
		}
		filtered := rows[:0]
		for _, row := range rows {
			counts[row.Origin]++
			if matches(row.Record) && (q.Scope == "" || row.Origin == q.Scope) && (q.Type == "" || row.Type == q.Type) {
				filtered = append(filtered, row)
			}
		}
		if !slices.Contains([]int{25, 50, 100, 200}, q.Size) {
			q.Size = 25
		}
		if q.Page > 1000000 || q.Page < 0 {
			return nil, errors.New("无效页码")
		}
		start := min(len(filtered), max(0, q.Page-1)*q.Size)
		return map[string]any{"items": filtered[start:min(start+q.Size, len(filtered))], "counts": counts, "total": len(filtered)}, nil
	case "links":
		refs := viewReferences(s)
		rows := []viewRef{}
		for _, obj := range refs[v.Name] {
			if obj.Kind != "域名记录" {
				rows = append(rows, obj)
			}
		}
		if v.Name != "" {
			for _, obj := range refs[""] {
				if obj.Kind != "域名记录" {
					rows = append(rows, obj)
				}
			}
		}
		return map[string]any{"items": rows}, nil
	}
	return nil, errors.New("未知的视图详情请求")
}

type ipViewResult struct {
	IP         string           `json:"ip"`
	Allowed    bool             `json:"allowed"`
	View       string           `json:"view"`
	Network    string           `json:"network"`
	Candidates []map[string]any `json:"candidates,omitempty"`
}

func (b *Backend) viewMatch(s model.State, q viewRequest) (any, error) {
	if len(q.IPs) == 0 || len(q.IPs) > 4096 {
		return nil, errors.New("每次请输入 1 至 4096 个客户端 IP")
	}
	idx, _ := model.CompileViews(model.ActiveViews(s.Views))
	acl, _ := model.CompileViews([]model.View{{Name: "允许", CIDRs: s.AllowedCIDRs}})
	networks := map[string][]netip.Prefix{}
	for _, v := range s.Views {
		for _, item := range v.CIDRs {
			p, e := netip.ParsePrefix(item)
			if e == nil {
				networks[v.Name] = append(networks[v.Name], p.Masked())
			}
		}
	}
	results := make([]ipViewResult, 0, len(q.IPs))
	for i, raw := range q.IPs {
		ip, e := netip.ParseAddr(strings.TrimSpace(raw))
		if e != nil || ip.Zone() != "" {
			return nil, fmt.Errorf("第 %d 行客户端 IP 无效", i+1)
		}
		ip = ip.Unmap()
		x := ipViewResult{IP: ip.String(), Allowed: len(s.AllowedCIDRs) == 0 || acl.Match(ip) != ""}
		if x.Allowed {
			x.View = idx.Match(ip)
		}
		for n, v := range s.Views {
			if len(q.IPs) > 1 && v.Name != x.View {
				continue
			}
			var matched []string
			for _, p := range networks[v.Name] {
				if p.Contains(ip) {
					matched = append(matched, p.String())
				}
			}
			reason := "不匹配"
			switch {
			case v.Disabled:
				reason = "已停用"
			case len(matched) == 0:
			case !x.Allowed:
				reason = "来源被拒绝"
			case v.Name == x.View:
				reason = "最终命中"
				x.Network = matched[0]
			default:
				reason = "被前序覆盖"
			}
			if len(q.IPs) == 1 {
				x.Candidates = append(x.Candidates, map[string]any{"priority": n + 1, "name": v.Name, "cidrs": matched, "result": reason})
			}
		}
		results = append(results, x)
	}
	out := map[string]any{"items": results}
	if q.Name != "" && len(results) == 1 {
		value, e := b.Engine.RoutingMatch(s, q.Name, q.Type, results[0].IP)
		if e != nil {
			return nil, e
		}
		out["trace"] = value
	}
	return out, nil
}

// 汇总会切换视图的来源范围内，哪些已配置的名称实际使用了不同的本地记录集。
// 未知的外部回答不能推算。不同网段切换同一对视图时只比较一次。
func changedViewAnswers(a, b model.State, ranges []viewRange, now int64) []viewRef {
	type values map[string][]string
	collect := func(s model.State) map[string]values {
		out := map[string]values{}
		for _, r := range s.Records {
			if !recordActive(r, now) {
				continue
			}
			if out[r.View] == nil {
				out[r.View] = values{}
			}
			out[r.View][r.Name] = append(out[r.View][r.Name], fmt.Sprintf("%s %s TTL=%d force=%t", r.Type, r.Value, r.TTL, r.ForceResolve))
		}
		for _, group := range out {
			for _, items := range group {
				slices.Sort(items)
			}
		}
		return out
	}
	old, next := collect(a), collect(b)
	seen := map[[2]string]bool{}
	names := map[string]bool{}
	checkedDefault := false
	out := []viewRef{}
	for _, x := range ranges {
		pair := [2]string{x.Before, x.After}
		if seen[pair] {
			continue
		}
		seen[pair] = true
		compare := func(name string) {
			if names[name] {
				return
			}
			before, after := old[x.Before][name], next[x.After][name]
			if len(before) == 0 {
				before = old[""][name]
			}
			if len(after) == 0 {
				after = next[""][name]
			}
			if slices.Equal(before, after) {
				return
			}
			names[name] = true
			describe := func(label string, lines []string) string {
				if label == "" {
					label = "默认"
				}
				if len(lines) == 0 {
					return label + " · 无同名记录"
				}
				return label + " · " + strings.Join(lines, "、")
			}
			out = append(out, viewRef{"本地记录差异", x.Before, name, describe(x.Before, before) + " → " + describe(x.After, after), ""})
		}
		for n := range old[x.Before] {
			compare(n)
		}
		for n := range next[x.After] {
			compare(n)
		}
		if !checkedDefault {
			for n := range old[""] {
				compare(n)
			}
			for n := range next[""] {
				compare(n)
			}
			checkedDefault = true
		}
	}
	return out
}
