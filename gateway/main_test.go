// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

func TestHeartbeatAloneControlsStaleAndRecovery(t *testing.T) {
	var health atomic.Bool
	health.Store(true)
	var fails atomic.Bool
	var queries atomic.Int32
	server := httptest.NewServer(platform.NewAuth("123456789012345678901234", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/heartbeat" {
			if !health.Load() {
				w.WriteHeader(503)
				return
			}
			platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "one", "version": "1", "query_acl": aclReport(0)})
			return
		}
		queries.Add(1)
		if fails.Load() {
			w.WriteHeader(503)
			return
		}
		q := new(dns.Msg)
		raw := make([]byte, r.ContentLength)
		r.Body.Read(raw)
		q.Unpack(raw)
		m := resolver.Failure(q, 0)
		rr, _ := dns.NewRR("a.example. 1 IN A 192.0.2.1")
		m.Answer = []dns.RR{rr}
		w.Header().Set("X-DNS-Version", "1")
		w.Header().Set("X-DNS-Cluster", "one")
		b, _ := m.Pack()
		w.Write(b)
	}))
	defer server.Close()
	g, e := New(Config{InternalPassword: "123456789012345678901234", Name: "g", Backends: []platform.Node{{Name: "b", URL: server.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if e != nil {
		t.Fatal(e)
	}
	g.check(context.Background(), 0)
	q := new(dns.Msg)
	q.SetQuestion("a.example.", dns.TypeA)
	r, e := g.Query(context.Background(), q, "10.0.0.1")
	if e != nil || len(r.Answer) != 1 {
		t.Fatalf("%v %s", e, r)
	}
	if _, err := g.Query(context.Background(), q, "10.0.0.1"); err != nil || queries.Load() != 1 {
		t.Fatal("正常缓存未命中", err)
	}
	count := func(h *platform.Latency) uint64 {
		var n uint64
		for _, v := range h.Counts() {
			n += v
		}
		return n
	}
	if count(&g.cacheLatency) != 1 || count(&g.forwardSuccess) != 1 || count(&g.forwardFailures) != 0 {
		t.Fatal("缓存和转发计数混淆")
	}
	for n := range g.Cache.Shards {
		s := &g.Cache.Shards[n]
		s.Lock()
		for _, item := range s.items {
			item.Value.(*cachedReply).Expires = time.Now().Add(-time.Second)
		}
		s.Unlock()
	}
	fails.Store(true)
	if _, e = g.Query(context.Background(), q, "10.0.0.1"); e == nil {
		t.Fatal("解析失败却使用过期缓存")
	}
	if !g.statuses()[0].Healthy {
		t.Fatal("解析失败改变健康状态")
	}
	health.Store(false)
	g.check(context.Background(), 0)
	before := queries.Load()
	r, e = g.Query(context.Background(), q, "10.0.0.1")
	if e != nil || r.Answer[0].Header().Ttl != 30 || queries.Load() != before {
		t.Fatalf("故障缓存异常 %v %s", e, r)
	}
	if count(&g.cacheLatency) != 2 || count(&g.forwardSuccess) != 1 || count(&g.forwardFailures) != 1 {
		t.Fatal("过期缓存或失败转发计数错误")
	}
	health.Store(true)
	g.check(context.Background(), 0)
	if _, e = g.Query(context.Background(), q, "10.0.0.1"); e == nil {
		t.Fatal("心跳恢复后仍使用过期缓存")
	}
}
func TestCacheIsolatesClients(t *testing.T) {
	c := NewCache(1<<20, 100)
	q := new(dns.Msg)
	q.SetQuestion("a.example.", dns.TypeA)
	m := resolver.Failure(q, 0)
	c.Put("client-a", m, cacheEntry{Created: time.Now(), Expires: time.Now().Add(time.Hour)})
	if _, ok, _ := c.Get("client-b", false); ok {
		t.Fatal("跨客户端缓存泄漏")
	}
}

func TestForwardFailureAttribution(t *testing.T) {
	const password = "local-test-password-123456"
	var failed atomic.Bool
	failed.Store(true)
	server := httptest.NewServer(platform.NewAuth(password, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/heartbeat" {
			platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "one", "version": "1", "query_acl": aclReport(0)})
			return
		}
		q := new(dns.Msg)
		raw, err := io.ReadAll(r.Body)
		if err != nil || q.Unpack(raw) != nil {
			t.Error("query")
			return
		}
		code := dns.RcodeSuccess
		if failed.Load() {
			code = dns.RcodeServerFailure
		}
		m := resolver.Failure(q, code)
		w.Header().Set("X-DNS-Version", "1")
		w.Header().Set("X-DNS-Cluster", "one")
		body, _ := m.Pack()
		w.Write(body)
	}))
	defer server.Close()
	g, err := New(Config{InternalPassword: password, Name: "test", Backends: []platform.Node{{Name: "b", URL: server.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	g.check(context.Background(), 0)
	q := new(dns.Msg).SetQuestion("slow.test.", dns.TypeA)
	for _, fail := range []bool{true, false} {
		failed.Store(fail)
		_, err := g.query(context.Background(), q, "192.0.2.1", time.Now().Add(-2600*time.Millisecond))
		if (err != nil) != fail {
			t.Fatal(fail, err)
		}
	}
	m := g.forwardSnapshot()
	all := m["counts"].([]uint64)
	bad := m["failed_counts"].([]uint64)
	via := m["servfail_counts"].(map[string][]uint64)["b"]
	if len(via) != len(bad) {
		t.Fatal(m)
	}
	var total, failures uint64
	for i, v := range all {
		total += v
		failures += bad[i]
		if bad[i] != via[i] || bad[i] > v {
			t.Fatal(m)
		}
	}
	if total != 2 || failures != 1 {
		t.Fatal(m)
	}
}

func TestRecoveryVersionInvalidatesUnexpiredCache(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	var version atomic.Int32
	version.Store(1)
	target := httptest.NewServer(platform.NewAuth("123456789012345678901234", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(503)
			return
		}
		platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "one", "version": fmt.Sprint(version.Load()), "query_acl": aclReport(0)})
	}))
	defer target.Close()
	g, e := New(Config{InternalPassword: "123456789012345678901234", Name: "g", Backends: []platform.Node{{Name: "b", URL: target.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if e != nil {
		t.Fatal(e)
	}
	g.check(context.Background(), 0)
	q := new(dns.Msg)
	q.SetQuestion("a.example.", dns.TypeA)
	g.Cache.Put("key", resolver.Failure(q, 0), cacheEntry{Backend: "b", Created: time.Now(), Expires: time.Now().Add(time.Hour)})
	healthy.Store(false)
	g.check(context.Background(), 0)
	version.Store(2)
	healthy.Store(true)
	g.check(context.Background(), 0)
	if g.Cache.stats()["cache_entries"] != 0 {
		t.Fatal("失联期间的数据变更未使旧缓存失效")
	}
}

type refusedWriter struct {
	dns.ResponseWriter
	response *dns.Msg
}

func (w *refusedWriter) RemoteAddr() net.Addr      { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (w *refusedWriter) WriteMsg(m *dns.Msg) error { w.response = m; return nil }
func TestRefusedSeparateFromErrors(t *testing.T) {
	g := &Gateway{health: []health{{Healthy: true}}}
	w := &refusedWriter{}
	g.ServeDNS(w, new(dns.Msg).SetQuestion("example.test.", dns.TypeA))
	if w.response.Rcode != dns.RcodeRefused || g.refused.Load() != 1 || g.blocked.Load() != 0 || g.Metrics.Errors.Load() != 0 {
		t.Fatal(w.response)
	}
}
