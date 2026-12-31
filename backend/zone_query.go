// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

type zoneEntry struct {
	model.Zone
	Kind     string `json:"kind"`
	Network  string `json:"network,omitempty"`
	Direct   int    `json:"direct"`
	Children int    `json:"children"`
}

func zoneList(s model.State) []zoneEntry {
	items := make([]zoneEntry, len(s.Zones))
	counts := map[[2]string]int{}
	idx := model.IndexZones(s.Zones)
	for _, r := range s.Records {
		if z := idx.Match(r.Name, r.View); z != nil {
			counts[[2]string{z.View, z.Name}]++
		}
	}
	for i, z := range model.ZoneIDs(s.Zones) {
		net, _ := model.ZoneNetwork(z.Name)
		items[i] = zoneEntry{Zone: z, Kind: zoneType(z), Network: net, Direct: counts[[2]string{z.View, z.Name}]}
	}
	// 子区域按可见视图和严格标签边界计数，包含已停用配置。
	byName := map[string][]int{}
	for i, z := range items {
		byName[z.Name] = append(byName[z.Name], i)
	}
	for _, z := range items {
		for parent := parentSuffix(z.Name); parent != ""; parent = parentSuffix(parent) {
			for _, i := range byName[parent] {
				if compatibleView(z.View, items[i].View) {
					items[i].Children++
				}
			}
		}
	}
	return items
}

func zoneByID(zones []model.Zone, id string) (model.Zone, error) {
	for _, z := range zones {
		if model.ZoneKey(z) == id {
			z.ID = id
			return z, nil
		}
	}
	return model.Zone{}, errors.New("找不到区域，请刷新后重试")
}

type zoneLink struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	View   string `json:"view"`
	Detail string `json:"detail"`
	ID     string `json:"id,omitempty"`
	Page   string `json:"page,omitempty"`
}
type zoneLinks []zoneLink

func (out *zoneLinks) add(kind, name, view, detail, id, page string) {
	*out = append(*out, zoneLink{kind, name, view, detail, id, page})
}

func zoneRelations(s model.State, z model.Zone, now int64) zoneLinks {
	out := zoneLinks{}
	for _, other := range s.Zones {
		if model.ZoneKey(other) == z.ID || !overlapsZone(other.Name, other.View, z) {
			continue
		}
		kind := "子区域"
		if other.Name == z.Name {
			kind = "同名区域"
		} else if model.Under(z.Name, other.Name) {
			kind = "父区域"
		}
		status := "启用"
		if other.Disabled {
			status = "停用"
		}
		out.add(kind, other.Name, other.View, status, model.ZoneKey(other), "zones")
	}
	for _, r := range s.Forwards {
		if overlapsZone(r.Suffix, r.View, z) {
			desc := r.Group
			if r.Disabled {
				desc += " · 已停用"
			}
			out.add("条件转发", r.Suffix, r.View, desc, r.Group, "routing")
		}
	}
	for _, p := range model.AccessIDs(s.Policies) {
		if overlapsZone(p.Suffix, p.View, z) && (p.Mode() != "exact" || model.Under(p.Suffix, z.Name)) {
			desc := p.Action
			if !p.Active(now) {
				desc += " · 未生效"
			}
			out.add("访问策略", p.Suffix, p.View, desc, p.ID, "policies")
		}
	}
	for _, b := range s.Blocks {
		name := strings.TrimPrefix(strings.TrimPrefix(b.Name, "**."), "*.")
		if compatibleView(z.View, b.View) && (model.Under(name, z.Name) || name != b.Name && model.Under(z.Name, name)) {
			action := "屏蔽"
			if b.Action == "allow" {
				action = "例外"
			}
			if !b.Active(now) {
				action += " · 未生效"
			}
			out.add("域名屏蔽", b.Name, b.View, action, b.ID, "blocks")
		}
	}
	for _, r := range s.Records {
		if !compatibleView(z.View, r.View) {
			continue
		}
		within := model.Under(r.Name, z.Name)
		detail := r.Type + " · " + r.Value
		if !recordActive(r, now) {
			detail += " · 未生效"
		}
		if strings.HasPrefix(r.Name, "*.") && overlapsZone(r.Name[2:], r.View, z) {
			out.add("通配记录", r.Name, r.View, detail, r.ID, "records")
		}
		if r.Type == "CNAME" && within != model.Under(model.Name(r.Value), z.Name) {
			out.add("跨区别名", r.Name, r.View, detail, r.ID, "records")
		}
		if r.Type == "PTR" && (within || model.Under(model.Name(r.Value), z.Name)) {
			if r.ReverseOf != "" {
				detail += " · 自动关联"
			}
			out.add("反向记录", r.Name, r.View, detail, r.ID, "records")
		}
		if n := reverseName(r); n != "" && model.Under(n, z.Name) {
			out.add("正向记录", r.Name, r.View, detail, r.ID, "records")
		}
	}
	return out
}

