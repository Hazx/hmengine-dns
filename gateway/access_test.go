// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPolicyHeartbeatCacheFailureAndRecovery(t *testing.T) {
	var revision, requests, downloads atomic.Int32
	var fail, offline atomic.Bool
	snapshots := []model.AccessSnapshot{
		{Schema: 1, Default: "allow", Rules: []model.Policy{{ID: "ok", Suffix: "a.example.", Match: "exact", Action: "allow"}}},
		{Schema: 1, Default: "allow", Rules: []model.Policy{{ID: "stop", Suffix: "alias.example.", Match: "exact", Action: "refuse"}}},
		{Schema: 1, Default: "refuse", Sources: []model.Policy{{ID: "range", CIDR: "192.0.2.0/24", Match: "source", Action: "allow"}}, Rules: []model.Policy{{ID: "bad", Suffix: "a.example.", Match: "exact", Action: "nxdomain"}}},
	}
	const password = "123456789012345678901234"
	server := httptest.NewServer(platform.NewAuth(password, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		rev := revision.Load()
		data := snapshots[rev]
		version := data.Version()
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		switch r.URL.Path {
		case "/heartbeat":
			platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "cluster", "version": fmt.Sprint(rev), "policy_version": version, "query_acl": aclReport(uint64(rev))})
		case "/api/policies/snapshot":
			downloads.Add(1)
			if fail.Load() {
				w.WriteHeader(503)
				return
			}
			platform.JSON(w, 200, map[string]any{"cluster_id": "cluster", "version": version, "snapshot": data})
		case "/api/resolve":
			requests.Add(1)
			q := new(dns.Msg)
			raw, _ := io.ReadAll(r.Body)
			if q.Unpack(raw) != nil {
				t.Error("DNS 请求无效")
				return
			}
			reply := new(dns.Msg).SetReply(q)
			for _, line := range []string{"a.example. 600 IN CNAME alias.example.", "alias.example. 600 IN A 192.0.2.5"} {
				rr, _ := dns.NewRR(line)
				reply.Answer = append(reply.Answer, rr)
			}
			meta, _ := json.Marshal(model.AccessReceipt{Version: version, Hit: model.AccessMark{ID: "ok", Action: "allow"}})
			w.Header().Set("Content-Type", "application/dns-message; access="+base64.RawURLEncoding.EncodeToString(meta))
			w.Header().Set("X-DNS-Version", fmt.Sprint(rev))
			w.Header().Set("X-DNS-Cluster", "cluster")
			body, _ := reply.Pack()
			w.Write(body)
		default:
			t.Error("未知请求", r.URL.Path)
		}
	}))
	defer server.Close()
	g, err := New(Config{Name: "gw", InternalPassword: password, Backends: []platform.Node{{Name: "b", URL: server.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	beat := func() { g.check(t.Context(), 0) }
	lookup := func(addr string, want int) {
		t.Helper()
		q := new(dns.Msg).SetQuestion("a.example.", dns.TypeA)
		m, e := g.Query(t.Context(), q, addr)
		if m.Rcode != want || want != 2 && e != nil || want != 0 && len(m.Answer) != 0 {
			t.Fatalf("期望 %d %v %s", want, e, m)
		}
	}
	beat()
	beat()
	lookup("192.0.2.1", 0)
	lookup("192.0.2.1", 0)
	if requests.Load() != 1 || downloads.Load() != 1 {
		t.Fatal("未复用缓存或策略快照")
	}
	offline.Store(true)
	beat()
	lookup("192.0.2.1", 0)
	offline.Store(false)
	revision.Store(1)
	fail.Store(true)
	beat()
	if !g.statuses()[0].Healthy || !g.statuses()[0].PolicyPending {
		t.Fatal("策略同步失败不应改变心跳健康")
	}
	lookup("192.0.2.1", 2)
	fail.Store(false)
	beat()
	lookup("192.0.2.1", 5)
	lookup("192.0.2.1", 5)
	revision.Store(2)
	beat()
	offline.Store(true)
	beat()
	lookup("198.51.100.1", 5)
	lookup("192.0.2.1", 3)
	stats := g.policyStats.report("cluster", 1440, "", time.Now().Unix())["totals"].(map[string]uint64)
	if stats["refuse"] != 2 || stats["source_refuse"] != 1 || stats["nxdomain"] != 1 || stats["allow"] != 3 {
		t.Fatal(stats)
	}
}
func TestPolicyRollingBoundaries(t *testing.T) {
	var stats accessStats
	for i := int64(1); i <= 1441; i++ {
		stats.count("one", i*60, model.AccessMark{}, model.AccessMark{ID: "a", Action: "refuse", Generation: uint64(i / 1441)}, false)
	}
	for _, m := range []int{15, 30, 60, 180, 360, 720, 1440} {
		result := stats.report("one", m, "a", 1441*60)
		if result["totals"].(map[string]uint64)["total"] != uint64(m) || len(result["rows"].([]*policyCounter)) != 2 {
			t.Fatal(m)
		}
		if stats.report("two", m, "", 1441*60)["totals"].(map[string]uint64)["total"] != 0 {
			t.Fatal("跨组统计")
		}
	}
}
