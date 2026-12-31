// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
)

type updateFilter struct {
	names, zones, groups map[string]bool
	views, policies      bool
	through              uint64
}

func compileChange(d *model.CacheChange, old, current health, through uint64) *updateFilter {
	if d == nil || d.From != old.CacheVersion || d.To != current.CacheVersion || old.Cluster != current.Cluster || old.CacheVersion == "" || old.pendingChange != nil || len(d.Names)+len(d.Zones)+len(d.Groups) > 128 {
		return nil
	}
	f := &updateFilter{map[string]bool{}, map[string]bool{}, map[string]bool{}, d.Views, d.Policies, through}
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
	if f.policies && (v.receipt.Scope < 2 || !v.policy.matches(h, v.source, v.Name, v.qtype, v.aliases, time.Now().Unix())) {
		return true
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
	var result cachePage
	_ = c.visit(context.Background(), f.through, func(k int, rows []cacheSample) error {
		// 匹配策略和检查别名在锁外完成，仅短暂锁定目标分片删除未被替换的条目。
		batch := rows[:0]
		for _, row := range rows {
			if row.x.Backend == g.Config.Backends[n].Name && f.changed(row.x, h) {
				batch = append(batch, row)
			}
		}
		result.remove(c, k, batch)
		return nil
	})
	g.engine.evicted.Add(uint64(result.Cleared))
	g.mu.Lock()
	if g.health[n].pendingChange == f {
		g.health[n].pendingChange = nil
		g.publishHealth()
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
