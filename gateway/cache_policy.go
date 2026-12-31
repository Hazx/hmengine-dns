// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
	"maps"
	"net/netip"
	"strings"
	"time"
)

// 仅保留实际命中的规则字段，不引用整份历史快照。未命中也参与逐跳比较。
type decision struct {
	id, action, group string
	generation        uint64
	until             int64
}

func outcome(p *model.Policy, typ uint16) decision {
	if p == nil {
		return decision{}
	}
	d := decision{id: p.ID, action: p.Effect(typ), generation: p.Generation, until: p.ExpiresAt}
	if d.action == "forward" {
		d.group = p.Value
	}
	return d
}

type dependencies struct {
	source decision
	names  []decision
}

func (d *dependencies) bytes() int64 {
	n := int64(112 + cap(d.names)*72)
	sum := func(v decision) { n += int64(len(v.id) + len(v.group) + len(v.action)) }
	sum(d.source)
	for _, v := range d.names {
		sum(v)
	}
	return n
}
func cnameTargets(m *dns.Msg) []string {
	var a []string
	if m != nil {
		for _, rr := range m.Answer {
			if c, ok := rr.(*dns.CNAME); ok {
				a = append(a, model.Name(c.Target))
			}
		}
	}
	return a
}
func (h health) dependencies(ip netip.Addr, name string, typ uint16, aliases []string, now int64) *dependencies {
	if h.access == nil || h.access.index == nil {
		return nil
	}
	a := h.access.index
	_, src := a.Source(ip, now)
	view := a.View(ip)
	var d *dependencies
	if src != nil {
		d = &dependencies{source: outcome(src, typ)}
	}
	for i := -1; i < len(aliases); i++ {
		if i >= 0 {
			name = aliases[i]
		}
		if p := a.Domain(name, view, typ, now); p != nil {
			if d == nil {
				d = &dependencies{}
			}
			if d.names == nil {
				d.names = make([]decision, len(aliases)+1)
			}
			d.names[i+1] = outcome(p, typ)
		}
	}
	return d
}
func (d *dependencies) matches(h health, ip netip.Addr, name string, typ uint16, aliases []string, now int64) bool {
	if h.access == nil || h.access.index == nil {
		return d == nil
	}
	a := h.access.index
	ok, src := a.Source(ip, now)
	var expected decision
	if d != nil {
		expected = d.source
	}
	if !ok || expected != outcome(src, typ) {
		return false
	}
	view := a.View(ip)
	for i := -1; i < len(aliases); i++ {
		if i >= 0 {
			name = aliases[i]
		}
		expected = decision{}
		if d != nil && len(d.names) > 0 {
			expected = d.names[i+1]
		}
		if expected != outcome(a.Domain(name, view, typ, now), typ) {
			return false
		}
	}
	return true
}
func (h health) sameDecision(old health, q, m *dns.Msg, ip netip.Addr, from, now int64) bool {
	a := cnameTargets(m)
	v := q.Question[0]
	return old.clientView(ip) == h.clientView(ip) && old.dependencies(ip, v.Name, v.Qtype, a, from).matches(h, ip, v.Name, v.Qtype, a, now)
}

func deadlineMin(t *int64, x int64) {
	if x > 0 && (*t == 0 || x < *t) {
		*t = x
	}
}
func (h health) decisionDeadline(q, m *dns.Msg, ip netip.Addr, now int64) int64 {
	if len(q.Question) != 1 {
		return 0
	}
	var end int64
	var access *model.AccessIndex
	var blocks *model.BlockIndex
	if h.access != nil {
		access = h.access.index
		if _, s := access.Source(ip, now); s != nil {
			deadlineMin(&end, s.ExpiresAt)
		}
	}
	if h.blocks != nil {
		blocks = h.blocks.index
	}
	if access == nil && blocks == nil {
		return end
	}
	av, bv := access.View(ip), blocks.View(ip)
	check := func(name string) {
		if p := access.Domain(name, av, q.Question[0].Qtype, now); p != nil {
			deadlineMin(&end, p.ExpiresAt)
		}
		if p := blocks.Decide(name, bv, now); p != nil {
			deadlineMin(&end, p.ExpiresAt)
		}
	}
	check(q.Question[0].Name)
	if m != nil {
		for _, rr := range m.Answer {
			if c, ok := rr.(*dns.CNAME); ok {
				check(c.Target)
			}
		}
	}
	return end
}

// 多个后端报告的摘要没有大小顺序，仅用有签名的 DNS 修订判定先后。
type revisionFence struct {
	from       string
	revision   uint64
	generation string
	change     *updateFilter
}

func (h health) outdated() bool {
	f := h.floor
	return f != nil && h.reportedBlockRevision <= f.revision && h.cacheGeneration() != f.generation
}
func (h health) superseded(x *cachedReply) bool {
	if !h.outdated() {
		return false
	}
	f := h.floor.change
	return f == nil || f.changed(x, h)
}

