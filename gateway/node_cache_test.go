// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestNodeCacheBrowsePreviewAndIdempotency(t *testing.T) {
	g := &Gateway{Cache: NewCache(16<<20, 0), health: []health{{Healthy: true}}}
	now := time.Now()
	makeEntry := func(i int, addr string) {
		name := fmt.Sprintf("app%d.example.", i)
		m := new(dns.Msg).SetQuestion(name, dns.TypeA)
		m.Response = true
		rr, err := dns.NewRR(name + " 60 IN A " + addr)
		if err != nil {
			t.Fatal(err)
		}
		m.Answer = []dns.RR{rr}
		ttl := time.Hour
		if i == 0 {
			ttl = -time.Second
		}
		g.Cache.put(name, m, cacheEntry{now, now.Add(ttl), "b", name, "A", "1"}, netip.MustParseAddr("192.0.2.3"), "office", model.AccessMark{})
	}
	for i := range 1101 {
		makeEntry(i, "192.0.2.1")
	}
	if _, ok, expired := g.Cache.Get("app0.example.", true); !ok || !expired {
		t.Fatal("故障缓存命中失败")
	}
	call := func(op string, q cacheOp, want int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(q)
		req := httptest.NewRequest("POST", "/api/cache/"+op, bytes.NewReader(raw))
		w := httptest.NewRecorder()
		g.cacheAPI(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d %s", op, w.Code, w.Body.String())
		}
		var result map[string]any
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal(w.Body.String())
		}
		return result
	}
	list := call("query", cacheOp{Page: 45, Size: 25, Filter: cacheFilter{Source: "192.0.2.0/24", View: "office", Search: "192.0.2.1"}}, 200)
	if list["matched"] != float64(1101) || len(list["items"].([]any)) != 1 || list["expired"] != float64(1) {
		t.Fatal(list)
	}
	expired := call("query", cacheOp{Filter: cacheFilter{State: "expired"}}, 200)
	item := expired["items"].([]any)[0].(map[string]any)
	if item["stale_hits"] != float64(1) || item["hits"] != float64(1) || item["ttl"] != float64(0) {
		t.Fatal(item)
	}
	q := cacheOp{ID: "one", Actor: "user"}
	for _, f := range []cacheFilter{{}, {Zone: "  "}, {Zone: "."}, {All: true, Type: "A"}, {Search: "app"}, {Source: "192.0.2.2/24"}} {
		q.Filter = f
		call("preview", q, 400)
	}
	q.Filter = cacheFilter{Type: "A", Zone: "example", Backend: "b", View: "office"}
	p := call("preview", q, 200)
	q.Token = p["token"].(string)
	makeEntry(1, "192.0.2.2")
	makeEntry(1102, "192.0.2.3")
	bad := q
	bad.Actor = "other"
	call("execute", bad, 409)
	g.health[0].Healthy = false
	call("execute", q, 409)
	g.health[0].Healthy = true
	for range 2 {
		if call("execute", q, 200)["cleared"] != float64(1100) {
			t.Fatal("清理结果错误")
		}
	}
	if g.Cache.entries != 2 || call("receipt", q, 200)["found"] != true {
		t.Fatal("回执或写入序号保护错误")
	}
}
func TestNodeCacheConcurrentScans(t *testing.T) {
	c := NewCache(1<<20, 100)
	done := make(chan bool)
	go func() {
		defer close(done)
		for i := range 1200 {
			c.Put(fmt.Sprint(i%150), new(dns.Msg).SetQuestion("example.", dns.TypeA), cacheEntry{Created: time.Now(), Name: "example.", Expires: time.Now().Add(time.Hour)})
			c.Get(fmt.Sprint(i%150), false)
		}
	}()
	for range 60 {
		_, err := c.walk(t.Context(), cacheFilter{}, time.Now(), c.watermark(), 0, 25, false)
		if err != nil {
			t.Fatal(err)
		}
		c.Clear("", "example", "", "")
	}
	<-done
	c.Clear("", "", "", "")
	if c.entries != 0 || c.used != 0 {
		t.Fatal(c.entries, c.used)
	}
}

func TestNodeReadinessIndependentOfHeartbeat(t *testing.T) {
	g := &Gateway{Cache: NewCache(10000, 0), health: []health{{Name: "node", Healthy: true, PolicyPending: true, access: &policySnapshot{failure: "同步异常"}}}, Config: Config{Name: "gateway", InternalPassword: "123456789012345678901234"}}
	req := httptest.NewRequest("GET", "http://localhost/api/status", nil)
	if err := platform.NewAuth(g.Config.InternalPassword, nil).SignRequest(req); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, req)
	var got struct {
		Ready    int
		Outage   bool
		Backends []health
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Ready != 0 || got.Outage || len(got.Backends) != 1 || !got.Backends[0].Healthy || got.Backends[0].Ready {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
