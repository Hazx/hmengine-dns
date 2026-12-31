// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
	"hmengine-dns/backend/internal/store"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestAccessLegacyAndLongestPrefix(t *testing.T) {
	s := viewFixture()
	s.AllowedCIDRs = []string{"192.0.2.0/24", "2001:db8::/32"}
	s.Policies = []model.Policy{{Action: "refuse", Suffix: "example."}, {Action: "allow", Suffix: "example.", View: "corp"}}
	idx, err := s.AccessSnapshot().Compile()
	if err != nil || idx.Domain("www.example.", "corp", 1, 1).Action != "refuse" {
		t.Fatal(err)
	}
	want := func(a *model.AccessIndex, addr string, now int64, result bool) {
		t.Helper()
		if got, _ := a.Source(netip.MustParseAddr(addr), now); got != result {
			t.Fatal(addr, now, got)
		}
	}
	want(idx, "192.0.2.1", 1, true)
	want(idx, "198.51.100.1", 1, false)
	r := "值班"
	note, preview, e := policyPlan(s, policyRequest{Kind: "source", Action: "modify", IDs: []string{s.Sources()[0].ID}, Remark: &r}, 10)
	if e != nil || preview.DNS || s.AccessSnapshot().Version() != note.AccessSnapshot().Version() {
		t.Fatal(e, preview)
	}
	next, p, e := policyPlan(s, policyRequest{Kind: "source", ID: "create", Actor: "admin", Action: "save", Rules: []model.Policy{
		{CIDR: "192.0.2.8/25", Action: "refuse"}, {CIDR: "192.0.2.1", Action: "allow", ExpiresAt: 40}, {CIDR: "2001:db8::1", Action: "refuse"},
	}}, 20)
	if e != nil || len(p.Warnings) == 0 || !p.HighRisk || len(p.Ranges) == 0 || len(next.AllowedCIDRs) != 0 || next.SourceAction() != "refuse" {
		t.Fatal(e, p)
	}
	idx, e = next.AccessSnapshot().Compile()
	if e != nil {
		t.Fatal(e)
	}
	want(idx, "192.0.2.1", 39, true)
	want(idx, "192.0.2.1", 40, false)
	want(idx, "192.0.2.130", 40, true)
	want(idx, "2001:db8::1", 39, false)
	want(idx, "2001:db8::2", 39, true)
	if idx.Epoch(39) == idx.Epoch(40) {
		t.Fatal("到期点未失效")
	}
}
func TestAccessTypedRulesAndDefaults(t *testing.T) {
	s := viewFixture()
	s.Records = []model.Record{{ID: "r", Name: "alias.example.", Type: "CNAME", Value: "target.example.", TTL: 300}, {ID: "ip", Name: "local.example.", Type: "A", TTL: 60, Value: "192.0.2.100"}}
	s.Blocks = []model.Block{{ID: "block", Name: "blocked.example."}}
	rules := []model.Policy{
		{Match: "default", Action: "refuse"}, {Match: "default", View: "corp", Action: "nxdomain"},
		{Match: "sub", Suffix: "example.", Action: "nodata"},
		{Match: "exact", Suffix: "target.example.", Action: "address", Addresses: []string{"192.0.2.5", "2001:db8::5"}},
		{Match: "exact", Suffix: "target.example.", Action: "refuse", Types: []string{"AAAA"}, View: "corp"},
		{Match: "exact", Suffix: "alias.example.", Action: "allow"},
		{Match: "exact", Suffix: "blocked.example.", Action: "allow"},
		{Match: "exact", Suffix: "local.example.", Action: "forward", Value: "default"},
		{Match: "exact", Suffix: "例子.测试", Action: "refuse"},
	}
	next, _, e := policyPlan(s, policyRequest{Kind: "domain", Action: "save", ID: "new", Rules: rules}, 42)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(next.Policies[8].Suffix, "xn--") {
		t.Fatal(next.Policies[8])
	}
	engine := resolver.New()
	engine.Set(next)
	for _, test := range []struct {
		name string
		typ  uint16
		ip   string
		rc   int
		hits int
	}{
		{"example.", 1, "10.1.1.1", 3, 0}, {"example.", 1, "192.0.2.2", 5, 0}, {"a.example.", 1, "10.1.1.1", 0, 0},
		{"target.example.", 28, "10.1.1.1", 5, 0}, {"target.example.", 28, "192.0.2.2", 0, 1}, {"target.example.", 16, "10.1.1.1", 0, 0},
		{"blocked.example.", 1, "10.1.1.1", 3, 0}, {"alias.example.", 1, "10.1.1.1", 0, 1}, {"local.example.", 1, "10.1.1.1", 0, 1}} {
		var receipt model.AccessReceipt
		q := new(dns.Msg).SetQuestion(test.name, test.typ)
		resp, _, _, _, err := engine.ResolveAccess(t.Context(), q, netip.MustParseAddr(test.ip), &receipt)
		if err != nil || resp.Rcode != test.rc || len(resp.Answer) != test.hits || receipt.Hit.Action == "forward" {
			t.Fatalf("%+v %s %v", test, resp, err)
		}
	}
}
func TestPolicyValidationAndImport(t *testing.T) {
	s := model.Default()
	prepare := func(base model.State, action string, rules ...model.Policy) (model.State, policyPreview, error) {
		return policyPlan(base, policyRequest{Kind: "domain", Actor: "operator", Action: action, ID: action, Rules: rules}, 100)
	}
	for _, p := range []model.Policy{{Suffix: " ", Action: "refuse"}, {Suffix: ".", Action: "allow"}, {Suffix: "a", Action: "forward", Value: "gone"}, {Suffix: "a", Types: []string{"A"}, Action: "nxdomain"}, {Suffix: "a", Types: []string{"AAAA"}, Action: "address", Addresses: []string{"192.0.2.1"}}} {
		if _, _, e := prepare(s, "save", p); e == nil {
			t.Fatal(p)
		}
	}
	p := model.Policy{Suffix: "EXAMPLE.COM", Match: "exact", Action: "allow", Types: []string{"A", "TXT"}}
	one, _, e := prepare(s, "save", p)
	if e != nil {
		t.Fatal(e)
	}
	p.Suffix = "example.com."
	p.Action = "refuse"
	p.CreatedBy = "other"
	two, _, e := prepare(one, "import", p)
	if e != nil || len(two.Policies) != 1 || two.Policies[0].ID != one.Policies[0].ID || two.Policies[0].CreatedBy != "operator" {
		t.Fatal(e, two.Policies)
	}
	p.Types = []string{"A"}
	if _, _, e = prepare(one, "save", p); e == nil {
		t.Fatal("重复类型范围")
	}
	if protectPolicies(two, s) == nil {
		t.Fatal("旧表单覆盖")
	}
}
func TestPolicyPairHistory(t *testing.T) {
	f := newPairFixture(t)
	call := func(op string, q policyRequest, out any) int { return f.request(t, 0, "/api/policies/"+op, q, out) }
	update := func(q policyRequest) {
		t.Helper()
		q.Expected = f.b[0].Store.State.Load().Revision
		q.Actor = "admin"
		var p policyPreview
		if call("preview", q, &p) != 200 || p.Token == "" {
			t.Fatal("预览失败", q)
		}
		q.Token = p.Token
		wrong := q
		wrong.Actor = "other"
		if call("apply", wrong, nil) != 409 {
			t.Fatal("未绑定预览")
		}
		for range 2 {
			var result store.Result
			if call("apply", q, &result) != 200 || result.Revision != q.Expected+1 {
				t.Fatal(result)
			}
		}
		eventually(t, 5*time.Second, func() bool { return f.b[1].Store.State.Load().Revision == q.Expected+1 })
		if model.Hash(*f.b[0].Store.State.Load()) != model.Hash(*f.b[1].Store.State.Load()) {
			t.Fatal("主备策略差异")
		}
	}
	update(policyRequest{ID: "rule", Kind: "source", Action: "save", Rules: []model.Policy{{CIDR: "192.0.2.2", Action: "allow"}}})
	update(policyRequest{ID: "default", Kind: "source", Action: "source_default", Default: "refuse"})
	update(policyRequest{ID: "domain", Kind: "domain", Action: "save", Rules: []model.Policy{{Suffix: "test.example", Match: "exact", Action: "nodata"}}})
	id := f.b[0].Store.State.Load().Policies[0].ID
	update(policyRequest{ID: "remove", Kind: "domain", Action: "delete", IDs: []string{id}})
	if err := f.b[0].Store.Drain(); err != nil {
		t.Fatal(err)
	}
	var history struct{ Items []store.PolicyVersion }
	if call("query", policyRequest{Expected: f.b[0].Store.State.Load().Revision, Mode: "history", Target: "@deleted"}, &history) != 200 || len(history.Items) != 1 || history.Items[0].Deleted[0].ID != id {
		t.Fatal(history)
	}
	update(policyRequest{ID: "restore", Kind: "domain", Action: "restore", Event: "remove", Target: id, Before: true})
	snap, err := f.b[0].Store.ExportReplica()
	if err != nil || len(snap.Pending) < 5 || snap.State.Policies[0].ID != id {
		t.Fatal("策略历史未复制", err)
	}
	raw, _ := json.Marshal(model.Backup{Format: "hmengine-dns/1", SHA256: model.Hash(snap.State), State: snap.State})
	var saved model.Backup
	if json.Unmarshal(raw, &saved) != nil || saved.Validate() != nil || model.Hash(saved.State) != model.Hash(snap.State) {
		t.Fatal("备份未保留策略")
	}
}

