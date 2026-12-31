// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestZonePairAPIHistory(t *testing.T) {
	f := newPairFixture(t)
	call := func(n int, path string, q zoneRequest, result any) int {
		t.Helper()
		return f.request(t, n, "/api/zones/"+path, q, result)
	}
	var firstID, deletedID string
	update := func(q zoneRequest, expectedDNS bool) uint64 {
		t.Helper()
		old := f.b[0].Store.State.Load()
		q.Expected = old.Revision
		q.Actor = "owner"
		var p struct {
			Token, Fingerprint string
			Changes            []model.Change
			Impact             zoneLinks
			DNS                bool `json:"dns_changed"`
		}
		if call(0, "preview", q, &p) != 200 || p.Token == "" || len(p.Changes) == 0 || p.DNS != expectedDNS {
			t.Fatalf("%+v", p)
		}
		q.Token = p.Token
		alter := q
		alter.Actor = "other"
		if call(0, "apply", alter, nil) != 409 {
			t.Fatal("接受了其他人的预览")
		}
		var out store.Result
		for range 2 {
			if call(0, "apply", q, &out) != 200 || out.Revision != old.Revision+1 {
				t.Fatal(out)
			}
		}
		eventually(t, 5*time.Second, func() bool { return f.b[1].Store.State.Load().Revision == out.Revision })
		next := f.b[1].Store.State.Load()
		if model.Hash(*next) != model.Hash(*f.b[0].Store.State.Load()) || (next.DNSRevision != old.DNSRevision) != expectedDNS {
			t.Fatal("复制或解析版本异常")
		}
		var check struct{ Committed bool }
		if call(0, "query", zoneRequest{Mode: "result", Actor: q.Actor, ID: q.ID, Fingerprint: p.Fingerprint}, &check) != 200 || !check.Committed {
			t.Fatal(check)
		}
		return out.Revision
	}
	revision := update(zoneRequest{ID: "zone-new", Action: "save", Zones: []model.Zone{{Name: "CORP.example", CreatedBy: "fake"}, {Name: "192.168.10.0/24"}}}, true)
	var data struct {
		Zones   []zoneEntry
		Records []model.Record
		Blocks  []model.Block
	}
	if call(0, "query", zoneRequest{}, &data) != 200 || len(data.Zones) != 2 || data.Zones[0].CreatedBy != "owner" || data.Zones[1].Network != "192.168.10.0/24" || data.Blocks != nil || data.Records != nil {
		t.Fatal(data)
	}
	firstID = data.Zones[0].ID
	var trace struct{ Result string }
	if call(1, "match", zoneRequest{Expected: revision, Name: "a.corp.example", Type: "A"}, &trace) != 200 || !strings.Contains(trace.Result, "NXDOMAIN") {
		t.Fatal(trace)
	}
	remark := "example"
	revision = update(zoneRequest{ID: "zone-meta", Action: "modify", Remark: &remark, IDs: []string{firstID}}, false)
	revision = update(zoneRequest{ID: "zone-off", Action: "disable", IDs: []string{firstID}}, true)
	if call(0, "preview", zoneRequest{ID: "stale", Actor: "owner", Expected: revision - 1, Action: "enable", IDs: []string{firstID}}, nil) != 409 {
		t.Fatal("未拒绝过期变更")
	}
	revision = update(zoneRequest{ID: "zone-on", Action: "enable", IDs: []string{firstID}}, true)
	revision = update(zoneRequest{ID: "zone-drop", Action: "delete", IDs: []string{firstID}}, true)
	if err := f.b[0].Store.Drain(); err != nil {
		t.Fatal(err)
	}
	var deleted struct{ Items []store.ZoneVersion }
	if call(0, "query", zoneRequest{Mode: "history", Expected: revision, Target: "@deleted"}, &deleted) != 200 || len(deleted.Items) != 1 || len(deleted.Items[0].Deleted) != 1 {
		t.Fatal(deleted)
	}
	deletedID = deleted.Items[0].ID
	revision = update(zoneRequest{ID: "zone-restore", Action: "restore", Target: firstID, Event: deletedID, Before: true}, true)
	final := f.b[1].Store.State.Load()
	z, e := zoneByID(final.Zones, firstID)
	if e != nil || z.Remark != remark || z.Disabled {
		t.Fatal(z, e)
	}
	var hist struct{ Items []store.ZoneVersion }
	if call(0, "query", zoneRequest{Mode: "history", Expected: revision, Target: firstID}, &hist) != 200 || len(hist.Items) != 6 {
		t.Fatal(hist)
	}
	b := model.Backup{Format: "hmengine-dns/1", State: *final, SHA256: model.Hash(*final)}
	raw, _ := json.Marshal(b)
	var restored model.Backup
	if json.Unmarshal(raw, &restored) != nil || restored.Validate() != nil || model.Hash(restored.State) != b.SHA256 {
		t.Fatal("区域备份不一致")
	}
	image, e := f.b[0].Store.ExportReplica()
	if e != nil || len(image.Pending) < 6 {
		t.Fatal("快照遗漏历史", e)
	}
}

