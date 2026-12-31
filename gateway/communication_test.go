// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func linkFixture(t *testing.T, handlers ...http.HandlerFunc) *Gateway {
	t.Helper()
	cfg := Config{Name: "gw", InternalPassword: cacheTestSecret, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}, Heartbeat: 100 * time.Millisecond, HeartbeatTimeout: time.Second, SnapshotRetry: 100 * time.Millisecond, SnapshotTimeout: 4 * time.Second}
	for i, h := range handlers {
		s := httptest.NewServer(platform.NewAuth(cacheTestSecret, nil).Wrap(h))
		t.Cleanup(s.Close)
		cfg.Backends = append(cfg.Backends, platform.Node{Name: []string{"one", "two"}[i], URL: s.URL})
	}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Links.CloseIdleConnections)
	return g
}
func TestHeartbeatIndependentOfSnapshotWait(t *testing.T) {
	data := model.AccessSnapshot{Schema: 1, Default: "allow"}
	version := data.Version()
	var beats atomic.Int32
	started, release := make(chan struct{}, 1), make(chan struct{})
	g := linkFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/heartbeat":
			beats.Add(1)
			if r.URL.Query().Get("acl_schema") != "2" {
				t.Error("缺少心跳能力声明")
			}
			platform.JSON(w, 200, map[string]any{"healthy": true, "name": "one", "instance_id": "a", "cluster_id": "c", "version": "1", "policy_version": version, "query_acl": map[string]any{"revision": 1, "policy_digest": version}})
		case "/api/policies/snapshot":
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
			platform.JSON(w, 200, map[string]any{"cluster_id": "c", "version": version, "revision": 1, "snapshot": data})
		default:
			t.Error("不应在策略应用前回源")
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go g.Heartbeat(ctx)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("未开始快照下载")
	}
	deadline := time.Now().Add(2 * time.Second)
	for beats.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	h := g.readHealth()[0]
	if beats.Load() < 3 || !h.Healthy || !h.PolicyPending || h.canForward() {
		t.Fatal(beats.Load(), h)
	}
	close(release)
	deadline = time.Now().Add(2 * time.Second)
	for !g.readHealth()[0].canForward() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if h = g.readHealth()[0]; !h.canForward() || h.PolicyApplied != version {
		t.Fatal(h)
	}
}
func TestSnapshotUsesMatchingPeerAndRejectsLateResult(t *testing.T) {
	data := model.AccessSnapshot{Schema: 1, Default: "allow"}
	v := data.Version()
	var downloads [2]atomic.Int32
	serve := func(i int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/heartbeat" {
				platform.JSON(w, 200, map[string]any{"healthy": true, "name": []string{"one", "two"}[i], "cluster_id": "c", "instance_id": []string{"a", "b"}[i], "version": "1", "policy_version": v, "query_acl": aclReport(1)})
				return
			}
			downloads[i].Add(1)
			if i == 0 {
				w.WriteHeader(503)
				return
			}
			platform.JSON(w, 200, map[string]any{"cluster_id": "c", "version": v, "revision": 1, "snapshot": data})
		}
	}
	g := linkFixture(t, serve(0), serve(1))
	g.probe(t.Context(), 0)
	g.probe(t.Context(), 1)
	old := g.readHealth()[0]
	obsolete := old
	obsolete.Instance = "old"
	if g.commitSnapshot(0, obsolete, policyKind, v, nil, &policySnapshot{revision: 1, version: v, applied: v}) {
		t.Fatal("旧实例结果被采用")
	}
	g.syncSnapshot(t.Context(), 0, policyKind)
	if downloads[0].Load() != 1 || downloads[1].Load() != 1 {
		t.Fatal(downloads[0].Load(), downloads[1].Load())
	}
	for _, h := range g.statuses() {
		if !h.canForward() || h.PolicyApplied != v {
			t.Fatal(h)
		}
	}
}
func TestVersionedResolveFallbackAndPeerCounters(t *testing.T) {
	data := model.AccessSnapshot{Schema: 1, Default: "allow"}
	version := data.Version()
	service := func(name string, wrong bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/heartbeat" {
				platform.JSON(w, 200, map[string]any{"healthy": true, "name": name, "instance_id": "instance-" + name, "cluster_id": "c", "version": "1", "published_revision": 1, "resolve_schema": 2, "policy_version": version, "query_acl": aclReport(1)})
				return
			}
			if r.URL.Path == "/api/policies/snapshot" {
				platform.JSON(w, 200, map[string]any{"cluster_id": "c", "version": version, "revision": 1, "snapshot": data})
				return
			}
			if r.URL.Query().Get("resolve_schema") != "2" || r.URL.Query().Get("budget_ms") == "" {
				t.Error("缺少请求预算或解析协议")
			}
			raw, _ := io.ReadAll(r.Body)
			q := new(dns.Msg)
			if q.Unpack(raw) != nil {
				t.Error("未收到 DNS 请求")
				return
			}
			m := aclAnswer(q)
			wire, _ := m.Pack()
			meta := model.ResolveMeta{Schema: 2, Backend: name, Instance: "instance-" + name, Cluster: "c", Version: "1", Published: 1, Receipt: model.AccessReceipt{Version: version, CacheStamp: "1", Scope: 2}}
			if wrong {
				meta.Instance = "superseded"
			}
			body, err := meta.Pack(wire)
			if err != nil {
				t.Error(err)
				return
			}
			w.Header().Set("Content-Type", model.ResolveMedia)
			_, _ = w.Write(body)
		}
	}
	g := linkFixture(t, service("one", true), service("two", false))
	for i := range g.health {
		g.check(t.Context(), i)
	}
	q := new(dns.Msg).SetQuestion("a.example.", dns.TypeA)
	m, e := g.Query(t.Context(), q, "192.0.2.1")
	if e != nil || m == nil || m.Rcode != dns.RcodeSuccess {
		t.Fatal(e, m)
	}
	first, second := g.peers[0].snapshot(), g.peers[1].snapshot()
	if first["discarded"] != 1 || first["failed"] != 1 || second["success"] != 1 || second["retried"] != 1 || second["recovered"] != 1 || !g.health[0].Healthy {
		t.Fatal(first, second)
	}
}
func TestInFlightOldInstanceAndLimits(t *testing.T) {
	var changed atomic.Bool
	ready, resume := make(chan struct{}, 1), make(chan struct{})
	g := linkFixture(t, func(w http.ResponseWriter, r *http.Request) {
		id := "original"
		if changed.Load() {
			id = "new"
		}
		if r.URL.Path == "/heartbeat" {
			platform.JSON(w, 200, map[string]any{"healthy": true, "name": "one", "instance_id": id, "cluster_id": "c", "version": "1", "query_acl": aclReport(1)})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if q.Unpack(raw) != nil {
			t.Error("DNS 请求无效")
			return
		}
		ready <- struct{}{}
		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}
		wire, _ := aclAnswer(q).Pack()
		w.Header().Set("X-DNS-Cluster", "c")
		w.Header().Set("X-DNS-Version", "1")
		w.Write(wire)
	})
	g.check(t.Context(), 0)
	result := make(chan error, 1)
	go func() {
		_, e := g.Query(t.Context(), new(dns.Msg).SetQuestion("a.example.", dns.TypeA), "192.0.2.1")
		result <- e
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("未收到解析请求")
	}
	changed.Store(true)
	g.check(t.Context(), 0)
	close(resume)
	if err := <-result; !errors.Is(err, errPeerChanged) || g.Cache.entries != 0 {
		t.Fatal(err)
	}
	for _, bad := range []string{"https://", "http://user@example.test", "http://example.test/?foo=1", "http://example.test:123456"} {
		cfg := g.Config
		cfg.Backends = []platform.Node{{Name: "one", URL: bad}}
		if _, err := New(cfg); err == nil {
			t.Fatal("接受无效后端地址", bad)
		}
	}
	for _, body := range [][]byte{nil, {0, 1, 0, 1, 0}, {0, 0, 0, 0}, make([]byte, model.ResolveMaxBytes+1)} {
		if _, _, err := model.UnpackResolve(body); err == nil {
			t.Fatal("解析协议未拒绝非法长度")
		}
	}
}

