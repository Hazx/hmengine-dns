// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

func aclReport(revision uint64, cidrs ...string) heartbeatACL {
	return heartbeatACL{Revision: &revision, CIDRs: append([]string{}, cidrs...)}
}

func TestGatewayAppliesLatestClusterACLBeforeCacheAndForward(t *testing.T) {
	const password = "123456789012345678901234"
	type response struct {
		cluster string
		acl     heartbeatACL
	}
	var states [3]atomic.Pointer[response]
	states[0].Store(&response{"cluster", aclReport(0)})
	states[1].Store(&response{"cluster", aclReport(0)})
	var forwarded atomic.Int32
	var nodes []platform.Node
	for i, name := range []string{"a", "b", "independent"} {
		server := httptest.NewServer(platform.NewAuth(password, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			st := states[i].Load()
			if st == nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if r.URL.Path == "/heartbeat" {
				platform.JSON(w, 200, map[string]any{"healthy": true, "cluster_id": st.cluster, "version": "1", "query_acl": st.acl})
				return
			}
			forwarded.Add(1)
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			q := new(dns.Msg)
			if err := q.Unpack(raw); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			w.Header().Set("X-DNS-Version", "1")
			w.Header().Set("X-DNS-Cluster", st.cluster)
			m := aclAnswer(q)
			wire, _ := m.Pack()
			_, _ = w.Write(wire)
		}))
		t.Cleanup(server.Close)
		nodes = append(nodes, platform.Node{Name: name, URL: server.URL})
	}
	g, err := New(Config{Name: "gateway", InternalPassword: password, Backends: nodes, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q := new(dns.Msg).SetQuestion("acl.example.", dns.TypeA)
	different := new(dns.Msg).SetQuestion("miss.example.", dns.TypeA)
	const denied = "198.51.100.25"
	const allowed = "192.0.2.42"
	query := func(question *dns.Msg, ip string, code int) {
		t.Helper()
		reply, err := g.Query(ctx, question, ip)
		if err != nil || reply.Rcode != code {
			t.Fatalf("%s: got %s, err %v", ip, reply, err)
		}
	}

	g.check(ctx, 0)
	g.check(ctx, 1)
	query(q, denied, dns.RcodeSuccess)
	query(q, denied, dns.RcodeSuccess)
	query(q, allowed, dns.RcodeSuccess)
	states[0].Store(&response{"cluster", aclReport(1, "192.0.2.0/24")})
	g.check(ctx, 0)
	g.check(ctx, 1) // 同集群落后副本仍上报允许所有来源。
	before := forwarded.Load()
	query(q, denied, dns.RcodeRefused)
	query(different, denied, dns.RcodeRefused)
	if forwarded.Load() != before {
		t.Fatal("被拒绝的查询仍发送给后端")
	}

	states[0].Store(nil)
	states[1].Store(nil)
	g.check(ctx, 0)
	g.check(ctx, 1)
	query(q, denied, dns.RcodeRefused)
	query(q, allowed, dns.RcodeSuccess)

	states[1].Store(&response{"cluster", aclReport(0)})
	g.check(ctx, 1)
	query(q, denied, dns.RcodeRefused)
	states[2].Store(&response{"independent", aclReport(0)})
	g.check(ctx, 2)
	query(different, denied, dns.RcodeSuccess)

	states[2].Store(&response{"independent", aclReport(1, "not-a-cidr")})
	g.check(ctx, 2)
	query(different, denied, dns.RcodeRefused) // 无效心跳不恢复为放行。
	states[1].Store(&response{"cluster", aclReport(2)})
	g.check(ctx, 1)
	query(different, denied, dns.RcodeSuccess)
}

func aclAnswer(q *dns.Msg) *dns.Msg {
	m := resolver.Failure(q, dns.RcodeSuccess)
	m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: uint32(time.Minute / time.Second)}, A: []byte{192, 0, 2, 1}}}
	return m
}
