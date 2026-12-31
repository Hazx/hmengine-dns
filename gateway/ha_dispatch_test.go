// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/platform"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestOnlyReadyPeersConsumeAttempts(t *testing.T) {
	var nodes []platform.Node
	var hits [3]atomic.Int32
	for n, name := range []string{"one", "two", "three"} {
		srv := httptest.NewServer(platform.NewAuth(cacheTestSecret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/heartbeat" {
				rev := uint64(4)
				if n == 2 {
					rev++
				}
				platform.JSON(w, 200, map[string]any{"name": name, "instance_id": name, "cluster_id": "r", "ha_schema": 2, "dns_ready": true, "healthy": true, "version": name, "cache_version": name, "query_acl": aclReport(rev)})
				return
			}
			hits[n].Add(1)
			q := new(dns.Msg)
			raw, _ := io.ReadAll(r.Body)
			if err := q.Unpack(raw); err != nil {
				t.Error(err)
				return
			}
			a := new(dns.Msg).SetReply(q)
			rr, _ := dns.NewRR("local.test. 60 IN A 192.0.2.22")
			a.Answer = []dns.RR{rr}
			body, _ := a.Pack()
			w.Header().Set("Content-Type", "application/dns-message")
			w.Header().Set("X-DNS-Cluster", "r")
			w.Header().Set("X-DNS-Version", name)
			w.Write(body)
		}))
		t.Cleanup(srv.Close)
		nodes = append(nodes, platform.Node{Name: name, URL: srv.URL})
	}
	g, e := New(Config{Name: "gw", InternalPassword: cacheTestSecret, Backends: nodes, Attempts: 1, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if e != nil {
		t.Fatal(e)
	}
	for n := range nodes {
		g.check(t.Context(), n)
	}
	q := new(dns.Msg).SetQuestion("local.test.", dns.TypeA)
	d := g.inspect(t.Context(), q, cachePeer)
	if d.Gateway.(*gatewayTrace).Backend != "three" {
		t.Fatal(d)
	}
	r, e := g.Query(t.Context(), q, cachePeer.String())
	if e != nil || r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 || hits[0].Load()+hits[1].Load() != 0 || hits[2].Load() != 1 || g.engine.attempts.Load() != 1 {
		t.Fatal(e, r)
	}
	for _, h := range g.statuses() {
		if !h.Healthy || h.canForward() != (h.Name == "three") {
			t.Fatal(h)
		}
	}
}
func TestVerifiedHeartbeatIdentityAndAliases(t *testing.T) {
	s := httptest.NewServer(platform.NewAuth(cacheTestSecret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, 200, map[string]any{"healthy": true, "name": "actual", "instance_id": "instance", "ha_schema": 2, "version": "1", "cluster_id": "group", "query_acl": aclReport(1)})
	}))
	defer s.Close()
	alias := httptest.NewServer(s.Config.Handler)
	defer alias.Close()
	actual := httptest.NewServer(s.Config.Handler)
	defer actual.Close()
	g, e := New(Config{InternalPassword: cacheTestSecret, Name: "gw", Backends: []platform.Node{{Name: "wrong", URL: s.URL}, {Name: "alias", ExpectedName: "actual", URL: alias.URL}, {Name: "actual", URL: actual.URL}}, HeartbeatTimeout: 2 * time.Second, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if e != nil {
		t.Fatal(e)
	}
	for i := range g.health {
		g.check(t.Context(), i)
	}
	for i, h := range g.statuses() {
		if h.Healthy != (i == 1) || h.ReportedName != "actual" || (i != 1 && h.IdentityError == "") {
			t.Fatalf("identity %d %+v", i, h)
		}
	}
}