// 详情可分别查看直属、子区和继承的记录。停用区域仍可查看原范围内的配置。
type zoneRecord struct {
	model.Record
	Scope string `json:"zone_scope"`
}

func zoneRecords(s model.State, z model.Zone, now int64) []zoneRecord {
	out := []zoneRecord{}
	idx := model.IndexZones(s.Zones)
	sets := recordSets(s, now)
	for _, r := range s.Records {
		if !model.Under(r.Name, z.Name) || !compatibleView(r.View, z.View) {
			continue
		}
		v := r.View
		scope := "直属"
		if v == "" && z.View != "" {
			v = z.View
			scope = "继承"
			if len(sets[[2]string{v, r.Name}]) > 0 {
				scope = "被覆盖"
			}
		}
		if owner := idx.Match(r.Name, v); owner != nil {
			if len(owner.Name) > len(z.Name) {
				scope = "子区域"
			} else if owner.Name == z.Name && model.ZoneKey(*owner) != z.ID {
				scope = "其他视图"
			}
		}
		if z.Disabled && scope == "直属" {
			scope = "范围内"
		}
		out = append(out, zoneRecord{r, scope})
	}
	return out
}

func zoneDestination(s model.State, idx model.ZoneIndex, name, view string) string {
	if z := idx.Match(name, view); z != nil {
		return "本地权威 " + z.Name
	}
	if i := model.MatchForward(s.Forwards, name, view); i >= 0 {
		return "条件转发 " + s.Forwards[i].Group
	}
	return "默认上游 default"
}

