// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

func TestDiagnosticCacheExactAndReadOnly(t *testing.T) {
	g := &Gateway{Config: Config{Backends: []platform.Node{{Name: "a"}}}, Cache: NewCache(1<<20, 20), health: []health{{Name: "a", Cluster: "local", Healthy: true, Version: "2", acl: &queryACL{}}}}
	ip := netip.MustParseAddr("192.0.2.5")
	q := new(dns.Msg).SetQuestion("service.test.", dns.TypeA)
	m := new(dns.Msg).SetReply(q)
	rr, _ := dns.NewRR("service.test. 300 IN A 192.0.2.1")
	m.Answer = []dns.RR{rr}
	key := "a/" + ip.String() + "/" + resolver.Key(q, "")
	now := time.Now()
	put := func(expires time.Time) {
		g.Cache.put(key, m, cacheEntry{now.Add(-time.Minute), expires, "a", "service.test.", "A", "2"}, ip, "")
	}
	put(now.Add(time.Minute))
	g.next.Store(17)
	x := g.Cache.peek(key)
	last := x.lastUsed
	for range 3 {
		q.Id++
		r := g.inspect(context.Background(), q, ip)
		msg := new(dns.Msg)
		if r.Origin != "网关缓存" || msg.Unpack(r.Wire) != nil || msg.Id != q.Id || msg.Answer[0].Header().Ttl > 240 {
			t.Fatal(r)
		}
	}
	if x.hits != 0 || !x.lastUsed.Equal(last) || g.next.Load() != 17 || g.Metrics.Hits.Load() != 0 {
		t.Fatal("诊断影响业务")
	}
	for _, row := range []struct {
		q  *dns.Msg
		ip netip.Addr
	}{
		{q.Copy().SetEdns0(1232, true), ip}, {q, netip.MustParseAddr("192.0.2.6")}} {
		r := g.inspect(context.Background(), row.q, row.ip)
		if len(r.Wire) != 0 || r.Origin != "待转发" || !strings.Contains(strings.Join(r.Steps, " "), "同名缓存") {
			t.Fatal(r)
		}
	}
	put(now.Add(-time.Second))
	if r := g.inspect(context.Background(), q, ip); r.Origin != "待转发" {
		t.Fatal(r)
	}
	g.health[0].Healthy = false
	r := g.inspect(context.Background(), q, ip)
	result := new(dns.Msg)
	if r.Origin != "过期缓存" || result.Unpack(r.Wire) != nil || result.Answer[0].Header().Ttl != 30 || g.Cache.peek(key).staleHits != 0 {
		t.Fatal(r)
	}
	if r := g.inspect(context.Background(), q, ip.Next()); r.Origin != "无可用后端" {
		t.Fatal(r)
	}
	g.health[0].acl.prefixes = []netip.Prefix{netip.MustParsePrefix("192.0.2.64/26")}
	if r := g.inspect(context.Background(), q, ip); r.Origin != "来源拒绝" {
		t.Fatal(r)
	}
}