// 掉线副本可能跨过多次连续变更。快照已被查询线程读取，合并时只修改新建的集合。
func extendFence(peer, best health, d *model.CacheChange) *updateFilter {
	if fresh := compileChange(d, peer, best, ^uint64(0)); fresh != nil {
		return fresh
	}
	f := peer.floor
	if f == nil || f.change == nil || f.from != peer.cacheGeneration() || d == nil || d.From != f.generation {
		return nil
	}
	peer.CacheVersion = f.generation
	next := compileChange(d, peer, best, ^uint64(0))
	if next == nil {
		return nil
	}
	maps.Copy(next.names, f.change.names)
	maps.Copy(next.zones, f.change.zones)
	maps.Copy(next.groups, f.change.groups)
	if len(next.names)+len(next.zones)+len(next.groups) > 128 {
		return nil
	}
	next.views = next.views || f.change.views
	next.policies = next.policies || f.change.policies
	return next
}

func (g *Gateway) reconcile(n int, d *model.CacheChange) {
	current := g.health[n]
	if !current.Healthy || current.Cluster == "" {
		return
	}
	revision := current.reportedBlockRevision
	best := current
	for _, p := range g.health {
		if p.Cluster == current.Cluster && p.reportedBlockRevision > revision {
			best, revision = p, p.reportedBlockRevision
		}
	}
	for j := range g.health {
		p := &g.health[j]
		if p.Cluster != current.Cluster {
			continue
		}
		if p.floor != nil && p.floor.revision > revision {
			continue
		}
		// 健康摘除/恢复和到期可只改变缓存摘要而不增加 DNS 修订。
		// 同修订仅凭签名的连续变更链推进，不能以收到心跳的先后比较两个摘要。
		if p.floor != nil && (p.reportedBlockRevision > p.floor.revision || p.cacheGeneration() == p.floor.generation) {
			p.floor = nil
		}
		if p.reportedBlockRevision == revision {
			if d == nil || d.From == d.To || d.To != best.cacheGeneration() || current.cacheGeneration() != d.To {
				continue
			}
			if p.cacheGeneration() == d.To {
				p.floor = nil
				continue
			}
			if p.cacheGeneration() != d.From && (p.floor == nil || p.floor.generation != d.From) {
				continue
			}
		}
		if p.cacheGeneration() == best.cacheGeneration() {
			p.floor = nil
			continue
		}
		if p.floor != nil && p.floor.revision == revision && p.floor.generation == best.cacheGeneration() && p.floor.from == p.cacheGeneration() {
			continue
		}
		p.floor = &revisionFence{from: p.cacheGeneration(), revision: revision, generation: best.cacheGeneration(), change: extendFence(*p, best, d)}
	}
}
func cacheState(x *cachedReply, h health, at time.Time) string {
	if x == nil {
		return "absent"
	}
	if until := x.receipt.HardUntil; until > 0 && at.Unix() >= until {
		return "business"
	}
	if h.pendingChange.changed(x, h) || h.superseded(x) || x.receipt.CacheStamp != "" && x.view != h.clientView(x.source) && (h.access != nil || h.blocks != nil) {
		return "changed"
	}
	if h.access != nil && (x.receipt.Version != h.PolicyApplied || x.receipt.Epoch != h.access.index.Epoch(at.Unix())) {
		if x.receipt.Scope < 2 || !x.policy.matches(h, x.source, x.Name, x.qtype, x.aliases, at.Unix()) {
			return "changed"
		}
	}
	if !at.Before(x.Expires) {
		return "stale"
	}
	return "fresh"
}
func (g *Gateway) cacheEligibility(x *cachedReply, hs []health, at time.Time) string {
	for n, h := range hs {
		if h.Name != x.Backend && (n >= len(g.Config.Backends) || g.Config.Backends[n].Name != x.Backend) {
			continue
		}
		if !strings.HasPrefix(x.key, x.Backend+"/"+h.accessKey()) {
			return "changed"
		}
		state := cacheState(x, h, at)
		if state == "business" || state == "changed" {
			return state
		}
		if h.IdentityError != "" || !h.readyAccess(true) || !h.allows(x.source) || h.BlockPending && h.blocks.appliedVersion == "" {
			return "denied"
		}
		if h.blocks != nil && h.blocks.index != nil {
			idx := h.blocks.index
			view := idx.View(x.source)
			if isDenied(idx.Decide(x.Name, view, at.Unix())) {
				return "denied"
			}
			for _, a := range x.aliases {
				if isDenied(idx.Decide(a, view, at.Unix())) {
					return "denied"
				}
			}
		}
		return state
	}
	return "changed"
}
func (g *Gateway) prepareWrite(h health, ip netip.Addr, q, m *dns.Msg, receipt model.AccessReceipt, guard cacheGuard) cacheGuard {
	if receipt.Scope >= 2 {
		guard.deps = h.dependencies(ip, q.Question[0].Name, q.Question[0].Qtype, cnameTargets(m), time.Now().Unix())
	}
	return guard
}
func (g *Gateway) finishBlocked(h health, q, m *dns.Msg, ip netip.Addr, hit *model.BlockRule) *dns.Msg {
	result := g.finalDecision(q, m, h.Cluster, hit)
	if result != nil && hit != nil {
		deadline := h.decisionDeadline(q, m, ip, time.Now().Unix())
		deadlineMin(&deadline, hit.ExpiresAt)
		resolver.Cap(result, deadline)
		if isDenied(hit) {
			for _, v := range result.Ns {
				if a, ok := v.(*dns.SOA); ok {
					a.Minttl = min(a.Minttl, a.Hdr.Ttl)
				}
			}
		}
	}
	return result
}
