// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
	"hmengine-dns/backend/internal/store"
)

func viewFixture() model.State {
	s := model.Default()
	s.Views = []model.View{
		{Name: "corp", CIDRs: []string{"10.0.0.0/8", "2001:db8::/32"}},
		{Name: "dev", CIDRs: []string{"10.42.0.0/16", "2001:db8:2::/48"}},
	}
	return s
}
func TestViewNetCoverageAndSuggestion(t *testing.T) {
	s := viewFixture()
	s.Views = append([]model.View{{Name: "a", CIDRs: []string{"10.42.0.0/17"}}, {Name: "b", CIDRs: []string{"10.42.128.0/17"}}}, s.Views...)
	s.AllowedCIDRs = []string{"10.42.0.0/16", "10.90.0.0/16"}
	ns, issues := viewNetworks(s, viewSegments(s, s), "dev")
	if ns["dev"][0].Status != "完全遮挡" || len(ns["dev"][0].Ranges) != 2 || ns["dev"][0].Count != 65536 || ns["dev"][1].Status != "来源受限" {
		t.Fatal(ns)
	}
	if !slices.ContainsFunc(issues, func(v viewIssue) bool { return v.View == "dev" && v.Level == "high" && v.Kind == "视图不可达" }) {
		t.Fatal(issues)
	}
	order, e := suggestedViews(s.Views)
	if e != nil || order[2] != s.ViewID("dev") || order[3] != s.ViewID("corp") {
		t.Fatal(order, e)
	}
	cross := []model.View{{Name: "left", CIDRs: []string{"10.0.0.0/8", "192.168.1.0/24"}}, {Name: "right", CIDRs: []string{"10.42.0.0/16", "192.168.0.0/16"}}}
	if _, e := suggestedViews(cross); e == nil {
		t.Fatal("相互包含时不应自动排序")
	}
	s.Views = []model.View{{Name: "all", CIDRs: []string{"0.0.0.0/0", "::/0"}}}
	s.AllowedCIDRs = nil
	ns, _ = viewNetworks(s, viewSegments(s, s), "all")
	if ns["all"][0].Count != 4294967296 || ns["all"][1].End != "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff" {
		t.Fatal(ns)
	}
}
func TestViewInputsAndImportOrder(t *testing.T) {
	s := viewFixture()
	cmd := viewRequest{ID: "i", Actor: "admin", Action: "import", Views: []model.ViewSnapshot{{View: model.View{Name: "team", CIDRs: []string{"192.0.2.3/24", "2001:db8:4::a"}}}, {View: s.Views[1]}}}
	next, p, e := viewPlan(s, cmd, 100)
	if e != nil || !p.HighRisk || next.Views[2].Name != "team" || !slices.Equal(next.Views[2].CIDRs, []string{"192.0.2.0/24", "2001:db8:4::a/128"}) {
		t.Fatal(e, next, p)
	}
	cmd.ReplaceOrder = true
	next, _, e = viewPlan(s, cmd, 110)
	if e != nil || next.Views[0].Name != "team" || next.Views[1].Name != "dev" {
		t.Fatal(e, next.Views)
	}
	for _, v := range []model.View{
		{Name: "   ", CIDRs: []string{"192.0.2.1"}},
		{Name: "默认视图", CIDRs: []string{"192.0.2.1"}},
		{Name: "group/x", CIDRs: []string{"192.0.2.1"}},
		{Name: "bad", CIDRs: []string{"::/129"}},
		{Name: "DEV", CIDRs: []string{"192.0.2.1"}},
		{Name: "bad", CIDRs: []string{"10.255.0.1/8"}},
		{Name: "dup", CIDRs: []string{"192.0.2.1/32", "192.0.2.1"}},
		{Name: "empty"},
	} {
		cmd.Views = []model.ViewSnapshot{{View: v}}
		if _, _, e := viewPlan(s, cmd, 1); e == nil {
			t.Fatal(v)
		}
	}
}
func TestViewReferenceLifecycle(t *testing.T) {
	s := viewFixture()
	s.Zones = []model.Zone{{Name: "corp.example.", View: "corp"}}
	s.Forwards = []model.Forward{{Suffix: "external.example.", Group: "default", View: "corp"}}
	s.Blocks = []model.Block{{ID: "bad", Name: "bad.example.", View: "corp"}}
	s.Policies = []model.Policy{{Suffix: "policy.example.", View: "corp", Action: "allow"}}
	s.Records = []model.Record{{ID: "a", Name: "host.corp.example.", View: "corp", Type: "A", Value: "192.0.2.2", TTL: 60}, {ID: "b", Name: "2.2.0.192.in-addr.arpa.", Type: "PTR", Value: "host.corp.example.", View: "corp", ReverseOf: "a", TTL: 60}}
	s.RecycleBin = []model.DeletedRecord{{Record: model.Record{ID: "r", Name: "old.example.", View: "corp", Type: "A", Value: "192.0.2.6"}, DeletedBy: "user", DeletedAt: 1}}
	s.BlockRecycleBin = []model.DeletedBlock{{Rule: model.Block{ID: "d", Name: "old.example.", View: "corp"}, DeletedBy: "user", DeletedAt: 1}}
	if e := model.Normalize(&s); e != nil {
		t.Fatal(e)
	}
	id := s.ViewID("corp")
	before := model.Hash(s)
	if _, _, err := viewPlan(s, viewRequest{Action: "delete", IDs: []string{id}}, 10); err == nil {
		t.Fatal("允许级联删除")
	}
	x := model.ViewSnapshots(s.Views)[0]
	x.Name = "new"
	renamed, _, e := viewPlan(s, viewRequest{Action: "save", Views: []model.ViewSnapshot{x}}, 10)
	if e != nil || model.Hash(s) != before || renamed.ViewID("new") != id || len(viewReferences(renamed)["new"]) != 6 || renamed.RecycleBin[0].ViewID != id || renamed.BlockRecycleBin[0].Rule.View != "new" {
		t.Fatal(e, renamed)
	}
	cmd := viewRequest{ID: "move", Action: "migrate", Target: id, Destination: s.ViewID("dev"), Remove: true}
	final, p, e := viewPlan(renamed, cmd, 20)
	if e != nil || !p.HighRisk || len(final.Views) != 1 || len(viewReferences(final)["dev"]) != 6 || final.Records[1].ReverseOf != "a" || final.RecycleBin[0].Record.View != "dev" {
		t.Fatal(e, final, p)
	}
	cmd.Destination = "@default"
	global, p, e := viewPlan(s, cmd, 21)
	if e != nil || len(viewReferences(global)[""]) != 6 || !p.HighRisk {
		t.Fatal(e, global)
	}
	s.Records = append(s.Records, model.Record{ID: "dupe", Name: "host.corp.example.", Type: "A", Value: "192.0.2.2", TTL: 60})
	if _, _, e = viewPlan(s, cmd, 30); e == nil {
		t.Fatal("迁入已有地址时应阻止重复")
	}
}
func TestViewReusableNameAndRestore(t *testing.T) {
	s := viewFixture()
	s.RecycleBin = []model.DeletedRecord{{Record: model.Record{ID: "t", Name: "x.test.", View: "corp", Type: "A", Value: "192.0.2.2"}, DeletedAt: 10, DeletedBy: "test"}}
	d, _, e := viewPlan(s, viewRequest{Action: "delete", IDs: []string{s.ViewID("corp")}}, 20)
	if e != nil {
		t.Fatal(e)
	}
	same, _, e := viewPlan(d, viewRequest{ID: "different", Actor: "admin", Action: "save", Views: []model.ViewSnapshot{{View: s.Views[0]}}}, 30)
	if e != nil || same.ViewID("corp") == s.ViewID("corp") {
		t.Fatal(e)
	}
	q := recordRequest{Action: "recover", IDs: []string{"t"}}
	if _, _, err := recordPlan(same, q, 35); err == nil {
		t.Fatal("同名视图不能隐式接管历史记录")
	}
	replacement := "dev"
	q.RestoreView = &replacement
	if r, _, e := recordPlan(same, q, 35); e != nil || r.Records[0].View != "dev" {
		t.Fatal(e, r)
	}
}
func TestViewPreviewAndDNSHash(t *testing.T) {
	s := viewFixture()
	s.Blocks = []model.Block{{Name: "blocked.example.", ID: "b", View: "corp"}}
	s.Records = []model.Record{
		{ID: "base", Name: "test.example.", Type: "AAAA", Value: "2001:db8::10", TTL: 60},
		{ID: "own", Name: "test.example.", Type: "A", View: "dev", Value: "192.0.2.5", ForceResolve: true, TTL: 60},
	}
	s.Zones = []model.Zone{{Name: "example."}}
	if e := model.Normalize(&s); e != nil {
		t.Fatal(e)
	}
	engine := resolver.New()
	engine.Set(s)
	original := model.DNSHash(s)
	block := model.NewBlockPolicy(s).Version()
	remark := "管理信息"
	next, p, e := viewPlan(s, viewRequest{Action: "modify", Remark: &remark, IDs: []string{s.ViewID("corp")}}, 1)
	if e != nil || p.DNS || model.DNSHash(next) != original || model.NewBlockPolicy(next).Version() != block {
		t.Fatal(e, p)
	}
	if _, e := engine.PreviewViews(s, "test.example", "AAAA", []string{"dev", "corp", ""}); e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct{ typ, expect string }{{"A", "192.0.2.5"}, {"AAAA", "NODATA"}, {"AAAA", "继承默认"}} {
		data, e := engine.PreviewViews(s, "test.example", test.typ, []string{"dev", "corp", ""})
		raw, _ := json.Marshal(data)
		if e != nil || !strings.Contains(string(raw), test.expect) {
			t.Fatal(e, string(raw))
		}
	}
	if engine.Metrics.Requests.Load() != 0 {
		t.Fatal("对比计入真实请求")
	}
	after, _, e := viewPlan(next, viewRequest{Action: "disable", IDs: []string{s.ViewID("corp")}}, 3)
	if e != nil {
		t.Fatal(e)
	}
	idx, e := model.NewBlockPolicy(after).Compile()
	if e != nil || idx.View(netip.MustParseAddr("10.42.0.1")) != "dev" || len(model.NewBlockPolicy(after).Views) != 1 {
		t.Fatal(e)
	}
}
func TestViewPairOrderAndRecovery(t *testing.T) {
	f := newPairFixture(t)
	call := func(n int, path string, q viewRequest, out any) int {
		t.Helper()
		return f.request(t, n, "/api/views/"+path, q, out)
	}
	update := func(q viewRequest) uint64 {
		t.Helper()
		q.Actor = "admin"
		q.Expected = f.b[0].Store.State.Load().Revision
		var p viewPreview
		if call(0, "preview", q, &p) != 200 || len(p.Changes) == 0 || p.Token == "" {
			t.Fatal(p)
		}
		q.Token = p.Token
		wrong := q
		wrong.Actor = "other"
		if call(0, "apply", wrong, nil) != 409 {
			t.Fatal("预览未绑定操作员")
		}
		for range 2 {
			var result store.Result
			if call(0, "apply", q, &result) != 200 || result.Revision != q.Expected+1 {
				t.Fatal(result)
			}
		}
		eventually(t, 5*time.Second, func() bool { return f.b[1].Store.State.Load().Revision == q.Expected+1 })
		if model.Hash(*f.b[1].Store.State.Load()) != model.Hash(*f.b[0].Store.State.Load()) {
			t.Fatal("主备不一致")
		}
		return q.Expected + 1
	}
	initial := viewFixture()
	update(viewRequest{Action: "import", ID: "new", Views: model.ViewSnapshots(initial.Views)})
	old := f.b[0].Store.State.Load()
	corp, dev := old.ViewID("corp"), old.ViewID("dev")
	rev := update(viewRequest{Action: "reorder", ID: "move", IDs: []string{dev, corp}})
	cur := f.b[0].Store.State.Load()
	if len(model.Diff(*old, *cur)) != 2 || cur.DNSRevision == old.DNSRevision {
		t.Fatal(cur.Views)
	}
	if call(0, "preview", viewRequest{Expected: old.Revision, Action: "disable", ID: "stale", Actor: "admin", IDs: []string{dev}}, nil) != 409 {
		t.Fatal("未拒绝过期变更")
	}
	var match struct{ Items []ipViewResult }
	if call(1, "match", viewRequest{Expected: rev, IPs: []string{"10.42.1.2", "2001:db8:2::1", "192.0.2.2"}}, &match) != 200 || len(match.Items) != 3 || match.Items[0].View != "dev" || match.Items[1].View != "dev" || match.Items[2].View != "" {
		t.Fatal(match)
	}
	if err := f.b[0].Store.Drain(); err != nil {
		t.Fatal(err)
	}
	var history struct{ Items []store.ViewVersion }
	if call(0, "query", viewRequest{Expected: rev, Mode: "history", Target: dev}, &history) != 200 || len(history.Items) != 2 || history.Items[0].Before.Priority != 2 {
		t.Fatal(history)
	}
	update(viewRequest{ID: "restore", Action: "restore", Event: "move", Target: dev, Before: true})
	if f.b[0].Store.State.Load().Views[0].Name != "corp" {
		t.Fatal("未恢复原顺序")
	}
	rev = update(viewRequest{Action: "delete", ID: "del", IDs: []string{dev}})
	if call(0, "query", viewRequest{Expected: rev, Mode: "history", Target: "@deleted"}, &history) != 200 || len(history.Items) != 1 || history.Items[0].Deleted[0].ID != dev {
		t.Fatal(history)
	}
	update(viewRequest{ID: "back", Action: "restore", Event: "del", Target: dev, Before: true})
	snap, err := f.b[0].Store.ExportReplica()
	if err != nil || len(snap.Pending) < 5 {
		t.Fatal("视图历史未被复制", err)
	}
	raw, _ := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: snap.State, SHA256: model.Hash(snap.State)})
	var restored model.Backup
	if json.Unmarshal(raw, &restored) != nil || restored.Validate() != nil || model.Hash(restored.State) != model.Hash(snap.State) {
		t.Fatal("备份不一致")
	}
}