func TestZoneReverseBoundaries(t *testing.T) {
	for input, want := range map[string]string{"192.168.10.0/24": "10.168.192.in-addr.arpa.", "10.0.0.0/8": "10.in-addr.arpa.", "2001:db8::/32": "8.b.d.0.1.0.0.2.ip6.arpa.", "2001:db8::/64": "0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa."} {
		got, e := model.ReverseZone(input)
		if e != nil || got != want {
			t.Fatal(input, got, e)
		}
		cidr, e := model.ZoneNetwork(got)
		if e != nil || cidr != input {
			t.Fatal(cidr, e)
		}
	}
	for _, bad := range []string{"192.168.0.0/25", "2001:db8::/61", "192.168.0.1/24", "0.0.0.0/0", "::/0"} {
		if _, e := model.ReverseZone(bad); e == nil {
			t.Fatal("误接管", bad)
		}
	}
	for _, bad := range []string{"", "   ", ".", "*.example", "https://dns.example", "999.in-addr.arpa.", "aa.ip6.arpa.", "192.168.0.1"} {
		if _, e := model.ZoneName(bad); e == nil {
			t.Fatal("误接管", bad)
		}
	}
}
func TestZoneChecksAndImport(t *testing.T) {
	s := model.Default()
	s.Zones = []model.Zone{{Name: "example."}}
	s.Forwards = []model.Forward{{Suffix: "dev.example.", Group: "default"}}
	s.Records = []model.Record{{ID: "1", Name: "*.example.", Type: "A", Value: "192.0.2.1"}, {ID: "2", Name: "outside.test.", Type: "CNAME", Value: "git.dev.example."}}
	q := zoneRequest{ID: "add", Actor: "who", Action: "import", Zones: []model.Zone{{Name: "DEV.EXAMPLE"}}}
	after, changes, e := zonePlan(s, q, 1)
	if e != nil || len(changes) != 1 {
		t.Fatal(e, changes)
	}
	impact := zoneImpact(s, after, changes, 1)
	raw, _ := json.Marshal(impact)
	for _, item := range []string{"条件转发", "通配记录", "跨区别名", "未命中去向"} {
		if !strings.Contains(string(raw), item) {
			t.Fatal(item, string(raw))
		}
	}
	q.Zones[0].Owner = "A"
	after2, _, e := zonePlan(after, q, 2)
	if e != nil || len(after2.Zones) != 2 || after2.Zones[1].Owner != "A" || model.DNSHash(after2) != model.DNSHash(after) {
		t.Fatal(after2, e)
	}
	q.Zones = append(q.Zones, model.Zone{Name: "dev.example."})
	if _, _, e = zonePlan(s, q, 2); e == nil {
		t.Fatal("重复")
	}
	conflict := s
	conflict.Records = append(conflict.Records, model.Record{ID: "c", Name: "example.", Type: "CNAME", Value: "host.example."})
	if e = validateZoneDelta(s, conflict, 3); e == nil {
		t.Fatal("顶点冲突")
	}
	if e = validateZoneDelta(conflict, conflict, 3); e != nil {
		t.Fatal("应保留旧冲突", e)
	}
}
func TestZonePTRLifecycle(t *testing.T) {
	s := model.Default()
	source := model.Record{ID: "host", Name: "git.example.", Type: "A", Value: "192.0.2.10", TTL: 120}
	q := recordRequest{ID: "new", Actor: "admin", Action: "create", Record: source, PTRMode: "sync", PTRNetwork: "192.0.2.0/24"}
	next, p, e := recordPlan(s, q, 1)
	if e != nil || len(next.Records) != 2 || p.NewZone == "" || next.Records[1].ReverseOf != source.ID || next.Records[1].Name != "10.2.0.192.in-addr.arpa." {
		t.Fatal(next, p, e)
	}
	q.ID = "edit"
	q.Action = "edit"
	q.PTRNetwork = ""
	q.Record.Value = "192.0.2.11"
	changed, _, e := recordPlan(next, q, 2)
	if e != nil || changed.Records[1].Name != "11.2.0.192.in-addr.arpa." {
		t.Fatal(changed, e)
	}
	q.ID = "other"
	q.Action = "create"
	q.Record.ID = "other"
	q.Record.Name = "alt.example."
	multiple, _, e := recordPlan(changed, q, 3)
	if e != nil || len(multiple.Records) != 4 {
		t.Fatal(e)
	}
	for _, mode := range []string{"", "delete"} {
		d := recordRequest{ID: "d", Actor: "admin", Action: "delete", IDs: []string{source.ID}, PTRMode: mode}
		removed, p, e := recordPlan(multiple, d, 4)
		if e != nil || len(p.Linked) != 1 || len(removed.Records)+len(removed.RecycleBin) != 4 || removed.Records[len(removed.Records)-1].ReverseOf != "other" {
			t.Fatal(removed, p, e)
		}
		if mode == "" && (len(removed.Records) != 3 || removed.Records[0].ReverseOf != "") {
			t.Fatal("应保留 PTR")
		}
		if mode == "delete" && len(removed.Records) != 2 {
			t.Fatal("应删除 PTR")
		}
	}
	source.ID = "dup"
	manual := model.Default()
	manual.Zones = next.Zones
	manual.Records = []model.Record{{ID: "hand", Name: next.Records[1].Name, Type: "PTR", Value: source.Name, TTL: 120}}
	if _, _, e := recordPlan(manual, recordRequest{Action: "create", ID: "x", Record: source, PTRMode: "sync"}, 5); e == nil {
		t.Fatal("不能覆盖手动 PTR")
	}
}

