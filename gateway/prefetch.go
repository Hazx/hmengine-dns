// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
)

// 仅实际发出的请求占用回源名额。同一后端的前台请求和预刷新可共用一次签名查询。
func (g *Gateway) exchange(ctx context.Context, n int, q *dns.Msg, source, key string, h health, background bool) (forwardedReply, error) {
	limit := min(g.Config.QueryTimeout, g.Config.BackendTimeout)
	if end, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(end))
	}
	token := strconv.FormatUint(g.Cache.clearEpoch.Load(), 10) + "/" + strconv.Itoa(n) + "/" + strconv.FormatUint(h.identityEpoch, 10) + "\x00" + h.Cluster + "\x00" + h.cacheGeneration() + "\x00" + h.PolicyApplied + "\x00" + h.BlockVersion + "\x00" + key
	result, err, joined := g.exchangeCalls.DoBounded(ctx, token, limit, g.Config.WaitPerKey, g.Config.WaitTotal, func(work context.Context) (any, error) {
		select {
		case g.slots <- struct{}{}:
			defer func() { <-g.slots }()
		default:
			return nil, resolver.ErrBusy
		}
		if !background {
			g.engine.attempts.Add(1)
		}
		r := forwardedReply{backend: n}
		var err error
		r.message, r.version, r.cluster, r.hit, err = g.forward(work, n, q, source, h, &r.receipt)
		if err == nil && !g.readHealth()[n].sameLink(h) {
			err = errPeerChanged
		}
		g.peers[n].observe(err, background)
		return r, err
	})
	if joined && !background {
		g.engine.merged.Add(1)
	}
	if err != nil {
		return forwardedReply{}, err
	}
	return result.(forwardedReply), nil
}

func (h health) rejectResponse(start health, r forwardedReply) bool {
	// 落后副本只有追上已知版本才可重新提供新答案。允许后端先于下一轮心跳更新。
	if h.identityEpoch != start.identityEpoch || h.Instance != start.Instance || h.ResolveSchema >= 2 && r.receipt.PublishedRevision < start.PublishedRevision {
		return true
	}
	if h.outdated() && r.receipt.CacheStamp != h.floor.generation {
		return true
	}
	if h.Version != r.version {
		v, _, _ := strings.Cut(r.version, ":")
		rev, err := strconv.ParseUint(v, 10, 64)
		if err == nil && rev < h.reportedBlockRevision {
			return true
		}
		if start.Version == r.version && start.Version != h.Version {
			return true
		}
	}
	return h.cacheGeneration() != start.cacheGeneration() && r.receipt.CacheStamp != h.CacheVersion
}

func (c *Cache) discardPrevious(key string, guard cacheGuard) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sh := c.slot(key)
	sh.Lock()
	defer sh.Unlock()
	if e := sh.items[key]; e != nil {
		x := e.Value.(*cachedReply)
		if guard.original == x || guard.original == nil && x.sequence <= guard.before {
			c.remove(sh, e)
		}
	}
}
func (g *Gateway) commitAnswer(q *dns.Msg, ip netip.Addr, n int, key string, m *dns.Msg, version string, receipt model.AccessReceipt, h health, ttl uint32, guard cacheGuard) bool {
	if ttl == 0 {
		if !m.Truncated && (m.Rcode == dns.RcodeSuccess || m.Rcode == dns.RcodeNameError) {
			g.Cache.discardPrevious(key, guard)
			// 不保留同组等价查询已经被新结果取代的答案。仅删除开始请求时已有的项。
			if h.CacheVersion != "" && guard.before > 0 {
				suffix := ip.String() + "/" + resolver.Key(q, "")
				for j, other := range g.health {
					if j != n && other.Cluster == h.Cluster && other.CacheVersion == h.CacheVersion && other.PolicyApplied == h.PolicyApplied && other.clientView(ip) == h.clientView(ip) {
						g.Cache.discardPrevious(g.Config.Backends[j].Name+"/"+other.accessKey()+suffix, cacheGuard{before: guard.before})
					}
				}
			}
		}
		return false
	}
	now := time.Now()
	entry := cacheEntry{now, now.Add(time.Duration(ttl) * time.Second), g.Config.Backends[n].Name, model.Name(q.Question[0].Name), dns.TypeToString[q.Question[0].Qtype], version}
	return g.Cache.publish(key, m, entry, ip, h.clientView(ip), receipt, g.prepareWrite(h, ip, q, m, receipt, guard), receipt.Hit)
}

