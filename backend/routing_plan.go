// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
)

// 仅交换上游配置。客户端不能通过该接口写入域名、视图或来源网段。
type routingConfig struct {
	Groups    []model.Group       `json:"groups"`
	Forwards  []model.Forward     `json:"forwards"`
	Bootstrap model.BootstrapList `json:"bootstrap_dns"`
}

func routingPart(s model.State) model.State {
	return model.State{Groups: s.Groups, Forwards: s.Forwards, BootstrapDNS: s.EffectiveBootstrap()}
}

// 兼容原有完整配置接口。旧客户端不能覆盖已管理的开关、身份与历史字段。
func protectRouting(old, next model.State) error {
	if model.Hash(routingPart(old)) == model.Hash(routingPart(next)) {
		return nil
	}
	for _, s := range []model.State{old, next} {
		for _, g := range s.Groups {
			if g.ID != "" || g.Disabled || len(g.DisabledServers)+len(g.DisabledFallbackServers) > 0 || g.Remark != "" {
				return errors.New("请在上游与转发中预览并提交变更")
			}
		}
		for _, f := range s.Forwards {
			if f.ID != "" || f.Disabled || f.ViewFirst || f.CreatedBy != "" || f.CreatedAt != 0 || f.UpdatedAt != 0 || f.Remark != "" {
				return errors.New("请使用条件转发专用接口")
			}
		}
	}
	for _, g := range next.Groups {
		if err := g.CheckEndpoints(); err != nil {
			return err
		}
	}
	seen := map[[2]string]bool{}
	for _, f := range next.Forwards {
		n, err := model.RoutingSuffix(f.Suffix)
		if err != nil {
			return err
		}
		key := [2]string{n, f.View}
		if seen[key] {
			return fmt.Errorf("重复转发规则 %s", n)
		}
		seen[key] = true
	}
	return nil
}

func routingLegacy(s model.State) []string {
	var warnings []string
	seen := map[[2]string]bool{}
	for _, f := range s.Forwards {
		if f.Disabled {
			continue
		}
		key := [2]string{f.Suffix, f.View}
		switch {
		case seen[key]:
			warnings = append(warnings, "旧规则重复，仍按原顺序匹配，请合并后保存："+f.Suffix)
		case f.View != "" && !f.ViewFirst && seen[[2]string{f.Suffix, ""}]:
			warnings = append(warnings, fmt.Sprintf("%s 的「%s」规则被在先的所有视图规则遮挡，可编辑并启用本视图优先", f.Suffix, f.View))
		}
		seen[key] = true
	}
	for _, g := range s.Groups {
		if err := g.CheckEndpoints(); err != nil {
			warnings = append(warnings, g.Name+" · "+err.Error())
		}
	}
	return warnings
}

// 每个新后缀仅需一个相交示例。按域名标签查找上下级，避免批量导入时逐条扫描全部屏蔽记录。
type routingHit struct {
	any, global string
	views       map[string]string
}
type routingIndex map[string]*routingHit