func TestViewPartialSourceAndDraft(t *testing.T) {
	s := viewFixture()
	s.AllowedCIDRs = []string{"10.42.0.0/17", "192.0.2.0/24"}
	names := sampleSources(viewSegments(s, s))
	if names["corp"] == "" || names["dev"] != "" {
		t.Fatal("不能预填被挡住的 IP", names)
	}
	allowed := netip.MustParseAddr(names["corp"])
	if !model.Allowed(s.AllowedCIDRs, allowed) || model.SelectView(s, allowed) != "corp" {
		t.Fatal(names)
	}
	cmd := viewRequest{ID: "r", Actor: "admin", Action: "reorder", IDs: []string{s.ViewID("dev"), s.ViewID("corp")}}
	next, p, e := viewPlan(s, cmd, 20)
	if e != nil || len(p.Ranges) != 1 || p.Ranges[0].Start != "10.42.0.0" || p.Ranges[0].End != "10.42.127.255" {
		t.Fatal(p, e)
	}
	b := Backend{Engine: resolver.New()}
	b.Engine.Set(s)
	value, e := b.viewMatch(next, viewRequest{IPs: []string{"10.42.192.1"}, Name: "restricted.test.", Type: "A"})
	data, _ := json.Marshal(value)
	if e != nil || !strings.Contains(string(data), "REFUSED") || b.Engine.Metrics.Requests.Load() != 0 {
		t.Fatal(e, string(data))
	}
	if model.SelectView(s, allowed) != "corp" || model.SelectView(next, allowed) != "dev" {
		t.Fatal("未按草稿匹配")
	}
}
func TestViewArchivedBlockConflict(t *testing.T) {
	s := viewFixture()
	s.BlockRecycleBin = []model.DeletedBlock{{Rule: model.Block{ID: "deleted", View: "corp", Name: "gone.test."}, DeletedAt: 1, DeletedBy: "user"}}
	d, _, e := viewPlan(s, viewRequest{Action: "delete", IDs: []string{s.ViewID("corp")}}, 3)
	if e != nil {
		t.Fatal(e)
	}
	next, _, e := viewPlan(d, viewRequest{ID: "new", Actor: "user", Action: "save", Views: []model.ViewSnapshot{{View: s.Views[0]}}}, 5)
	if e != nil {
		t.Fatal(e)
	}
	q := blockCommand{ID: "recover", Actor: "sender", Action: "undelete", IDs: []string{"deleted"}}
	if _, _, e := blockPlan(next, q, 6); e == nil {
		t.Fatal("误用同名视图")
	}
	name := "dev"
	q.RestoreView = &name
	if out, _, e := blockPlan(next, q, 7); e != nil || out.Blocks[0].View != "dev" {
		t.Fatal(out, e)
	}
}
func TestViewMetadataNotInGateway(t *testing.T) {
	s := viewFixture()
	s.Blocks = []model.Block{{ID: "block1", Name: "app.test.", View: "corp"}}
	base := model.NewBlockPolicy(s)
	v := s.Views[0]
	v.CreatedBy, v.Owner, v.Project, v.Remark, v.ID = "user", "owner", "product", "note", "id"
	s.Views[0] = v
	next := model.NewBlockPolicy(s)
	raw, _ := json.Marshal(next)
	if base.Version() != next.Version() || strings.Contains(string(raw), "owner") || strings.Contains(string(raw), "note") {
		t.Fatal(string(raw))
	}
	s.Views[0].Disabled = true
	if after := model.NewBlockPolicy(s); after.Version() == next.Version() || len(after.Views) != 1 || after.Views[0].Name != "dev" {
		t.Fatal(after)
	}
}