func (g *Gateway) due(x *cachedReply, at time.Time) bool {
	remaining := x.Expires.Sub(at)
	// 每个条目固定的 0~10% 偏移只缩短预取窗口，绝不提前突破比例上限。
	window := min(g.Config.Prefetch, time.Duration(float64(x.Expires.Sub(x.Created))*g.Config.PrefetchRatio))
	window -= time.Duration(uint64(window/1000) * ((x.sequence ^ g.prefetchSeed) * 7919 % 101))
	if remaining <= 0 || remaining > window {
		return false
	}
	s := g.Cache.slot(x.key)
	s.RLock()
	defer s.RUnlock()
	return x.hits >= uint64(g.Config.PrefetchMinHits) && !at.Before(x.nextRetry)
}
func (g *Gateway) prefetchFailed(x *cachedReply) {
	g.counters.failed.Add(1)
	s := g.Cache.slot(x.key)
	s.Lock()
	defer s.Unlock()
	if x.failures < 32 {
		x.failures++
	}
	wait := min(g.Config.RetryMax, g.Config.RetryMin<<min(x.failures-1, 20))
	x.nextRetry = time.Now().Add(wait)
}

func (g *Gateway) prefetch(n int, q *dns.Msg, source string, x *cachedReply) {
	if !g.due(x, time.Now()) {
		return
	}
	select {
	case g.prefetchSlots <- struct{}{}:
	default:
		g.engine.skipped.Add(1)
		return
	}
	key := x.key
	if _, loaded := g.prefetching.LoadOrStore(key, true); loaded {
		<-g.prefetchSlots
		return
	}
	q = q.Copy()
	guard := cacheGuard{original: x, before: g.Cache.watermark(), epoch: g.Cache.clearEpoch.Load(), guarded: true}
	go func() {
		defer func() { g.prefetching.Delete(key); <-g.prefetchSlots }()
		ip := netip.MustParseAddr(source)
		h := g.readHealth()[n]
		if !h.canForward() || h.BlockPending || h.blocked(q, nil, ip) || !h.allows(ip) || g.Cache.peek(key) != x || cacheState(x, h, time.Now()) != "fresh" {
			g.engine.skipped.Add(1)
			return
		}
		g.counters.started.Add(1)
		ctx, cancel := context.WithTimeout(context.Background(), min(g.Config.BackendTimeout, g.Config.QueryTimeout))
		defer cancel()
		r, err := g.exchange(ctx, n, q, source, key, h, true)
		if err == resolver.ErrBusy {
			g.engine.skipped.Add(1)
			return
		}
		if err != nil {
			g.prefetchFailed(x)
			return
		}
		g.mu.RLock()
		defer g.mu.RUnlock()
		latest := g.health[n]
		if !latest.canForward() || latest.Cluster != r.cluster || latest.Version != r.version || h.cacheGeneration() != latest.cacheGeneration() || latest.rejectResponse(h, r) ||
			r.receipt.CacheStamp != "" && r.receipt.CacheStamp != latest.CacheVersion || !latest.accepts(r.receipt) || !cacheableAccess(r.receipt) ||
			!strings.HasPrefix(key, g.Config.Backends[n].Name+"/"+latest.accessKey()) || isDenied(r.hit) || latest.BlockPending || latest.blocked(q, r.message, ip) || !latest.allows(ip) {
			g.counters.discarded.Add(1)
			return
		}
		if r.message.Truncated || r.message.Rcode != dns.RcodeSuccess && r.message.Rcode != dns.RcodeNameError {
			g.prefetchFailed(x)
			return
		}
		if g.commitAnswer(q, ip, n, key, r.message, r.version, r.receipt, latest, resolver.TTL(r.message), guard) {
			g.counters.success.Add(1)
		} else {
			g.counters.discarded.Add(1)
		}
	}()
}