func TestPolicySourceCoverageAndLegacyEdit(t *testing.T) {
	old := model.Default()
	old.Policies = []model.Policy{{Suffix: "example.", Action: "refuse"}}
	r := model.AccessIDs(old.Policies)[0]
	r.Remark = "管理信息"
	r.Match = "suffix"
	next, p, e := policyPlan(old, policyRequest{Kind: "domain", Action: "save", Rules: []model.Policy{r}}, 12)
	if e != nil || p.DNS || !next.Policies[0].Legacy {
		t.Fatal(e, p)
	}
	next, p, e = policyPlan(next, policyRequest{Kind: "source", Action: "save", ID: "src", Rules: []model.Policy{
		{CIDR: "192.0.2.0/24", Action: "allow"}, {CIDR: "192.0.2.0/25", Action: "refuse"}, {CIDR: "192.0.2.128/25", Action: "refuse", ExpiresAt: 30},
	}}, 20)
	if e != nil || len(p.Warnings) == 0 {
		t.Fatal(e, p)
	}
	covered := func(now int64) bool {
		for _, v := range checkPolicies(next, now) {
			if v.Kind == "完全遮挡" {
				return true
			}
		}
		return false
	}
	if !covered(20) || covered(30) {
		t.Fatal("组合网段覆盖与到期判断错误")
	}
}

func TestPolicyCandidateIndex(t *testing.T) {
	s := viewFixture()
	for i := 0; i < 135; i++ {
		s.Records = append(s.Records, model.Record{ID: fmt.Sprint(i), Type: "A", Name: fmt.Sprintf("x%d.example.", i), Value: "192.0.2.1"})
	}
	s.Records = append(s.Records, model.Record{ID: "alias", Type: "CNAME", Name: "alias.test.", Value: "x0.example."})
	s.Blocks = []model.Block{{ID: "any", Name: "*.example."}, {ID: "exact", Name: "x2.example."}}
	var rows []model.Policy
	for i := 0; i < 10; i++ {
		rows = append(rows, model.Policy{Suffix: s.Records[i].Name, Match: "exact"})
	}
	rows = append(rows, model.Policy{Suffix: "example.", Match: "sub"})
	selectRefs := policyCandidates(s, rows)
	for _, r := range rows {
		have := policyLinks(selectRefs(r), r, 200)
		want := policyLinks(s, r, 200)
		if model.Hash(have) != model.Hash(want) {
			t.Fatal(r, have, want)
		}
	}
}
