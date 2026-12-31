// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

func TestRuleStatsSparseWindowAndGeneration(t *testing.T) {
	const now int64 = 1800000000
	stats := newBlockStats(false, time.Unix(now, 0))
	r := model.BlockRule{ID: "one", Name: "**.example."}
	stats.record("pair", &r, "www.example.", now)
	r.Matched = "alias.example."
	stats.record("pair", &r, "ignored.example.", now+60)
	stats.record("other", &r, "ignored.example.", now+60)
	r.Generation = 1
	stats.record("pair", &r, "ignored.example.", now+60)
	out := blockReport{Cluster: "pair"}
	stats.snapshot(&out, "one", now+120)
	if len(out.Rules) != 2 {
		t.Fatalf("%+v", out)
	}
	for _, row := range out.Rules {
		if row.CNAME != 1 || row.Generation == 0 && row.Direct != 1 || row.Generation == 1 && row.Direct != 0 || len(row.Hours) != 1 || len(row.Top) != 0 || row.Last != now+60 {
			t.Fatalf("%+v", row)
		}
	}
	stats.snapshot(&out, "one", now+86400)
	for _, row := range out.Rules {
		if row.Direct != 0 || row.Hits != 1 {
			t.Fatalf("%+v", row)
		}
	}
	stats.snapshot(&out, "", now+86460)
	if len(out.Rules) != 2 || out.Partial {
		t.Fatalf("%+v", out)
	}
	for _, row := range out.Rules {
		if row.Last != now+60 || row.Hits != 0 || len(row.Hours)+len(row.Top) != 0 {
			t.Fatalf("跨 24 小时只保留最近命中时间：%+v", row)
		}
	}
	stats.record("pair", &r, "ignored.example.", now+90000)
	stats.snapshot(&out, "one", now+90001)
	for _, row := range out.Rules {
		if row.Generation == 1 && (row.Hits != 1 || row.Last != now+90000) {
			t.Fatalf("恢复活跃后计数错误 %+v", row)
		}
	}
}

func TestRuleStatsBoundedAndOptionalDomains(t *testing.T) {
	const now int64 = 1800000000
	stats := newBlockStats(true, time.Unix(now, 0))
	r := model.BlockRule{ID: "one", Name: "**.example."}
	stats.record("pair", &r, "example.", now)
	for i := 0; i < 200; i++ {
		stats.record("pair", &r, "Hot.example.", now)
		stats.record("pair", &r, fmt.Sprintf("random-%d.example.", i), now)
	}
	out := blockReport{Cluster: "pair"}
	stats.snapshot(&out, "one", now)
	if len(out.Rules) != 1 || len(out.Rules[0].Top) != ruleDomainLimit || out.Rules[0].Top[0] != (topReport{Name: "hot.example.", Hits: 200}) || out.Rules[0].Hits != 401 {
		t.Fatalf("%+v", out)
	}
	for i := 1; i <= shardRuleLimit; i++ {
		r.Generation = uint64(i)
		stats.record("pair", &r, "hot.example.", now)
	}
	stats.snapshot(&out, "", now)
	if !out.Partial || len(out.Rules) != shardRuleLimit {
		t.Fatalf("未报告容量限制 %+v %d", out.Partial, len(out.Rules))
	}
	for i := range stats.shards {
		if stats.shards[i].domains > shardDomainLimit {
			t.Fatal("子域统计超过上限")
		}
	}
	other := blockReport{Cluster: "other"}
	stats.snapshot(&other, "", now)
	if other.Partial {
		t.Fatal("错误地将其他组标记为不完整")
	}
	stats.expire(now + 86400)
	for i := range stats.shards {
		if stats.shards[i].domains > 0 || stats.shards[i].count > 0 {
			t.Fatal("离线期间未清理过期的计数及域名")
		}
	}
	stats.record("pair", &r, "fresh.example.", now+86400)
	out = blockReport{Cluster: "pair"}
	stats.snapshot(&out, "one", now+86400)
	if out.Partial || len(out.Rules) != shardRuleLimit {
		t.Fatalf("容量不足时未优先淘汰历史身份 %v %d", out.Partial, len(out.Rules))
	}
	for _, row := range out.Rules {
		if row.Generation == 0 {
			t.Fatal("未淘汰最早的历史身份")
		}
	}
}

