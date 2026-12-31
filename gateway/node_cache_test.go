// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
)

func cacheTestAPI(t *testing.T, g *Gateway, op string, q cacheOp, want int) map[string]any {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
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
		return cacheTestAPI(t, g, op, q, want)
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
	bad := q
	bad.Actor = "other"
	call("execute", bad, 409)
	g.health[0].Healthy = false
	g.modeEpoch.Add(1)
	call("execute", q, 409)
	g.health[0].Healthy = true
	g.modeEpoch.Add(1)
	call("execute", q, 409)
	q.Token = call("preview", q, 200)["token"].(string)
	// 即便两次心跳之间未提交清理，状态往返后仍必须重新预览。
	g.modeEpoch.Add(2)
	call("execute", q, 409)
	q.Token = call("preview", q, 200)["token"].(string)
	makeEntry(1, "192.0.2.2")
	makeEntry(1102, "192.0.2.3")
	for range 2 {
		got := call("execute", q, 200)
		if got["cleared"] != float64(1100) || got["expected"] != float64(1101) || got["skipped"] != float64(1) || got["freed_bytes"].(float64) <= 0 {
			t.Fatal("清理结果错误", got)
		}
	}
	got := call("receipt", q, 200)
	if g.Cache.entries != 2 || got["found"] != true || got["skipped"] != float64(1) || got["cleared"] != float64(1100) || call("receipt", bad, 200)["found"] != false {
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
	g, err := New(Config{Name: "gateway", InternalPassword: "123456789012345678901234", Backends: []platform.Node{{Name: "node", URL: "http://localhost:8053"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	g.health[0] = health{Name: "node", Healthy: true, PolicyPending: true, access: &policySnapshot{failure: "同步异常"}}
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

func TestCacheBrowseCompleteAnswerAndRanks(t *testing.T) {
	g := &Gateway{Cache: NewCache(2<<20, 0), health: []health{{Name: "b", Healthy: true, acl: &queryACL{}}}}
	now := time.Now()
	ip := netip.MustParseAddr("192.0.2.100")
	put := func(n, count int) {
		name := fmt.Sprintf("app%d.example.", n)
		m := new(dns.Msg).SetQuestion(name, dns.TypeA)
		m.Response = true
		for i := 1; i <= count; i++ {
			rr, err := dns.NewRR(fmt.Sprintf("%s 180 IN A 198.51.100.%d", name, i))
			if err != nil {
				t.Fatal(err)
			}
			m.Answer = append(m.Answer, rr)
		}
		key := "b/" + name
		g.Cache.putEngine(key, m, cacheEntry{now, now.Add(time.Duration(n) * time.Minute), "b", name, "A", "1"}, ip, "office", model.AccessReceipt{Group: "primary"})
		for range n {
			if _, ok, _ := g.Cache.Get(key, false); !ok {
				t.Fatal(key)
			}
		}
	}
	for n := 1; n <= 12; n++ {
		put(n, n)
	}
	q := cacheOp{Filter: cacheFilter{Origin: "upstream", Search: "198.51.100.9", Usable: "yes", State: "positive", Zone: "example"}, Sort: "hits", Desc: true, Page: 2, Size: 2}
	ask := func(q cacheOp) map[string]any { return cacheTestAPI(t, g, "query", q, 200) }
	first := func(list map[string]any) map[string]any { return list["items"].([]any)[0].(map[string]any) }
	list := ask(q)
	row := first(list)
	if list["schema"] != float64(2) || list["matched"] != float64(4) || row["name"] != "app10.example." || row["truncated"] != true || row["original_ttl"] != float64(600) || row["hits"] != float64(10) || row["group"] != "primary" {
		t.Fatal(list)
	}
	byID := cacheOp{Filter: cacheFilter{ID: row["id"].(string)}}
	full := first(ask(byID))
	if full["truncated"] != false || !strings.Contains(full["answer"].(string), "198.51.100.9") || full["hits"] != row["hits"] {
		t.Fatal(full)
	}
	q.Page = 1
	for _, sort := range []string{"bytes", "hits", "ttl"} {
		q.Sort = sort
		if first(ask(q))["name"] != "app12.example." {
			t.Fatal(sort)
		}
		q.Desc = false
		if first(ask(q))["name"] != "app9.example." {
			t.Fatal(sort)
		}
		q.Desc = true
	}
	// 复用槽位不复用搜索结果，之前匹配的消失，未匹配的可以立即加入。
	put(10, 2)
	put(7, 9)
	if first(ask(q))["name"] != "app12.example." || ask(byID)["matched"] != float64(0) {
		t.Fatal("旧槽位复用")
	}
	q.Desc = false
	if got := ask(q); got["matched"] != float64(4) || first(got)["name"] != "app7.example." {
		t.Fatal(got)
	}
	q.Sort = "last"
	q.Desc = true
	if first(ask(q))["name"] != "app7.example." {
		t.Fatal("最后使用排序")
	}
	cacheTestAPI(t, g, "query", cacheOp{Sort: "invalid"}, 400)
	for _, f := range []cacheFilter{{Origin: "x"}, {Usable: "true"}, {IncludeAliases: true}, {Name: "a", ID: "id", IncludeAliases: true}} {
		cacheTestAPI(t, g, "query", cacheOp{Filter: f}, 400)
	}
}

func TestCacheInventoryAliasPreviewAndPartial(t *testing.T) {
	g := &Gateway{Cache: NewCache(1<<20, 0), health: []health{{Healthy: true, Name: "b", acl: &queryACL{}}}}
	now := time.Now()
	ip := netip.MustParseAddr("192.0.2.111")
	put := func(name string, ttl time.Duration, hard int64, negative bool) {
		m := new(dns.Msg).SetQuestion(name, dns.TypeA)
		m.Response = true
		if negative {
			m.Rcode = dns.RcodeNameError
		} else {
			if name != "target.example." {
				alias, _ := dns.NewRR(name + " 120 IN CNAME target.example.")
				m.Answer = append(m.Answer, alias)
			}
			a, _ := dns.NewRR("target.example. 120 IN A 192.0.2.31")
			m.Answer = append(m.Answer, a)
		}
		g.Cache.putEngine("b/"+name, m, cacheEntry{now.Add(-time.Minute), now.Add(ttl), "b", name, "A", "1"}, ip, "", model.AccessReceipt{HardUntil: hard})
	}
	put("target.example.", time.Minute, 0, false)
	put("alias.example.", -time.Second, 0, false)
	put("business.example.", -time.Second, now.Unix()-3, false)
	put("empty.example.", time.Minute, 0, true)
	inv := g.cacheInventory(t.Context())
	if inv["negative"] != 1 || inv["hard_expired"] != 1 || inv["expired"] != 2 || inv["usable"] != 3 {
		t.Fatal(inv)
	}
	for k, v := range map[string]int{"negative": 1, "positive": 3, "business": 1, "stale": 1, "expired": 2, "active": 2} {
		if got := cacheTestAPI(t, g, "query", cacheOp{Filter: cacheFilter{State: k}}, 200); got["matched"] != float64(v) {
			t.Fatal(k, got)
		}
	}
	q := cacheOp{ID: "alias", Actor: "owner", Filter: cacheFilter{Name: "target.example", Usable: "yes", Origin: "local"}}
	if p := cacheTestAPI(t, g, "preview", q, 200); p["count"] != float64(1) {
		t.Fatal(p)
	}
	q.ID = "aliases"
	q.Filter.IncludeAliases = true
	p := cacheTestAPI(t, g, "preview", q, 200)
	if p["count"] != float64(2) || p["usable"] != p["count"] || p["alias_count"] != float64(1) || p["bytes"].(float64) <= 0 {
		t.Fatal(p)
	}
	q.Token = p["token"].(string)
	put("new.example.", time.Minute, 0, false)
	if got := cacheTestAPI(t, g, "execute", q, 200); got["result"] != "success" || got["cleared"] != float64(2) || got["freed_bytes"] != p["bytes"] {
		t.Fatal(got)
	}
	if g.Cache.entries != 3 || g.Cache.peek("b/business.example.") == nil || g.Cache.peek("b/new.example.") == nil {
		t.Fatal("越过预览范围")
	}
	// 在提交首个批次前发生模式切换，保留全部剩余条目并报告跳过数量。
	plan := &cachePlan{cmd: cacheOp{Filter: cacheFilter{All: true}}, until: g.Cache.watermark(), at: now, count: 3, epoch: g.modeEpoch.Load()}
	g.modeEpoch.Add(1)
	got := g.executeCachePlan(plan)
	if got.Result != "partial" || got.Cleared != 0 || got.Skipped != 3 || g.Cache.entries != 3 {
		t.Fatal(got)
	}
}
