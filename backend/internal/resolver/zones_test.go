// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"net/netip"
	"testing"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

func TestZoneAuthorityResponses(t *testing.T) {
	s := model.Default()
	s.DNSRevision = 52
	s.Zones = []model.Zone{{Name: "example.", NS: []string{"ns.example."}, SOA: &model.ZoneSOA{Server: "dns.example.", Mailbox: "owner.example.", Refresh: 1200, Retry: 240, Expire: 70000, Negative: 85}}}
	s.Records = []model.Record{{ID: "1", Name: "app.example.", Type: "A", Value: "192.0.2.5", TTL: 60}}
	e := engine(t, s)
	query := func(name string, typ uint16) *dns.Msg {
		t.Helper()
		m, _, err := e.Resolve(t.Context(), question(name, typ), netip.MustParseAddr("192.0.2.3"))
		if err != nil || !m.Authoritative {
			t.Fatal(m, err)
		}
		return m
	}
	ns := query("example.", dns.TypeNS)
	if len(ns.Answer) != 1 || ns.Answer[0].(*dns.NS).Ns != "ns.example." {
		t.Fatal(ns)
	}
	pos := query("example.", dns.TypeSOA).Answer[0].(*dns.SOA)
	neg := query("unknown.example.", dns.TypeA)
	empty := query("app.example.", dns.TypeAAAA)
	if neg.Rcode != dns.RcodeNameError || empty.Rcode != dns.RcodeSuccess || len(empty.Answer) != 0 || *neg.Ns[0].(*dns.SOA) != *pos || *empty.Ns[0].(*dns.SOA) != *pos || pos.Serial != 52 || pos.Minttl != 85 {
		t.Fatal(pos, neg, empty)
	}
	s.Zones[0].SOA = nil
	s.Records = append(s.Records, model.Record{ID: "2", Name: "example.", Type: "SOA", Value: "manual.example. admin.example. 987 3600 600 86400 45", TTL: 300})
	e = engine(t, s)
	pos = query("example.", dns.TypeSOA).Answer[0].(*dns.SOA)
	negative := query("notfound.example.", dns.TypeAAAA).Ns[0].(*dns.SOA)
	if pos.Serial != 987 || pos.Ns != negative.Ns || negative.Serial != 987 || pos.Hdr.Ttl != 300 || negative.Hdr.Ttl != 45 {
		t.Fatal(pos, negative)
	}
}
func TestZoneViewAndWildcard(t *testing.T) {
	s := model.Default()
	s.Zones = []model.Zone{{Name: "example."}, {Name: "dev.example.", View: "office"}}
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.Records = []model.Record{{ID: "1", Name: "*.example.", Type: "A", Value: "192.0.2.3", TTL: 90}}
	e := engine(t, s)
	q := func(ip string) *dns.Msg {
		m, _, err := e.Resolve(t.Context(), question("a.dev.example.", dns.TypeA), netip.MustParseAddr(ip))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	a, b := q("192.0.2.1"), q("198.51.100.3")
	if a.Rcode != dns.RcodeNameError || a.Ns[0].Header().Name != "dev.example." || len(b.Answer) != 1 {
		t.Fatal(a, b)
	}
	s.Zones[1].Disabled = true
	e = engine(t, s)
	if len(q("192.0.2.1").Answer) != 1 {
		t.Fatal("停用的区域仍拦截通配记录")
	}
}