func TestPolicyChangeKeepsCacheAndCountsFinalResponses(t *testing.T) {
	const secret = "123456789012345678901234"
	var loads atomic.Int32
	var rev atomic.Uint64
	base := model.BlockRule{ID: "wild", Name: "**.example."}
	allow := model.BlockRule{ID: "allow", Name: "www.example.", Action: "allow"}
	policies := []model.BlockPolicy{
		{},
		{Rules: []model.BlockRule{base}},
		{Rules: []model.BlockRule{base, allow}},
	}
	server := httptest.NewServer(platform.NewAuth(secret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		v := rev.Load()
		if v >= 3 {
			w.WriteHeader(503)
			return
		}
		policy := policies[v]
		switch r.URL.Path {
		case "/heartbeat":
			platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "one", "version": fmt.Sprint(v), "cache_version": "fixed", "block_version": policy.Version(), "query_acl": aclReport(v)})
		case "/api/blocks":
			platform.JSON(w, 200, map[string]any{"cluster_id": "one", "block_version": policy.Version(), "policy": policy})
		default:
			loads.Add(1)
			wire, _ := io.ReadAll(r.Body)
			q := new(dns.Msg)
			if err := q.Unpack(wire); err != nil {
				t.Error(err)
				return
			}
			m := aclAnswer(q)
			if q.Question[0].Name == "alias.test." {
				rr, _ := dns.NewRR("alias.test. 300 IN CNAME x.example.")
				m.Answer = append([]dns.RR{rr}, m.Answer...)
			}
			if q.Question[0].Name == "remote.test." {
				target := base
				target.Matched = "remote.example."
				data, _ := json.Marshal(target)
				w.Header().Set("Content-Type", "application/dns-message; blocked=1; rule="+base64.RawURLEncoding.EncodeToString(data))
				m = model.BlockedReply(q)
				time.Sleep(20 * time.Millisecond)
			}
			w.Header().Set("X-DNS-Version", fmt.Sprint(v))
			w.Header().Set("X-DNS-Cluster", "one")
			data, _ := m.Pack()
			_, _ = w.Write(data)
		}
	}))
	defer server.Close()
	g, err := New(Config{InternalPassword: secret, Name: "g", Backends: []platform.Node{{Name: "a", URL: server.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	check := func(name string, code int) {
		t.Helper()
		q := new(dns.Msg).SetQuestion(name, dns.TypeA)
		m, err := g.Query(ctx, q, "192.0.2.11")
		if err != nil || m.Rcode != code {
			t.Errorf("%s %v %v", name, err, m)
		}
	}
	g.check(ctx, 0)
	for _, n := range []string{"www.example.", "alias.test.", "other.test."} {
		check(n, dns.RcodeSuccess)
	}
	rev.Store(1)
	g.check(ctx, 0)
	check("www.example.", dns.RcodeNameError)
	check("alias.test.", dns.RcodeNameError)
	check("other.test.", dns.RcodeSuccess)
	rev.Store(2)
	g.check(ctx, 0)
	check("www.example.", dns.RcodeSuccess)
	check("alias.test.", dns.RcodeNameError)
	check("other.test.", dns.RcodeSuccess)
	if loads.Load() != 3 {
		t.Fatalf("不相关缓存被清除，回源 %d 次", loads.Load())
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); check("remote.test.", dns.RcodeNameError) }()
	}
	wg.Wait()
	rev.Store(3)
	g.check(ctx, 0)
	check("www.example.", dns.RcodeSuccess)
	check("alias.test.", dns.RcodeNameError)
	if g.blocked.Load() != 24 {
		t.Fatal("实际屏蔽次数", g.blocked.Load())
	}
	report := func(cluster, id string, code int) blockReport {
		req := httptest.NewRequest("GET", "/api/blocks/stats?cluster_id="+cluster+"&id="+id, nil)
		if err := platform.NewAuth(secret, nil).SignRequest(req); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		g.Handler().ServeHTTP(w, req)
		var res blockReport
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &res) != nil || w.Header().Get(platform.SignatureHeader) == "" {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return res
	}
	out := report("one", "wild", 200)
	if out.Version != policies[2].Version() || out.Applied == 0 || out.Healthy || out.Error == "" || out.Pending || len(out.Rules) != 1 || out.Rules[0].Direct != 1 || out.Rules[0].CNAME != 23 || out.Rules[0].Hits != 24 || out.Partial {
		t.Fatalf("%+v", out)
	}
	out = report("one", "allow", 200)
	if len(out.Rules) != 1 || out.Rules[0].Hits != 2 {
		t.Fatalf("%+v", out)
	}
	if res := report("other", "", 404); res.Cluster != "other" {
		t.Fatalf("%+v", res)
	}
	q := new(dns.Msg).SetQuestion("remote.test.", dns.TypeA)
	if _, found, _ := g.Cache.Get("a/192.0.2.11/"+resolver.Key(q, ""), true); found {
		t.Fatal("将屏蔽响应存入缓存")
	}
}

func TestSignedSnapshotAcrossMixedBackendsAndReconnection(t *testing.T) {
	const secret = "123456789012345678901234"
	type report struct {
		revision        uint64
		policy          model.BlockPolicy
		offline, failed bool
	}
	legacy := model.BlockPolicy{Rules: []model.BlockRule{{Name: "**.example."}}}
	current := model.BlockPolicy{Rules: []model.BlockRule{{Name: "**.example.", ID: "live"}}}
	changed := model.BlockPolicy{Rules: []model.BlockRule{{Name: "**.example.", ID: "live"}, {Name: "a.example.", ID: "permit", Action: "allow"}}}
	var peer [2]atomic.Pointer[report]
	peer[0].Store(&report{revision: 1, policy: legacy})
	peer[1].Store(&report{revision: 1, policy: current})
	cfg := Config{Name: "g", InternalPassword: secret, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}}
	for i := range peer {
		server := httptest.NewServer(platform.NewAuth(secret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			st := peer[i].Load()
			if st.offline {
				w.WriteHeader(503)
				return
			}
			if r.URL.Query().Get("blocks") != "2" {
				t.Error("未声明快照能力")
			}
			if r.URL.Path == "/api/resolve" {
				wire, _ := io.ReadAll(r.Body)
				q := new(dns.Msg)
				if err := q.Unpack(wire); err != nil {
					t.Error(err)
					return
				}
				m := aclAnswer(q)
				if st.revision == 1 {
					w.Header().Set("Content-Type", "application/dns-message; blocked=1")
					m = model.BlockedReply(q)
				}
				w.Header().Set("X-DNS-Cluster", "one")
				w.Header().Set("X-DNS-Version", fmt.Sprint(st.revision))
				raw, _ := m.Pack()
				_, _ = w.Write(raw)
			} else if r.URL.Path == "/heartbeat" {
				platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "one", "version": fmt.Sprint(st.revision), "block_version": st.policy.Version(), "query_acl": aclReport(st.revision)})
			} else if st.failed {
				w.WriteHeader(503)
			} else {
				platform.JSON(w, 200, map[string]any{"cluster_id": "one", "block_version": st.policy.Version(), "policy": st.policy})
			}
		}))
		t.Cleanup(server.Close)
		cfg.Backends = append(cfg.Backends, platform.Node{Name: fmt.Sprint(i), URL: server.URL})
	}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	g.check(ctx, 0)
	if g.health[0].blocks.identified {
		t.Fatal("旧后端被当作新格式")
	}
	g.check(ctx, 1)
	g.check(ctx, 0)
	verify := func(applied, expected string, pending bool) {
		t.Helper()
		for _, h := range g.statuses() {
			if h.blocks.appliedVersion != applied || h.blocks.version != expected || h.BlockPending != pending || !h.blocks.identified {
				t.Fatalf("集群未共享正确的快照 %+v", h.blocks)
			}
		}
	}
	verify(current.Version(), current.Version(), false)
	peer[1].Store(&report{revision: 2, policy: changed, failed: true})
	g.check(ctx, 1)
	g.check(ctx, 0)
	verify(current.Version(), changed.Version(), true)
	if !g.health[0].behindBlockPolicy() || g.health[1].behindBlockPolicy() || !g.health[1].Healthy {
		t.Fatal("心跳与同步状态混淆")
	}
	peer[0].Store(&report{offline: true})
	peer[1].Store(&report{offline: true})
	g.check(ctx, 0)
	g.check(ctx, 1)
	q := new(dns.Msg).SetQuestion("a.example.", dns.TypeA)
	if m, e := g.Query(ctx, q, "192.0.2.1"); e != nil || m.Rcode != dns.RcodeNameError {
		t.Fatal("离线未保留最后一次可用快照", e, m)
	}
	peer[0].Store(&report{revision: 2, policy: changed})
	g.check(ctx, 0)
	verify(changed.Version(), changed.Version(), false)
	peer[1].Store(&report{revision: 1, policy: current})
	g.check(ctx, 1)
	verify(changed.Version(), changed.Version(), false)
	if hit := g.health[1].blocks.index.Decide("a.example.", "", time.Now().Unix()); hit == nil || hit.ID != "permit" {
		t.Fatalf("恢复后例外未生效 %v", hit)
	}
	old := g.statuses()[1]
	ip := netip.MustParseAddr("192.0.2.1")
	alias := old.recheckAlias(&model.BlockRule{Matched: "still.example."}, ip)
	if alias == nil || alias.ID != "live" || alias.Matched != "still.example." || old.recheckAlias(&model.BlockRule{Matched: "a.example."}, ip) != nil {
		t.Fatal("未按当前快照复查旧副本返回的 CNAME 目标")
	}
	// 轮询先命中落后副本时应向已同步成员重试，不能把旧的屏蔽响应作为最终结果。
	g.next.Store(1)
	m, err := g.Query(ctx, q, "192.0.2.1")
	if err != nil || m.Rcode != dns.RcodeSuccess || len(m.Answer) != 1 || g.blocked.Load() != 1 {
		t.Fatalf("未重试落后副本返回的屏蔽结果 %s %v", m, err)
	}
}
