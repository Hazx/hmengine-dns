// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/resolver"
	"net/netip"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

type cacheCounters struct {
	eligible, negative, absent, ttl, business, changed, bypass, started, success, failed, discarded, overload, staleMiss atomic.Uint64
	inventory                                                                                                            atomic.Pointer[map[string]any]
}

func (g *Gateway) cacheDetail() map[string]any {
	m := &g.counters
	hits := g.Metrics.Hits.Load()
	stale := g.Metrics.Stale.Load()
	absent, ttl, biz, changed := m.absent.Load(), m.ttl.Load(), m.business.Load(), m.changed.Load()
	r := map[string]any{
		"schema":             2,
		"eligible":           m.eligible.Load(),
		"hits":               hits,
		"fresh_hits":         hits - min(stale, hits),
		"negative_hits":      m.negative.Load(),
		"stale_hits":         stale,
		"misses":             absent + ttl + biz + changed,
		"miss_absent":        absent,
		"miss_ttl":           ttl,
		"miss_business":      biz,
		"miss_changed":       changed,
		"bypassed":           m.bypass.Load(),
		"merged":             g.engine.merged.Load(),
		"prefetch_started":   m.started.Load(),
		"prefetch_success":   m.success.Load(),
		"prefetch_failed":    m.failed.Load(),
		"prefetch_skipped":   g.engine.skipped.Load(),
		"prefetch_discarded": m.discarded.Load(),
		"oversized":          g.Cache.oversized.Load(),
		"overload":           m.overload.Load(),
		"delta":              g.engine.delta.Load(),
		"full":               g.engine.full.Load(),
		"invalidated":        g.engine.evicted.Load(),
		"stale_misses":       m.staleMiss.Load(),
		"evictions":          g.Cache.stats()["cache_evictions"],
	}
	if inv := m.inventory.Load(); inv != nil {
		for k, v := range *inv {
			r[k] = v
		}
	}
	return r
}
func (g *Gateway) maintainCache(ctx context.Context) {
	for {
		work, cancel := context.WithTimeout(ctx, 20*time.Second)
		stats := g.cacheInventory(work)
		cancel()
		if stats != nil {
			g.counters.inventory.Store(&stats)
		}
		g.Cache.compact()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}
func (g *Gateway) publishHealth() {
	snapshot := append([]health(nil), g.health...)
	g.published.Store(&snapshot)
}
func (g *Gateway) readHealth() []health {
	if x := g.published.Load(); x != nil {
		return *x
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	hs := append([]health(nil), g.health...)
	g.published.CompareAndSwap(nil, &hs)
	return hs
}
func outage(hs []health) bool {
	for _, h := range hs {
		if h.Healthy {
			return false
		}
	}
	return true
}
func (g *Gateway) outageSnapshot() (bool, uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return outage(g.health), g.modeEpoch.Load()
}

type reclaim struct {
	fullThrough uint64
	idx         int
	h           health
	until       uint64
}

func (g *Gateway) reclaimCache(r reclaim) {
	if r.h.pendingChange != nil {
		if r.fullThrough != 0 {
			g.reclaimCache(reclaim{idx: r.idx, until: r.fullThrough, h: health{Checked: r.h.Checked}})
		}
		g.purgeDelta(r.idx, r.h)
		return
	}
	result, _ := g.Cache.walk(context.Background(), cacheFilter{Backend: g.Config.Backends[r.idx].Name}, r.h.Checked, r.until, 0, 0, true)
	g.engine.evicted.Add(uint64(result.Cleared))
}
func (g *Gateway) drain(ctx context.Context, queue <-chan reclaim) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-queue:
			g.reclaimCache(r)
		}
	}
}

// 只在同一组的候选位之间调整次序，不交换不同集群的优先级。
func (g *Gateway) rankOutage(hs []health, peers []int, suffix string, now time.Time) {
	if len(peers) < 2 {
		return
	}
	type pick struct {
		idx      int
		rank     int
		revision uint64
		created  time.Time
	}
	type group struct {
		positions []int
		picks     []pick
	}
	groups := map[string]*group{}
	for i, n := range peers {
		h := hs[n]
		v := groups[h.Cluster]
		if v == nil {
			v = &group{}
			groups[h.Cluster] = v
		}
		p := pick{idx: n, revision: h.reportedBlockRevision}
		x := g.Cache.peek(g.Config.Backends[n].Name + "/" + h.accessKey() + suffix)
		switch cacheState(x, h, now) {
		case "fresh":
			p.rank = 2
		case "stale":
			p.rank = 1
		}
		if x != nil {
			p.created = x.Created
		}
		v.positions = append(v.positions, i)
		v.picks = append(v.picks, p)
	}
	for _, v := range groups {
		sort.SliceStable(v.picks, func(i, j int) bool {
			a, b := v.picks[i], v.picks[j]
			if a.rank != b.rank {
				return a.rank > b.rank
			}
			if a.revision != b.revision {
				return a.revision > b.revision
			}
			return a.created.After(b.created)
		})
		for i, p := range v.picks {
			peers[v.positions[i]] = p.idx
		}
	}
}

