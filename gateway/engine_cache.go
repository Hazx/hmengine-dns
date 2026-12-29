// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
)

type updateFilter struct {
	names, zones, groups map[string]bool
	views                bool
	through              uint64
}

func compileChange(d *model.CacheChange, old, current health, through uint64) *updateFilter {
	if d == nil || d.From != old.CacheVersion || d.To != current.CacheVersion || old.Cluster != current.Cluster || old.CacheVersion == "" || old.pendingChange != nil || len(d.Names)+len(d.Zones)+len(d.Groups) > 128 {
		return nil
	}
	f := &updateFilter{map[string]bool{}, map[string]bool{}, map[string]bool{}, d.Views, through}
	for _, n := range d.Names {
		f.names[n] = true
	}
	for _, n := range d.Zones {
		f.zones[n] = true
	}
	for _, n := range d.Groups {
		f.groups[n] = true
	}
	return f
}
func (f *updateFilter) matches(name string) bool {
	if f.names[name] {
		return true
	}
	for len(f.zones) > 0 {
		if f.zones[name] {
			return true
		}
		if name == "." {
			break
		}
		_, name, _ = strings.Cut(name, ".")
		if name == "" {
			name = "."
		}
	}
	return false
}
func (f *updateFilter) changed(v *cachedReply, h health) bool {
	if f == nil || v.sequence > f.through {
		return false
	}
	if v.receipt.CacheStamp == "" || f.matches(v.Name) || f.views && v.view != h.clientView(v.source) || f.groups[v.receipt.Group] || v.receipt.Group == "*" && len(f.groups) > 0 {
		return true
	}
	for _, name := range v.aliases {
		if f.matches(name) {
			return true
		}
	}
	return false
}

// 读取通过 pendingChange 立即排除旧项，分批回收时只持有一个分片锁。水位之后的重写保留。
func (g *Gateway) purgeDelta(n int, h health) {
	f := h.pendingChange
	c := g.Cache
	for k := range c.Shards {
		shard := &c.Shards[k]
		shard.RLock()
		lim := len(shard.order)
		shard.RUnlock()
		for start := 0; start < lim; start += 128 {
			c.mu.Lock()
			shard.Lock()
			for _, v := range shard.order[start:min(start+128, lim)] {
				if v != nil && v.Backend == g.Config.Backends[n].Name && f.changed(v, h) {
					if item := shard.items[v.key]; item != nil && item.Value == v {
						c.remove(shard, item)
						g.engine.evicted.Add(1)
					}
				}
			}
			shard.Unlock()
			c.mu.Unlock()
		}
	}
	g.mu.Lock()
	if g.health[n].pendingChange == f {
		g.health[n].pendingChange = nil
	}
	g.mu.Unlock()
}

type engineMeter struct{ merged, evicted, delta, full, expired, skipped, invalid, attempts atomic.Uint64 }

func (g *Gateway) engineMetrics() map[string]any {
	m := &g.engine
	return map[string]any{"merged": m.merged.Load(), "delta": m.delta.Load(), "full": m.full.Load(), "invalidated": m.evicted.Load(), "expired_business": m.expired.Load(), "prefetch_skipped": m.skipped.Load(), "invalid": m.invalid.Load(), "attempts": m.attempts.Load(), "prefetch_active": len(g.prefetchSlots), "prefetch_limit": cap(g.prefetchSlots)}
}
func (g *Gateway) respond(q, m *dns.Msg, source string, receipt model.AccessReceipt) *dns.Msg {
	if m == nil {
		return m
	}
	if receipt.HardUntil > 0 && receipt.HardUntil <= time.Now().Unix() {
		g.engine.expired.Add(1)
		return resolver.Failure(q, dns.RcodeServerFailure)
	}
	resolver.Cap(m, receipt.HardUntil)
	g.order.Apply(m, receipt.Order, receipt.SetID, receipt.Owner, source)
	return resolver.Finalize(q, m)
}
