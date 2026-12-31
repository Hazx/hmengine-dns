// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"maps"
	"slices"
	"strings"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

func containsSOA(rows []entry) bool {
	for _, e := range rows {
		if e.rr.Header().Rrtype == dns.TypeSOA {
			return true
		}
	}
	return false
}

func impacts(a, b *Index) (model.CacheChange, bool) {
	change := model.CacheChange{From: a.CacheVersion, To: b.CacheVersion, Views: a.viewHash != b.viewHash}
	// 策略变化由支持逐条依赖复核的网关处理，引导配置变化仍保守失效。
	aa, bb := a.snapshot, b.snapshot
	aa.Views = nil
	bb.Views = nil
	change.Policies = aa.Version() != bb.Version()
	if !slices.Equal(a.State.EffectiveBootstrap(), b.State.EffectiveBootstrap()) {
		return change, false
	}
	names, zones, groups := map[string]bool{}, map[string]bool{}, map[string]bool{}
	ancestors, wildcards := map[string]bool{}, map[string]bool{}
	for _, pair := range [][2]*Index{{a, b}, {b, a}} {
		x, y := pair[0], pair[1]
		for k, v := range x.records {
			name := v[0].rr.Header().Name
			if strings.HasPrefix(name, "*.") {
				wildcards[relationParent(name)] = true
			}
			other := y.records[k]
			if len(v) == len(other) {
				equal := true
				for j, r := range v {
					o := other[j]
					xr, yr := x.State.Records[r.row], y.State.Records[o.row]
					if xr.ID != yr.ID || xr.Value != yr.Value || xr.Type != yr.Type || xr.TTL != yr.TTL || xr.ForceResolve != yr.ForceResolve || xr.ExpiresAt != yr.ExpiresAt || xr.RRSet != yr.RRSet || x.down[xr.ID] != y.down[yr.ID] {
						equal = false
						break
					}
				}
				if equal {
					continue
				}
			}
			names[name] = true
			if strings.HasPrefix(name, "*.") {
				zones[relationParent(name)] = true
			}
			// SOA 不一定排在首条。视图新增同名记录也可能遮挡继承的手动 SOA。
			if containsSOA(v) || len(other) == 0 && containsSOA(x.records["/"+name]) {
				zones[name] = true
			}
			if len(zones)+len(names) > 128 {
				return change, false
			}
		}
		for k := range x.names {
			if !y.names[k] || x.until[k] != y.until[k] {
				_, n, _ := strings.Cut(k, "/")
				ancestors[n] = true
				if len(ancestors) > 128 {
					return change, false
				}
			}
		}
		if x.zoneHash != y.zoneHash {
			for key, z := range x.zones {
				if other := y.zones[key]; other == nil || model.Hash(z) != model.Hash(other) {
					zones[z.Name] = true
				}
			}
		}
		if x.routeHash != y.routeHash {
			for name, g := range x.upstreams {
				if old := y.upstreams[name]; old == nil || model.Hash(g.config) != model.Hash(old.config) {
					groups[name] = true
				}
			}
			for n, rows := range x.forwardIndex {
				other := y.forwardIndex[n]
				if len(rows) != len(other) {
					zones[n] = true
					continue
				}
				for j, pos := range rows {
					l, r := x.State.Forwards[pos], y.State.Forwards[other[j]]
					if l.View != r.View || l.Group != r.Group || l.ViewFirst != r.ViewFirst {
						zones[n] = true
						break
					}
				}
			}
		}
	}
	// 空非终结点自身可从 NXDOMAIN 变为 NODATA 或反向变化。
	// 只有存在更高层通配时，最近祖先切换才会改变其他子域名的答案。
	for name := range ancestors {
		names[name] = true
		for parent := name; parent != "." && len(wildcards) > 0; {
			parent = relationParent(parent)
			if wildcards[parent] {
				zones[name] = true
				break
			}
		}
	}
	if len(names)+len(zones)+len(groups) > 128 {
		return change, false
	}
	change.Names = slices.Sorted(maps.Keys(names))
	change.Zones = slices.Sorted(maps.Keys(zones))
	change.Groups = slices.Sorted(maps.Keys(groups))
	return change, true
}
func (i *Index) track(prev *Index) {
	i.CacheVersion = i.baseStamp
	if len(i.down) > 0 {
		i.CacheVersion += ":" + model.Hash(i.down)
	}
	if prev == nil {
		return
	}
	if i.CacheVersion == prev.CacheVersion {
		i.changes = prev.changes
		return
	}
	if delta, ok := impacts(prev, i); ok {
		i.changes = append(slices.Clone(prev.changes[max(0, len(prev.changes)-63):]), delta)
	}
}
func (e *Engine) Changes(from, to string) *model.CacheChange {
	i := e.index.Load()
	if i == nil || from == "" || to != i.CacheVersion || from == to {
		return nil
	}
	d := model.CacheChange{From: from, To: to}
	names, zones, groups := map[string]bool{}, map[string]bool{}, map[string]bool{}
	cursor := from
	for _, v := range i.changes {
		if v.From != cursor {
			continue
		}
		// 统计不同的影响范围，反复修改同一条记录只占一个名额。
		for _, name := range v.Names {
			names[name] = true
		}
		for _, zone := range v.Zones {
			zones[zone] = true
		}
		for _, group := range v.Groups {
			groups[group] = true
		}
		d.Views = d.Views || v.Views
		d.Policies = d.Policies || v.Policies
		cursor = v.To
		if len(names)+len(zones)+len(groups) > 128 {
			return nil
		}
		if cursor == to {
			d.Names = slices.Sorted(maps.Keys(names))
			d.Zones = slices.Sorted(maps.Keys(zones))
			d.Groups = slices.Sorted(maps.Keys(groups))
			return &d
		}
	}
	return nil
}
func (e *Engine) ApplyHealth(version string, down map[string]bool) bool {
	e.publish.Lock()
	defer e.publish.Unlock()
	old := e.index.Load()
	if old == nil || old.Version != version {
		return false
	}
	if maps.Equal(old.down, down) {
		return true
	}
	next := *old
	next.down = maps.Clone(down)
	next.track(old)
	e.index.Store(&next)
	return true
}