// 相同的合成应答、签名服务器和本地回环链路，仅切换解析正文版本。
// 每个并发查询使用独立域名且 TTL 为零，避免测量到缓存命中或合并等待。
func BenchmarkGatewayResolveProtocol(b *testing.B) {
	snapshot := model.AccessSnapshot{Schema: 1, Default: "allow"}
	version := snapshot.Version()
	receipt := model.AccessReceipt{Version: version, CacheStamp: version, Scope: 2}
	for _, schema := range []int{1, 2} {
		encode := func(wire []byte) (string, []byte, error) {
			if schema == 1 {
				raw, e := json.Marshal(receipt)
				return "application/dns-message; access=" + base64.RawURLEncoding.EncodeToString(raw), wire, e
			}
			meta := model.ResolveMeta{Schema: 2, Backend: "local", Instance: "test-instance", Cluster: "cluster", Version: "1", Published: 1, Receipt: receipt}
			raw, e := meta.Pack(wire)
			return model.ResolveMedia, raw, e
		}
		b.Run("codec-v"+strconv.Itoa(schema), func(b *testing.B) {
			b.ReportAllocs()
			wire, _ := aclAnswer(new(dns.Msg).SetQuestion("bench.example.", dns.TypeA)).Pack()
			for b.Loop() {
				media, data, e := encode(wire)
				if e != nil {
					b.Fatal(e)
				}
				if schema == 2 {
					_, _, e = model.UnpackResolve(data)
				} else {
					_, e = extractPolicy(media, &model.AccessReceipt{})
				}
				if e != nil {
					b.Fatal(e)
				}
			}
		})
		b.Run("loopback-v"+strconv.Itoa(schema), func(b *testing.B) {
			srv := httptest.NewServer(platform.NewAuth(cacheTestSecret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/heartbeat":
					platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": "cluster", "name": "local", "instance_id": "test-instance", "published_revision": 1, "version": "1", "policy_version": version, "query_acl": aclReport(1), "resolve_schema": schema})
				case "/api/policies/snapshot":
					platform.JSON(w, 200, map[string]any{"cluster_id": "cluster", "version": version, "revision": 1, "snapshot": snapshot})
				default:
					raw, e := platform.VerifiedBody(r.Body, 65535)
					q := new(dns.Msg)
					if e != nil || q.Unpack(raw) != nil {
						w.WriteHeader(400)
						return
					}
					answer := aclAnswer(q)
					answer.Answer[0].Header().Ttl = 0
					wire, e := answer.Pack()
					if e != nil {
						w.WriteHeader(500)
						return
					}
					media, data, e := encode(wire)
					if e != nil {
						w.WriteHeader(500)
						return
					}
					w.Header().Set("Content-Type", media)
					if schema == 1 {
						w.Header().Set("X-DNS-Version", "1")
						w.Header().Set("X-DNS-Cluster", "cluster")
					}
					_, _ = w.Write(data)
				}
			}))
			defer srv.Close()
			gw, e := New(Config{Name: "gateway", InternalPassword: cacheTestSecret, Backends: []platform.Node{{Name: "local", URL: srv.URL}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
			if e != nil {
				b.Fatal(e)
			}
			defer gw.Links.CloseIdleConnections()
			gw.check(b.Context(), 0)
			var id atomic.Uint64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					q := new(dns.Msg).SetQuestion(strconv.FormatUint(id.Add(1), 10)+".bench.example.", dns.TypeA)
					m, e := gw.Query(b.Context(), q, "192.0.2.1")
					if e != nil || m == nil || len(m.Answer) != 1 {
						b.Error("回环解析失败", e)
						return
					}
				}
			})
			b.StopTimer()
			if gw.peers[0].success.Load() != uint64(b.N) {
				b.Fatal("回源次数不符")
			}
		})
	}
}

func TestHeartbeatSignedTargetIdentity(t *testing.T) {
	key := cacheTestSecret
	cfg := platform.HTTPConfig{Listen: "127.0.0.1:0"}
	links, e := platform.OpenLinks(&platform.LinkConfig{}, &key, "backend", "peer", "cluster", "instance", &cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer links.CloseIdleConnections()
	node := httptest.NewServer(links.Auth(nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, 200, map[string]any{"healthy": true, "name": "peer", "instance_id": "instance", "cluster_id": "cluster", "version": "1", "query_acl": aclReport(1)})
	}))
	defer node.Close()
	for _, name := range []string{"peer", "other"} {
		config := Config{Name: "gateway", InternalPassword: key, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}, Backends: []platform.Node{{Name: "backend", ExpectedName: name, URL: node.URL}}}
		config.Authentication.RequireV2 = true
		gw, e := New(config)
		if e != nil {
			t.Fatal(e)
		}
		gw.check(t.Context(), 0)
		h := gw.readHealth()[0]
		gw.Links.CloseIdleConnections()
		if (name == "peer") != h.Healthy || (name != "peer") != (h.IdentityError != "") {
			t.Fatal("心跳身份与转发资格不一致", name, h)
		}
	}
}