// 对改动范围建立祖先索引。导入 N 个区域只需扫描一次现有记录、转发及屏蔽列表。
func zoneImpact(old, next model.State, changes []model.Change, now int64) zoneLinks {
	a, b := model.IndexZones(old.Zones), model.IndexZones(next.Zones)
	out := zoneLinks{}
	type scope struct{ name, view string }
	exact, parents := map[scope]bool{}, map[scope]bool{}
	// 空视图在定义中表示所有视图。单列 name 集合支持全局记录匹配任意改动视图。
	names, ancestors := map[string]bool{}, map[string]bool{}
	for _, c := range changes {
		if c.Kind != "zone" {
			continue
		}
		for _, v := range []any{c.Before, c.After} {
			z, ok := decodeZone(v)
			if !ok || exact[scope{z.Name, z.View}] {
				continue
			}
			exact[scope{z.Name, z.View}] = true
			names[z.Name] = true
			for p := parentSuffix(z.Name); p != ""; p = parentSuffix(p) {
				parents[scope{p, z.View}] = true
				ancestors[p] = true
			}
			before, after := zoneDestination(old, a, z.Name, z.View), zoneDestination(next, b, z.Name, z.View)
			if before != after {
				out.add("未命中去向", z.Name, z.View, before+" → "+after, "", "")
			}
		}
	}
	hit := func(name, view string) bool {
		for p := name; p != ""; p = parentSuffix(p) {
			if exact[scope{p, ""}] || exact[scope{p, view}] || view == "" && names[p] {
				return true
			}
		}
		return false
	}
	above := func(name, view string) bool {
		return parents[scope{name, ""}] || parents[scope{name, view}] || view == "" && ancestors[name]
	}
	for _, r := range old.Records {
		inside := hit(r.Name, r.View)
		if inside {
			out.add("范围内记录", r.Name, r.View, r.Type+" · 仍保留", r.ID, "records")
		}
		if !recordActive(r, now) {
			continue
		}
		if strings.HasPrefix(r.Name, "*.") {
			suffix := r.Name[2:]
			if above(suffix, r.View) || inside {
				text := "请核对通配范围"
				if above(suffix, r.View) {
					text = "子区域启用时不再继承，移除后可能恢复匹配"
				}
				out.add("通配记录", r.Name, r.View, text, r.ID, "records")
			}
		}
		if r.Type == "CNAME" {
			target := model.Name(r.Value)
			if inside || hit(target, r.View) {
				if a.Match(r.Name, r.View) != a.Match(target, r.View) || b.Match(r.Name, r.View) != b.Match(target, r.View) || !inside || !hit(target, r.View) {
					out.add("跨区别名", r.Name, r.View, "指向 "+target, r.ID, "records")
				}
			}
		}
	}
	for _, z := range old.Zones {
		if exact[scope{z.Name, z.View}] {
			continue
		}
		kind := ""
		if names[z.Name] && (z.View == "" || exact[scope{z.Name, ""}]) {
			kind = "同名区域"
		} else if hit(z.Name, z.View) {
			kind = "子区域"
		} else if above(z.Name, z.View) {
			kind = "父区域"
		}
		if kind != "" {
			text := "启用"
			if z.Disabled {
				text = "停用"
			}
			out.add(kind, z.Name, z.View, text, model.ZoneKey(z), "zones")
		}
	}
	for _, f := range old.Forwards {
		if f.Disabled || !hit(f.Suffix, f.View) && !above(f.Suffix, f.View) {
			continue
		}
		desc := "上游组 " + f.Group + " · 部分范围重叠"
		was, is := a.Match(f.Suffix, f.View), b.Match(f.Suffix, f.View)
		if was == nil && is != nil {
			desc = "将被权威区域 " + is.Name + " 遮挡 · " + f.Group
		}
		if was != nil && is == nil {
			desc = "可能恢复转发至 " + f.Group
		}
		if was != nil && is != nil {
			desc = "仍由权威区处理 · " + f.Group
		}
		out.add("条件转发", f.Suffix, f.View, desc, f.Group, "routing")
	}
	for _, p := range model.AccessIDs(old.Policies) {
		if p.Active(now) && (hit(p.Suffix, p.View) || p.Mode() != "exact" && above(p.Suffix, p.View)) {
			desc := p.Action
			if !p.Active(now) {
				desc += " · 未生效"
			}
			out.add("访问策略", p.Suffix, p.View, desc, p.ID, "policies")
		}
	}
	for _, r := range old.Blocks {
		if !r.Active(now) {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(r.Name, "**."), "*.")
		if hit(name, r.View) || r.Name != name && above(name, r.View) {
			text := "屏蔽"
			if r.Action == "allow" {
				text = "例外"
			}
			out.add("域名屏蔽", r.Name, r.View, text, r.ID, "blocks")
		}
	}
	return out
}
func zoneDetail(s model.State, q zoneRequest, now int64) (any, error) {
	z, err := zoneByID(s.Zones, q.Target)
	if err != nil {
		return nil, err
	}
	if q.Mode == "authority" {
		soa := z.Authority(s.DNSRevision)
		ns := slices.Clone(z.NS)
		manual := false
		for _, r := range effectiveSet(recordSets(s, now), z.View, z.Name) {
			if r.Type == "NS" && len(z.NS) == 0 {
				ns = append(ns, model.Name(r.Value))
			}
			if r.Type == "SOA" && !manual {
				rr, e := model.RR(r)
				if item, ok := rr.(*dns.SOA); ok && e == nil {
					soa = item
					manual = true
				}
			}
		}
		return map[string]any{"server": soa.Ns, "mailbox": soa.Mbox, "serial": soa.Serial, "refresh": soa.Refresh, "retry": soa.Retry, "expire": soa.Expire, "negative": min(soa.Minttl, soa.Hdr.Ttl), "manual": manual, "ns": ns}, nil
	}
	if q.Mode == "relations" {
		return map[string]any{"items": zoneRelations(s, z, now)}, nil
	}
	rows := zoneRecords(s, z, now)
	stats := map[string]int{"total": len(rows)}
	match, err := recordMatcher(q.Search)
	if err != nil {
		return nil, err
	}
	filtered := rows[:0]
	for _, r := range rows {
		stats[r.Type]++
		if r.Disabled {
			stats["disabled"]++
		}
		if match(r.Record) && (q.Scope == "" || r.Scope == q.Scope) && (q.Type == "" || r.Type == q.Type) {
			filtered = append(filtered, r)
		}
	}
	if !slices.Contains([]int{25, 50, 100, 200}, q.Size) {
		q.Size = 25
	}
	if q.Page < 0 || q.Page > 1000000 {
		return nil, fmt.Errorf("区域记录页码无效")
	}
	start := min(len(filtered), max(0, q.Page-1)*q.Size)
	return map[string]any{"items": filtered[start:min(start+q.Size, len(filtered))], "total": len(filtered), "stats": stats}, nil
}