type lookupStats struct {
	reason   int
	eligible bool
}

func (s *lookupStats) record(state string) {
	s.eligible = true
	switch state {
	case "stale":
		s.reason = max(s.reason, 1)
	case "business":
		s.reason = max(s.reason, 2)
	case "changed":
		s.reason = 3
	}
}
func (g *Gateway) miss(s lookupStats, offline bool) {
	if !s.eligible {
		// 冷启动时尚未拿到任何有效快照，无法检索缓存也属于故障请求未获满足。
		if offline {
			g.counters.staleMiss.Add(1)
		}
		return
	}
	m := &g.counters
	m.eligible.Add(1)
	switch s.reason {
	case 0:
		m.absent.Add(1)
	case 1:
		m.ttl.Add(1)
	case 2:
		m.business.Add(1)
		g.engine.expired.Add(1)
	case 3:
		m.changed.Add(1)
	}
	if offline {
		m.staleMiss.Add(1)
	}
}
func (g *Gateway) tryCache(n int, key string, clientIP netip.Addr, offline bool, q *dns.Msg, meter *accessMeter, stats *lookupStats, begin time.Time) (*dns.Msg, bool) {
	h := g.readHealth()[n]
	meter.selectNode(h, n)
	if h.IdentityError != "" || h.Healthy == offline || !h.allows(clientIP) || !h.readyAccess(offline) || !strings.HasPrefix(key, g.Config.Backends[n].Name+"/"+h.accessKey()) {
		return nil, false
	}
	hit := h.blockDecision(q, nil, clientIP)
	if isDenied(hit) {
		meter.blocked = true
		return g.finishBlocked(h, q, nil, clientIP, hit), true
	}
	if h.BlockPending && (!offline || h.blocks.appliedVersion == "") {
		return nil, false
	}
	if reply, mark := h.accessDecision(q, nil, clientIP); reply != nil {
		meter.mark = mark
		return reply, true
	}
	if !resolver.Cacheable(q) {
		return nil, false
	}
	// 普通条目在分片锁内一步完成资格检查和 LRU 更新。别名先在锁外核对整条链。
	sh := g.Cache.slot(key)
	sh.Lock()
	item := sh.items[key]
	if item == nil {
		sh.Unlock()
		stats.record("absent")
		return nil, false
	}
	x := item.Value.(*cachedReply)
	now := time.Now()
	state := cacheState(x, h, now)
	stale := state == "stale"
	if state != "fresh" && !(stale && offline) {
		sh.Unlock()
		stats.record(state)
		return nil, false
	}
	current := func(at time.Time) bool {
		snapshot := g.published.Load()
		if snapshot == nil {
			return false
		}
		latest := *snapshot
		active := &latest[n]
		if offline && !outage(latest) || active.Healthy != h.Healthy || active.Cluster != h.Cluster || active.cacheGeneration() != h.cacheGeneration() || active.namespace != h.namespace {
			return false
		}
		if active.access != h.access || active.blocks != h.blocks || active.floor != h.floor || active.acl != h.acl {
			return false
		}
		return meter.began == at.Unix() || active.allows(clientIP) && !active.blocked(q, nil, clientIP) && active.epoch() == meter.epoch
	}
	if len(x.aliases) == 0 {
		if !current(now) {
			sh.Unlock()
			stats.record("changed")
			return nil, false
		}
		g.Cache.touchLocked(sh, item, x, now, stale)
	}
	sh.Unlock()
	m := x.unpack(now, stale)
	if m == nil {
		stats.record("changed")
		return nil, false
	}
	if len(x.aliases) > 0 {
		if alias := h.blockDecision(q, m, clientIP); isDenied(alias) || hit == nil {
			hit = alias
		}
		if isDenied(hit) {
			meter.blocked = true
			return g.finishBlocked(h, q, m, clientIP, hit), true
		}
		if reply, mark := h.accessDecision(q, m, clientIP); reply != nil {
			meter.mark = mark
			return reply, true
		}
	}
	if len(x.aliases) > 0 && !g.Cache.touch(x, now, stale, func(at time.Time) bool {
		return current(at) && cacheState(x, h, at) == state && (now.Unix() == at.Unix() || !h.blocked(q, m, clientIP))
	}) {
		stats.record("changed")
		return nil, false
	}
	meter.receipt = x.receipt
	meter.mark = x.mark
	meter.served = true
	g.counters.eligible.Add(1)
	if x.negative {
		g.counters.negative.Add(1)
	}
	g.Metrics.Hits.Add(1)
	g.cacheLatency.Observe(begin)
	if stale {
		g.Metrics.Stale.Add(1)
	}
	if !offline && g.Config.Prefetch > 0 && x.Expires.Sub(now) <= g.Config.Prefetch {
		g.prefetch(n, q, clientIP.String(), x)
	}
	return g.finishBlocked(h, q, m, clientIP, hit), true
}
