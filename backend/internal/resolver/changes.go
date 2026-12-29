// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"hmengine-dns/backend/internal/model"
	"maps"
	"slices"
	"strings"
)

func impacts(a, b *Index) (model.CacheChange, bool) {
	change := model.CacheChange{From: a.CacheVersion, To: b.CacheVersion, Views: a.viewHash != b.viewHash}
	// 有效视图单独由网关按地址重算，访问动作或引导配置变更采用保守的整代失效。
	aa, bb := a.snapshot, b.snapshot
	aa.Views = nil
	bb.Views = nil
	if aa.Version() != bb.Version() || !slices.Equal(a.State.EffectiveBootstrap(), b.State.EffectiveBootstrap()) {
		return change, false
	}
	names, zones, groups := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, pair := range [][2]*Index{{a, b}, {b, a}} {
		x, y := pair[0], pair[1]
		for k, v := range x.records {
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
			n := v[0].rr.Header().Name
			names[n] = true
			// 新增或移除空非终结点也可能改变最近通配父节点。
			if strings.HasPrefix(n, "*.") {
				zones[strings.TrimPrefix(n, "*.")] = true
			}
			if !y.names[k] {
				zones[n] = true
			}
			if v[0].rr.Header().Rrtype == 6 {
				zones[n] = true
			}
			if len(zones)+len(names) > 128 {
				return change, false
			}
		}
		for k := range x.names {
			if !y.names[k] {
				_, n, _ := strings.Cut(k, "/")
				zones[n] = true
				if len(zones) > 128 {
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
	cursor := from
	for _, v := range i.changes {
		if v.From != cursor {
			continue
		}
		d.Names = append(d.Names, v.Names...)
		d.Zones = append(d.Zones, v.Zones...)
		d.Groups = append(d.Groups, v.Groups...)
		d.Views = d.Views || v.Views
		cursor = v.To
		if len(d.Names)+len(d.Zones)+len(d.Groups) > 128 {
			return nil
		}
		if cursor == to {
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
