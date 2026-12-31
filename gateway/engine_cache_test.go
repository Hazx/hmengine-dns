// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

func TestEngineCacheDeadlinesAndInvalidation(t *testing.T) {
	c := NewCache(128<<20, 0)
	ip := netip.MustParseAddr("192.0.2.10")
	q := new(dns.Msg).SetQuestion("alias.example.", dns.TypeA)
	q.SetEdns0(1232, true)
	m := new(dns.Msg).SetReply(q)
	a, _ := dns.NewRR("alias.example. 60 IN CNAME target.example.")
	addr, _ := dns.NewRR("target.example. 120 IN A 192.0.2.1")
	m.Answer = []dns.RR{a}
	if resolver.TTL(m) != 0 {
		t.Fatal("无 SOA 的不完整别名不应缓存")
	}
	m.Answer = append(m.Answer, addr)
	m.SetEdns0(1232, true)
	extra, _ := dns.NewRR("other.example. 1 IN AAAA ::1")
	m.Extra = append(m.Extra, extra)
	if resolver.TTL(m) != 60 {
		t.Fatal("无关附加记录缩短有效期")
	}
	now := time.Now()
	store := func(key string, until int64) {
		c.putEngine(key, m, cacheEntry{now.Add(-time.Minute), now.Add(-time.Second), "b", "alias.example.", "A", "v1"}, ip, "", model.AccessReceipt{CacheStamp: "v1", HardUntil: until})
	}
	store("first", 0)
	store("gone", now.Unix()-1)
	if _, ok, _ := c.Get("gone", true); ok {
		t.Fatal("故障模式复用了已经到期的临时地址")
	}
	z, ok, expired := c.Get("first", true)
	if !ok || !expired || z.IsEdns0() != nil || z.Answer[0].Header().Ttl != 30 || len(z.Extra) != 0 {
		t.Fatal("过期响应或 OPT 未清理", z)
	}
	h := health{CacheVersion: "v2"}
	f := compileChange(&model.CacheChange{From: "v1", To: "v2", Names: []string{"target.example."}}, health{CacheVersion: "v1"}, h, c.watermark())
	h.pendingChange = f
	if _, ok, _ := c.get("first", true, nil, h); ok {
		t.Fatal("未隔离受影响的别名")
	}
	store("new", 0)
	g := Gateway{Cache: c, Config: Config{Backends: []platform.Node{{Name: "b"}}}, health: []health{h}}
	g.purgeDelta(0, h)
	if _, ok, _ := c.Get("new", true); !ok {
		t.Fatal("移除了水位之后的结果")
	}
	if _, ok, _ := c.Get("first", true); ok {
		t.Fatal("未移除旧缓存")
	}
}
func TestEngineBudgetFailoverAndResponseOrder(t *testing.T) {
	key := "test-internal-password-12345"
	var requests atomic.Int32
	slow := httptest.NewServer(platform.NewAuth(key, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("budget_ms") == "" {
			t.Error("缺少剩余预算")
		}
		time.Sleep(240 * time.Millisecond)
		w.WriteHeader(503)
	}))
	defer slow.Close()
	fast := httptest.NewServer(platform.NewAuth(key, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		raw, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		_ = q.Unpack(raw)
		m := new(dns.Msg).SetReply(q)
		for _, ip := range []string{"192.0.2.1", "192.0.2.2"} {
			a, _ := dns.NewRR("test.example. 60 IN A " + ip)
			m.Answer = append(m.Answer, a)
		}
		wire, _ := m.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		w.Header().Set("X-DNS-Cluster", "test")
		w.Header().Set("X-DNS-Version", "1")
		w.Write(wire)
	}))
	defer fast.Close()
	g, err := New(Config{Name: "gw", InternalPassword: key, QueryTimeout: 500 * time.Millisecond, BackendTimeout: 50 * time.Millisecond, Backends: []platform.Node{{Name: "a", URL: slow.URL}, {Name: "b", URL: fast.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	g.health = []health{{acl: &queryACL{}, Cluster: "test", Healthy: true, Version: "1"}, {acl: &queryACL{}, Cluster: "test", Healthy: true, Version: "1"}}
	q := new(dns.Msg).SetQuestion("test.example.", dns.TypeA)
	m, err := g.Query(context.Background(), q, "192.0.2.10")
	if err != nil || len(m.Answer) != 2 || requests.Load() != 1 || !g.health[0].Healthy {
		t.Fatal(err, m)
	}
	rec := model.AccessReceipt{Order: "rotate", Owner: "test.example.", SetID: "rr"}
	first := g.respond(q, m.Copy(), "192.0.2.10", rec)
	second := g.respond(q, m.Copy(), "192.0.2.10", rec)
	if first.Answer[0].String() == second.Answer[0].String() {
		t.Fatal("没有轮换")
	}
	rec.Order = "source"
	for range 5 {
		if g.respond(q, m.Copy(), "192.0.2.12", rec).Answer[0].String() != g.respond(q, m.Copy(), "192.0.2.12", rec).Answer[0].String() {
			t.Fatal("来源不稳定")
		}
	}
}
func BenchmarkEngineCacheHit(b *testing.B) {
	c := NewCache(128<<20, 0)
	q := new(dns.Msg).SetQuestion("service.example.", dns.TypeA)
	m := new(dns.Msg).SetReply(q)
	a, _ := dns.NewRR("service.example. 60 IN A 192.0.2.1")
	m.Answer = []dns.RR{a}
	now := time.Now()
	c.Put(resolver.Key(q, ""), m, cacheEntry{now, now.Add(time.Minute), "node", "service.example.", "A", "stamp"})
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, ok, _ := c.Get(resolver.Key(q, ""), false)
			if !ok {
				b.Fatal("缓存未命中")
			}
		}
	})
}
