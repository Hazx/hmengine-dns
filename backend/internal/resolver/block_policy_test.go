// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

func TestBlockPolicyPrecedenceAndExpiry(t *testing.T) {
	p := model.BlockPolicy{Rules: []model.BlockRule{
		{ID: "all", Name: "**.example."},
		{ID: "office", Name: "**.example.", View: "office"},
		{ID: "descendants", Name: "*.example."},
		{ID: "allow", Name: "portal.example.", Action: "allow", ExpiresAt: 200},
		{ID: "office-exact", Name: "portal.example.", View: "office", ExpiresAt: 100},
		{ID: "nested", Name: "**.sub.example."},
	}}
	idx, err := p.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		now  int64
		want string
	}{
		{"PoRTAL.Example", 99, "office-exact"},
		{"portal.example.", 100, "allow"},
		{"portal.example.", 200, "descendants"},
		{"a.sub.example.", 100, "nested"},
		{"a.portal.example.", 100, "descendants"},
		{"example.", 100, "office"},
	} {
		if got := idx.Decide(tc.name, "office", tc.now); got == nil || got.ID != tc.want {
			t.Fatalf("%+v: %#v", tc, got)
		}
	}
	choices := idx.Candidates("portal.example", "office")
	if len(choices) != 5 || choices[0].ID != "office-exact" || choices[1].ID != "allow" || choices[4].ID != "all" {
		t.Fatalf("候选顺序 %#v", choices)
	}
	if _, err := (model.BlockPolicy{Rules: []model.BlockRule{{Name: "*.example.", Action: "allow"}}}).Compile(); err == nil {
		t.Fatal("接受了通配放行")
	}
}

func TestBlockExceptionsArePerHopAndDoNotOverridePolicies(t *testing.T) {
	s := model.Default()
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.Blocks = []model.Block{
		{ID: "deny", Name: "**.example."},
		{ID: "allow", Name: "alias.example.", Action: "allow", View: "office"},
		{ID: "next", Name: "hop.example.", Action: "allow", View: "office"},
		{ID: "expired", Name: "final.example.", Action: "allow", ExpiresAt: 1},
		{ID: "disabled", Name: "final.example.", Action: "allow", Disabled: true, View: "office"},
		{ID: "permit", Name: "policy.example.", Action: "allow"},
	}
	s.Policies = []model.Policy{{Suffix: "policy.example.", Action: "refuse"}}
	s.Records = []model.Record{
		{ID: "a", Name: "alias.example.", Type: "CNAME", Value: "hop.example.", TTL: 300},
		{ID: "b", Name: "hop.example.", Type: "CNAME", Value: "final.example.", TTL: 300},
		{ID: "c", Name: "final.example.", Type: "A", Value: "192.0.2.2", TTL: 300, ForceResolve: true},
	}
	e := engine(t, s)
	check := func(ip, name string, rcode int, rule, alias string) {
		t.Helper()
		m, _, _, hit, err := e.ResolveDetailed(context.Background(), question(name, dns.TypeA), netip.MustParseAddr(ip))
		if err != nil || m.Rcode != rcode || rule == "" && hit != nil || rule != "" && (hit == nil || hit.ID != rule || hit.Matched != alias) {
			t.Errorf("%s %s: %+v %v %v", ip, name, hit, m, err)
		}
	}
	check("192.0.2.4", "alias.example.", dns.RcodeNameError, "deny", "final.example.")
	check("198.51.100.4", "alias.example.", dns.RcodeNameError, "deny", "")
	check("192.0.2.4", "policy.example.", dns.RcodeRefused, "", "")
	s.Blocks[4].Disabled = false
	s.Blocks[4].ExpiresAt = time.Now().Add(time.Hour).Unix()
	e.Set(s)
	check("192.0.2.4", "alias.example.", dns.RcodeSuccess, "", "")
	s.AllowedCIDRs = []string{"198.51.100.0/24"}
	e.Set(s)
	check("192.0.2.4", "alias.example.", dns.RcodeRefused, "", "")
}

func TestBlockPolicyIsSeparateFromAnswerGeneration(t *testing.T) {
	s := model.Default()
	s.Records = []model.Record{{ID: "a", Name: "internal.example.", Type: "A", Value: "192.0.2.4", TTL: 300}}
	e := engine(t, s)
	_, v1, p1, c1 := e.HeartbeatSnapshot(true)
	s.DNSRevision++
	s.Blocks = []model.Block{{ID: "one", Name: "**.deny.example."}}
	e.Set(s)
	_, v2, p2, c2 := e.HeartbeatSnapshot(true)
	if p1 == p2 || v1 == v2 || c1 != c2 {
		t.Fatal("屏蔽变更影响了无关缓存")
	}
	s.Blocks[0].Owner = "Alex"
	s.Blocks[0].Remark = "备注"
	e.Set(s)
	_, _, p3, c3 := e.HeartbeatSnapshot(true)
	if p2 != p3 || c2 != c3 {
		t.Fatal("管理字段影响解析快照")
	}
	s.Records[0].Value = "192.0.2.5"
	s.DNSRevision++
	e.Set(s)
	_, _, p4, c4 := e.HeartbeatSnapshot(true)
	if p3 != p4 || c3 == c4 {
		t.Fatal("记录变化未重置答案缓存")
	}
}

func TestBlockExceptionCannotBeDowngraded(t *testing.T) {
	for _, b := range []model.Block{{ID: "x", Name: "a.example.", Action: "allow"}, {ID: "x", Name: "a.example.", ExpiresAt: 10}} {
		s := model.Default()
		s.Blocks = []model.Block{b}
		e := engine(t, s)
		_, _, legacy, _ := e.HeartbeatSnapshot(false)
		_, _, version, _ := e.HeartbeatSnapshot(true)
		old := model.BlockPolicy{Rules: []model.BlockRule{{Name: b.Name}}}
		if legacy != version || legacy == old.Version() {
			t.Fatal("旧格式无法可靠表示的规则不应降级")
		}
	}
}