func TestZonesCommonPTRAndViews(t *testing.T) {
	s := commonPlanFixture(t)
	s.Zones = []model.Zone{{Name: "test."}, {Name: "2.0.192.in-addr.arpa.", View: "office"}}
	q := recordRequest{Action: "edit", Record: s.Records[0], Actor: "user", ID: "bind", PTRMode: "sync"}
	src, p, e := recordPlan(s, q, 40)
	if e != nil || p.Changed != 1 {
		t.Fatal(e, p)
	}
	ptr := src.Records[len(src.Records)-1]
	if ptr.ReverseOf != "r1" || ptr.View != "office" || ptr.ExpiresAt != 300 {
		t.Fatal(ptr)
	}
	c := src.CommonRecords[0]
	c.Value = "192.0.2.18"
	for _, mode := range []string{"", "follow"} {
		next, report, err := commonPlan(src, commonRequest{ID: "common", Actor: "admin", Action: "edit", Record: c, PTRMode: mode}, 50)
		if err != nil || report.Follow != 1 {
			t.Fatal(err, report)
		}
		r := next.Records[len(next.Records)-1]
		if mode == "follow" && (r.Name != "18.2.0.192.in-addr.arpa." || r.ReverseOf != "r1") {
			t.Fatal(r)
		}
		if mode == "" && (r.Name != ptr.Name || r.ReverseOf != "") {
			t.Fatal(r)
		}
	}
	if src.Records[len(src.Records)-1] != ptr {
		t.Fatal("污染已提交的 PTR")
	}
}
func TestZoneScopedChangesAndLegacy(t *testing.T) {
	old := model.Default()
	old.Zones = []model.Zone{{Name: "example."}, {Name: "dev.example."}, {Name: "dev.example.", View: "vpn"}}
	old.Views = []model.View{{Name: "vpn", CIDRs: []string{"192.0.2.0/24"}}}
	old.Records = []model.Record{{ID: "r", Type: "A", Value: "192.0.2.10", Name: "host.dev.example."}, {ID: "outside", Type: "A", Name: "otherexample.", Value: "192.0.2.20"}}
	if err := model.Normalize(&old); err != nil {
		t.Fatal(err)
	}
	rows := zoneList(old)
	if rows[0].Children != 2 || rows[1].Direct != 1 {
		t.Fatal(rows)
	}
	if detail := zoneRecords(old, rows[2].Zone, 0); len(detail) != 1 || detail[0].Scope != "继承" {
		t.Fatal(detail)
	}
	if detail := zoneRecords(old, rows[0].Zone, 0); len(detail) != 1 || detail[0].Scope != "子区域" {
		t.Fatal(detail)
	}
	z := rows[0].Zone
	z.Owner = "test"
	next, _, err := zonePlan(old, zoneRequest{Action: "save", Actor: "user", Zones: []model.Zone{z}}, 50)
	if err != nil || model.DNSHash(old) != model.DNSHash(next) {
		t.Fatal(err)
	}
	if err := protectZones(next, old); err == nil {
		t.Fatal("旧客户端清空新字段")
	}
	if _, _, err := zonePlan(old, zoneRequest{Action: "save", Zones: []model.Zone{{Name: "."}}}, 10); err == nil {
		t.Fatal("根域")
	}
	before := old
	before.Zones = []model.Zone{{Name: "."}}
	if err := model.Normalize(&before); err != nil {
		t.Fatal("阻断旧配置", err)
	}
	if warnings := zoneChecks(before, 1, true); len(warnings) == 0 || warnings[0].Level != "high" {
		t.Fatal(warnings)
	}
}
func BenchmarkZoneMatch(b *testing.B) {
	for _, size := range []int{10, 10000} {
		zones := make([]model.Zone, size)
		for i := range zones {
			zones[i] = model.Zone{Name: fmt.Sprintf("z%d.example.", i)}
		}
		idx := model.IndexZones(zones)
		name := "git.dev." + zones[size-1].Name
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if idx.Match(name, "office") == nil {
					b.Fatal("未命中")
				}
			}
		})
	}
}
