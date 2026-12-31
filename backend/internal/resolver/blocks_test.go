// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
)

func TestBlockNamesAndViews(t *testing.T) {
	s := model.Default()
	s.Views = []model.View{{Name: "office", CIDRs: []string{"10.0.0.0/8"}}}
	s.Blocks = []model.Block{{ID: "a", Name: "Test.Example"}, {ID: "b", Name: "*.sub.example.", View: "office"}, {ID: "c", Name: "**.中文.example"}, {ID: "d", Name: "**.off.example", Disabled: true}}
	e := engine(t, s)
	_, _, _, policy := e.BlockSnapshot()
	index, err := policy.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, view string
		want       bool
	}{
		{"TEST.EXAMPLE.", "office", true}, {"a.test.example", "", false}, {"sub.example.", "office", false}, {"a.b.sub.example.", "office", true}, {"a.sub.example.", "", false}, {"notsub.example.", "office", false}, {"xn--fiq228c.example.", "", true}, {"a.xn--fiq228c.example.", "office", true}, {"off.example.", "", false},
	} {
		if got := index.Match(tc.name, tc.view) != nil; got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
	for _, bad := range []string{"", "*", "**", ".", "*.", "**.", "***.test", "evil.*.test", "x..test", "x/abc", "*.例 子.test"} {
		if _, err := model.BlockName(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	s.Blocks = append(s.Blocks, model.Block{ID: "duplicate", Name: "test.example."})
	if err := model.Normalize(&s); err == nil {
		t.Fatal("accepted duplicate")
	}
}

func TestBlocksBeforeResolutionAndAfterAliases(t *testing.T) {
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := &dns.Server{PacketConn: packet, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		calls.Add(1)
		a := new(dns.Msg).SetReply(q)
		for _, line := range []string{"remote.example. 300 IN CNAME hop.example.", "hop.example. 300 IN CNAME denied.example.", "denied.example. 300 IN A 192.0.2.3"} {
			rr, _ := dns.NewRR(line)
			a.Answer = append(a.Answer, rr)
		}
		_ = w.WriteMsg(a)
	})}
	go server.ActivateAndServe()
	defer server.Shutdown()
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://" + packet.LocalAddr().String()}
	s.AllowedCIDRs = []string{"10.0.0.0/8"}
	s.Records = []model.Record{{ID: "a", Name: "denied.example", Type: "A", Value: "192.0.2.2", TTL: 300, ForceResolve: true}, {ID: "b", Name: "alias.example", Type: "CNAME", Value: "denied.example.", TTL: 300}}
	s.Policies = []model.Policy{{Suffix: "denied.example", Action: "allow"}}
	s.Blocks = []model.Block{{ID: "a", Name: "denied.example"}}
	e := engine(t, s)
	ip := netip.MustParseAddr("10.1.2.3")
	for _, name := range []string{"denied.example.", "alias.example.", "remote.example."} {
		for _, typ := range []uint16{dns.TypeA, dns.TypeAAAA, dns.TypeTXT, dns.TypeCNAME, dns.TypeHTTPS, dns.TypeANY} {
			m, _, _, hit, err := e.ResolveDetailed(context.Background(), question(name, typ), ip)
			if err != nil || hit == nil || hit.Name != "denied.example." || m.Rcode != dns.RcodeNameError || len(m.Answer) != 0 || len(m.Ns) != 1 || TTL(m) != 30 || m.Ns[0].(*dns.SOA).Minttl != 30 {
				t.Fatalf("%s %d %v %v", name, typ, err, m)
			}
		}
	}
	if calls.Load() != 6 {
		t.Fatalf("upstream calls %d", calls.Load())
	}
	m, _, _, hit, _ := e.ResolveDetailed(context.Background(), question("denied.example.", dns.TypeA), netip.MustParseAddr("192.0.2.1"))
	if hit != nil || m.Rcode != dns.RcodeRefused {
		t.Fatal(m)
	}
}
