// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"encoding/json"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

// 两个回环上游分别响应条件转发和访问策略，验证实际出站选择及响应别名。
func TestPolicyForwardGroupAndAliases(t *testing.T) {
	makeServer := func(count *atomic.Int64) string {
		socket, e := net.ListenPacket("udp4", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		server := &dns.Server{PacketConn: socket, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
			count.Add(1)
			m := new(dns.Msg).SetReply(q)
			name := q.Question[0].Name
			if name == "alias.example." {
				rr, _ := dns.NewRR(name + " 60 IN CNAME denied.example.")
				m.Answer = []dns.RR{rr}
				name = "denied.example."
			}
			rr, _ := dns.NewRR(name + " 60 IN A 192.0.2.17")
			m.Answer = append(m.Answer, rr)
			_ = w.WriteMsg(m)
		})}
		go func() { _ = server.ActivateAndServe() }()
		t.Cleanup(func() { _ = server.Shutdown(); _ = socket.Close() })
		return "udp://" + socket.LocalAddr().String()
	}
	var normal, selected atomic.Int64
	s := model.Default()
	s.Groups = []model.Group{{Name: "default", Servers: []string{makeServer(&normal)}}, {Name: "selected", Servers: []string{makeServer(&selected)}}}
	s.Forwards = []model.Forward{{Suffix: "example.", Group: "default"}}
	s.Policies = []model.Policy{{ID: "selected", Suffix: "example.", Match: "sub", Action: "forward", Value: "selected"}, {ID: "deny", Suffix: "denied.example.", Match: "exact", Action: "refuse"}}
	s.Zones = []model.Zone{{Name: "local.example."}}
	s.Records = []model.Record{{ID: "1", Name: "force.example.", Type: "AAAA", Value: "2001:db8::55", TTL: 60, ForceResolve: true}}
	e := engine(t, s)
	check, err := e.RoutingMatch(s, "alias.example", "A", "127.0.0.1")
	raw, _ := json.Marshal(check)
	if err != nil || !strings.Contains(string(raw), "selected") || normal.Load() != 0 || selected.Load() != 0 {
		t.Fatal(string(raw), err)
	}
	for _, row := range []struct {
		name        string
		code, count int
	}{{"abc.example.", 0, 1}, {"force.example.", 0, 0}, {"missing.local.example.", 3, 0}, {"alias.example.", 5, 0}, {"example.", 0, 1}} {
		m, _, err := e.Resolve(t.Context(), question(row.name, dns.TypeA), netip.MustParseAddr("127.0.0.1"))
		if err != nil || m.Rcode != row.code || len(m.Answer) != row.count {
			t.Fatal(row, err, m)
		}
	}
	if normal.Load() != 1 || selected.Load() != 2 {
		t.Fatal("上游流量分配异常", normal.Load(), selected.Load())
	}
}
