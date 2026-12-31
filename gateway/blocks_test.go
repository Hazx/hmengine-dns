// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

func TestBlockPolicyCacheOutageAndSync(t *testing.T) {
	const password = "123456789012345678901234"
	var loads, forwards atomic.Int64
	var offline, broken atomic.Bool
	type report struct {
		rev    uint64
		policy model.BlockPolicy
	}
	var latest atomic.Pointer[report]
	policy := model.BlockPolicy{Rules: []model.BlockRule{{Name: "**.deny.test.", View: "office"}}, Views: []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}}
	latest.Store(&report{1, policy})
	server := httptest.NewServer(platform.NewAuth(password, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		data := latest.Load()
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		switch r.URL.Path {
		case "/heartbeat":
			platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "pair", "version": "1", "block_version": data.policy.Version(), "query_acl": aclReport(data.rev)})
		case "/api/blocks":
			loads.Add(1)
			if broken.Load() {
				w.WriteHeader(503)
				return
			}
			platform.JSON(w, 200, map[string]any{"cluster_id": "pair", "block_version": data.policy.Version(), "policy": data.policy})
		default:
			forwards.Add(1)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	peer := httptest.NewServer(server.Config.Handler)
	defer peer.Close()
	g, err := New(Config{InternalPassword: password, Name: "g", Backends: []platform.Node{{Name: "a", URL: server.URL}, {Name: "b", URL: peer.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	g.check(ctx, 0)
	g.check(ctx, 1)
	if loads.Load() != 1 {
		t.Fatal("duplicate policy load")
	}
	q := new(dns.Msg).SetQuestion("www.deny.test.", dns.TypeA)
	alias := new(dns.Msg).SetQuestion("alias.test.", dns.TypeA)
	const office = "192.0.2.1"
	seed := func(ip string, question *dns.Msg, expired bool) {
		reply := new(dns.Msg).SetReply(question)
		if question == alias {
			rr, _ := dns.NewRR("alias.test. 300 IN CNAME www.deny.test.")
			reply.Answer = append(reply.Answer, rr)
		}
		rr, _ := dns.NewRR("www.deny.test. 300 IN A 192.0.2.15")
		reply.Answer = append(reply.Answer, rr)
		now := time.Now()
		if expired {
			now = now.Add(-time.Hour)
		}
		g.Cache.Put("a/"+ip+"/"+resolver.Key(question, ""), reply, cacheEntry{now, now.Add(300 * time.Second), "a", question.Question[0].Name, "A", "1"})
	}
	check := func(q *dns.Msg, ip string, code int) {
		m, err := g.Query(ctx, q, ip)
		if err != nil || m.Rcode != code || code == dns.RcodeNameError && (len(m.Answer) != 0 || resolver.TTL(m) != 30) {
			t.Errorf("unexpected response %v %v", err, m)
		}
	}
	for _, ip := range []string{office, "198.51.100.1"} {
		seed(ip, q, false)
		seed(ip, alias, false)
		code := dns.RcodeSuccess
		if ip == office {
			code = dns.RcodeNameError
		}
		check(q, ip, code)
		check(alias, ip, code)
	}
	latest.Store(&report{0, model.BlockPolicy{}})
	g.check(ctx, 1)
	check(q, office, dns.RcodeNameError)
	latest.Store(&report{2, model.BlockPolicy{Rules: []model.BlockRule{{Name: "**.deny.test."}}}})
	broken.Store(true)
	g.check(ctx, 0)
	if h := g.statuses()[0]; !h.Healthy || !h.BlockPending {
		t.Fatal(h)
	}
	check(q, office, dns.RcodeNameError)
	broken.Store(false)
	g.check(ctx, 0)
	if g.statuses()[0].BlockPending {
		t.Fatal("policy recovery failed")
	}
	offline.Store(true)
	g.check(ctx, 0)
	g.check(ctx, 1)
	seed(office, alias, true)
	check(alias, office, dns.RcodeNameError)
	check(q, "198.51.100.1", dns.RcodeNameError)
	if got := g.cacheWindowSnapshot(); got.Blocked != 6 || got.CacheHits != 2 || got.Stale != 0 || forwards.Load() != 0 {
		t.Fatal(got, forwards.Load())
	}
	offline.Store(false)
	latest.Store(&report{3, model.BlockPolicy{}})
	g.check(ctx, 0)
	check(q, office, dns.RcodeSuccess)
}

func TestConcurrentBlockReplacement(t *testing.T) {
	g, err := New(Config{InternalPassword: "123456789012345678901234", Name: "g", Backends: []platform.Node{{Name: "a", URL: "http://127.0.0.1:1"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	index, err := (model.BlockPolicy{Rules: []model.BlockRule{{Name: "*.example."}}}).Compile()
	if err != nil {
		t.Fatal(err)
	}
	g.health[0] = health{Healthy: true, Cluster: "one", acl: &queryACL{}, blocks: &blockSnapshot{index: index}}
	var wg sync.WaitGroup
	for n := 0; n < 16; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := new(dns.Msg).SetQuestion("a.b.example.", dns.TypeAAAA)
			for i := 0; i < 500; i++ {
				m, e := g.Query(context.Background(), q, "192.0.2.2")
				if e != nil || m.Rcode != dns.RcodeNameError {
					t.Error(m, e)
					return
				}
			}
		}()
	}
	for n := 1; n <= 100; n++ {
		g.mu.Lock()
		g.installBlocks("one", &blockSnapshot{revision: uint64(n), index: index})
		g.mu.Unlock()
	}
	wg.Wait()
	if g.cacheWindowSnapshot().Blocked != 8000 {
		t.Fatal("blocked requests counted incorrectly")
	}
}