func (idx routingIndex) add(suffix, view, label string) {
	h := idx[suffix]
	if h == nil {
		h = &routingHit{any: label}
		idx[suffix] = h
	}
	if view == "" {
		if h.global == "" {
			h.global = label
		}
	} else {
		if h.views == nil {
			h.views = make(map[string]string)
		}
		if h.views[view] == "" {
			h.views[view] = label
		}
	}
}
func (idx routingIndex) hit(suffix, view string) string {
	h := idx[suffix]
	if h == nil {
		return ""
	}
	if view == "" {
		return h.any
	}
	if h.global != "" {
		return h.global
	}
	return h.views[view]
}
func eachParent(name string, visit func(string) bool) {
	for {
		if visit(name) || name == "." {
			return
		}
		_, name, _ = strings.Cut(name, ".")
		if name == "" {
			name = "."
		}
	}
}
func routingIntersections(rules []model.Forward, touched map[string]bool, old model.State, now int64) func(model.Forward) []string {
	wanted := map[string]bool{}
	for _, r := range rules {
		if touched[r.ID] && !r.Disabled {
			wanted[r.Suffix] = true
		}
	}
	if len(wanted) == 0 {
		return func(model.Forward) []string { return nil }
	}
	type intersections struct {
		below, above routingIndex
		label, note  string
	}
	zones := intersections{routingIndex{}, routingIndex{}, "权威区域", "权威区内的缺失记录不会转发"}
	policies := intersections{routingIndex{}, routingIndex{}, "访问策略", "先执行访问策略"}
	blocks := intersections{routingIndex{}, routingIndex{}, "屏蔽规则", "先执行屏蔽检查"}
	add := func(idx intersections, suffix, view, label string, tree bool) {
		if tree {
			idx.above.add(suffix, view, label)
		}
		eachParent(suffix, func(p string) bool {
			if wanted[p] {
				idx.below.add(p, view, label)
			}
			return false
		})
	}
	for _, z := range old.Zones {
		if z.Disabled {
			continue
		}
		add(zones, z.Name, z.View, z.Name, true)
	}
	for _, p := range old.Policies {
		if p.Active(now) {
			add(policies, p.Suffix, p.View, p.Label(), p.Mode() != "exact")
		}
	}
	for _, b := range old.Blocks {
		if b.Disabled || b.ExpiresAt > 0 && b.ExpiresAt <= now {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(b.Name, "**."), "*.")
		add(blocks, name, b.View, b.Name, b.Name != name)
	}
	return func(r model.Forward) []string {
		var warnings []string
		for _, idx := range []intersections{zones, policies, blocks} {
			match := idx.below.hit(r.Suffix, r.View)
			if match == "" {
				eachParent(r.Suffix, func(p string) bool {
					match = idx.above.hit(p, r.View)
					return match != ""
				})
			}
			if match != "" {
				warnings = append(warnings, r.Suffix+" · 与"+idx.label+" "+match+" 重叠，"+idx.note)
			}
		}
		return warnings
	}
}
func routingPlan(old model.State, q routingRequest, now int64, listen string) (model.State, []model.Change, []string, error) {
	fail := func(e error) (model.State, []model.Change, []string, error) { return model.State{}, nil, nil, e }
	if q.Config == nil || q.Config.Groups == nil || q.Config.Forwards == nil || q.Config.Bootstrap == nil {
		return fail(errors.New("需要完整的上游组、条件转发和引导 DNS 列表"))
	}
	prior := routingPart(old)
	prior.RoutingIDs()
	cfg := model.State{Groups: slices.Clone(q.Config.Groups), Forwards: slices.Clone(q.Config.Forwards), BootstrapDNS: q.Config.Bootstrap, Views: old.Views}
	groups, forwards := map[string]int{}, map[string]int{}
	for i, v := range prior.Groups {
		groups[v.ID] = i
	}
	for i, v := range prior.Forwards {
		forwards[v.ID] = i
	}
	var warnings []string
	renamed := map[string]string{}
	activeDefault := false
	changedGroups := map[string]bool{}
	touched := map[string]bool{}
	for i := range cfg.Groups {
		g := &cfg.Groups[i]
		j, exists := groups[g.ID]
		if g.ID != "" && !exists && !(q.Event != "" && q.Kind == "group" && q.Target == g.ID) {
			return fail(errors.New("找不到原上游组，请刷新后重试"))
		}
		if exists && prior.Groups[j].Name == "default" {
			if g.Name != "default" || g.Disabled {
				return fail(errors.New("不能停用或修改 default 组名"))
			}
			activeDefault = true
		}
		if exists && model.Hash(*g) == model.Hash(prior.Groups[j]) {
			*g = old.Groups[j]
			continue
		}
		if err := g.CheckEndpoints(); err != nil {
			return fail(fmt.Errorf("上游组 %s：%w", g.Name, err))
		}
		if !exists && g.ID == "" {
			g.ID = "g-" + model.Hash([]any{q.ID, i})[:24]
		} else if exists && prior.Groups[j].Name != g.Name {
			renamed[prior.Groups[j].Name] = g.Name
		}
		changedGroups[g.Name] = true
		keys := map[string]bool{}
		for _, v := range g.Servers {
			k, _ := model.RoutingAddress(v)
			keys[k] = true
		}
		for _, v := range g.FallbackServers {
			if k, _ := model.RoutingAddress(v); keys[k] {
				warnings = append(warnings, g.Name+" 首选与备用包含相同地址")
				break
			}
		}
	}
	if !activeDefault {
		return fail(errors.New("请保留原有 default 上游组"))
	}
	for i := range cfg.Forwards {
		r := &cfg.Forwards[i]
		j, exists := forwards[r.ID]
		if r.ID != "" && !exists && !(q.Event != "" && q.Kind == "forward" && q.Target == r.ID) {
			return fail(errors.New("找不到原转发规则，请刷新后重试"))
		}
		if exists {
			prev := prior.Forwards[j]
			r.CreatedAt, r.UpdatedAt, r.CreatedBy = prev.CreatedAt, prev.UpdatedAt, prev.CreatedBy
			if next, ok := renamed[prev.Group]; ok && r.Group == prev.Group {
				r.Group = next
			}
			if *r == prev {
				*r = old.Forwards[j]
				continue
			}
		}
		suffix, err := model.RoutingSuffix(r.Suffix)
		if err != nil {
			return fail(fmt.Errorf("条件转发第 %d 行：%w", i+1, err))
		}
		r.Suffix = suffix
		if !exists || r.Suffix != prior.Forwards[j].Suffix || r.View != prior.Forwards[j].View {
			r.ViewFirst = r.View != ""
		} else if r.View == "" {
			r.ViewFirst = false
		}
		if !exists && r.ID == "" {
			r.ID = "f-" + model.Hash([]any{q.ID, i})[:24]
			r.CreatedBy = q.Actor
			r.CreatedAt = now
		}
		if exists && *r == prior.Forwards[j] {
			*r = old.Forwards[j]
			continue
		}
		r.UpdatedAt = now
		touched[r.ID] = true
	}
	if len(cfg.Forwards) == 0 && old.Forwards == nil {
		cfg.Forwards = nil
	}
	if err := model.Normalize(&cfg); err != nil {
		return fail(err)
	}
	cfg.Views = nil
	changes := model.Diff(routingPart(old), cfg)
	// 有意限制提示条数。只检查本次受影响的范围，不扫描全部记录与所有规则的笛卡尔积。
	warnings = append(warnings, routingLegacy(cfg)...)
	overlaps := routingIntersections(cfg.Forwards, touched, old, now)
	universal := map[string]bool{}
	for _, r := range cfg.Forwards {
		if r.View == "" && !r.Disabled {
			universal[r.Suffix] = true
		}
	}
	references := map[string]int{}
	for _, r := range cfg.Forwards {
		references[r.Group]++
		if !touched[r.ID] || r.Disabled || len(warnings) >= 48 {
			continue
		}
		if r.Suffix == "." {
			warnings = append(warnings, "根后缀会接管所有未被更具体规则匹配的查询，请确认转发范围")
		}
		if r.ViewFirst && universal[r.Suffix] {
			warnings = append(warnings, r.Suffix+" · 指定视图 "+r.View+" 优先于同后缀的所有视图规则")
		}
		warnings = append(warnings, overlaps(r)...)
	}
	for _, g := range cfg.Groups {
		if changedGroups[g.Name] {
			if n := references[g.Name]; n > 0 {
				warnings = append(warnings, fmt.Sprintf("%s 涉及 %d 条条件转发规则", g.Name, n))
			}
			if g.Name == "default" {
				warnings = append(warnings, "default 为未命中条件转发时使用的默认上游组")
			}
			for _, tier := range [][]string{g.Servers, g.FallbackServers} {
				for _, v := range tier {
					if loopTarget(v, listen) {
						warnings = append(warnings, g.Name+" 中的本机地址可能导致循环转发")
					}
				}
			}
		}
	}
	if !slices.Equal(prior.BootstrapDNS, cfg.BootstrapDNS) {
		for _, v := range cfg.BootstrapDNS {
			if loopTarget(v, listen) {
				warnings = append(warnings, "引导 DNS 指向本机监听地址，可能导致解析循环")
			}
		}
	}
	if len(warnings) > 50 {
		warnings = append(warnings[:50], "仅展示前 50 条提醒")
	}
	next := old
	next.Groups, next.Forwards, next.BootstrapDNS = cfg.Groups, cfg.Forwards, cfg.BootstrapDNS
	if slices.Equal(prior.BootstrapDNS, cfg.BootstrapDNS) {
		next.BootstrapDNS = old.BootstrapDNS
	}
	next.Policies = slices.Clone(old.Policies)
	for i, p := range next.Policies {
		if p.Action != "forward" {
			continue
		}
		if to, ok := renamed[p.Value]; ok {
			p.Value = to
			p.UpdatedAt = now
			p.Generation = old.Revision + 1
			next.Policies[i] = p
			warnings = append(warnings, "同步调整访问策略 "+p.Label()+" 的上游组为 "+to)
		}
		if !slices.ContainsFunc(next.Groups, func(g model.Group) bool { return g.Name == p.Value && (p.Disabled || !g.Disabled) }) {
			return fail(fmt.Errorf("访问策略 %s 仍引用上游组 %s，请先调整策略", p.Label(), p.Value))
		}
	}
	changes = append(changes, model.Diff(model.State{Policies: old.Policies}, model.State{Policies: next.Policies})...)
	return next, changes, warnings, nil
}

func loopTarget(raw, listen string) bool {
	u, e := url.Parse(raw)
	if e != nil {
		return false
	}
	ip, e := netip.ParseAddr(u.Hostname())
	if e != nil {
		return false
	}
	host, port, _ := net.SplitHostPort(listen)
	return ip.IsLoopback() || u.Port() == port && host == u.Hostname()
}
