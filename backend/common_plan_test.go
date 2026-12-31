// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func commonPlanFixture(t *testing.T) model.State {
	t.Helper()
	s := model.Default()
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.CommonRecords = []model.CommonRecord{
		{ID: "a", Name: "入口", Type: "A", Value: "192.0.2.1", CreatedBy: "alice", CreatedAt: 7, UpdatedAt: 9},
		{ID: "b", Name: "入口", Type: "A", Value: "192.0.2.2", Project: "另一个项目"},
		{ID: "unused", Type: "A", Value: "192.0.2.3"},
		{ID: "v6", Type: "AAAA", Value: "2001:db8::1", Name: "保留项", Owner: "bob"},
		{ID: "other", Type: "AAAA", Value: "2001:0db8:0:0:0:0:0:1", Name: "同值", Disabled: true},
	}
	s.Records = []model.Record{
		{ID: "r1", Name: "one.test.", Type: "A", TTL: 60, CommonRecordID: "a", ExpiresAt: 300, View: "office", ForceResolve: true, Owner: "张三", Project: "项目A", Remark: "测试", CreatedBy: "alice", CreatedAt: 10, UpdatedAt: 12},
		{ID: "r2", Name: "two.test.", Type: "A", TTL: 300, CommonRecordID: "a", Disabled: true, Project: "项目A"},
		{ID: "r3", Name: "three.test.", Type: "A", TTL: 450, CommonRecordID: "a", ExpiresAt: 30, Project: "项目B"},
		{ID: "r4", Name: "four.test.", Type: "A", TTL: 120, CommonRecordID: "b"},
		{ID: "r5", Name: "five.test.", Type: "AAAA", TTL: 120, CommonRecordID: "v6"},
		{ID: "r6", Name: "six.test.", Type: "AAAA", TTL: 120, CommonRecordID: "other"},
	}
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// 检查预览、提交重算及错误路径都不污染已发布的只读快照。
func previewCommon(t *testing.T, s model.State, q commonRequest) (model.State, commonPreview) {
	t.Helper()
	if q.Actor == "" {
		q.Actor = "admin"
	}
	before := model.Hash(s)
	next, p, err := commonPlan(s, q, 100)
	if err != nil || p.Blocked || p.Changed <= 0 || p.Token == "" {
		t.Fatalf("%s: %+v, %v", q.Action, p, err)
	}
	q.Token = p.Token
	repeated, p2, err := commonPlan(s, q, 101)
	if err != nil || p.Token != p2.Token || commonTokenState(s, next, q.Action) != commonTokenState(s, repeated, q.Action) || before != model.Hash(s) {
		t.Fatal("预览和提交不一致", err, p, p2)
	}
	return next, p
}

func TestCommonPlanCreateAndMetadata(t *testing.T) {
	s := commonPlanFixture(t)
	copy := s.CommonRecords[0]
	copy.ID = "copy"
	next, p := previewCommon(t, s, commonRequest{Action: "create", Record: copy})
	created := next.CommonRecords[len(next.CommonRecords)-1]
	if created.Name != "入口" || created.CreatedBy != "" || created.CreatedAt != 0 || created.UpdatedAt != 0 || p.Added != 1 || p.Affected != 0 || p.Hold || len(p.Duplicates) != 1 || p.Duplicates[0].ID != "a" || p.Duplicates[0].References != 3 {
		t.Fatal(created, p)
	}
	edit := s.CommonRecords[0]
	edit.Name = "新名称"
	edit.CreatedBy = "invalid"
	edit.UpdatedAt = 3333
	next, p = previewCommon(t, s, commonRequest{Action: "edit", Record: edit})
	if next.CommonRecords[0].CreatedBy != "alice" || next.CommonRecords[0].UpdatedAt != 9 || p.Hold || p.Affected != 0 || model.DNSChanged(s, next, true) {
		t.Fatal(next.CommonRecords[0], p)
	}
	for _, action := range []string{"owner", "project", "disable"} {
		next, p = previewCommon(t, s, commonRequest{Action: action, IDs: []string{"a", "b"}, Text: "新值"})
		if p.Changed != 2 || p.Affected != 0 || !p.Hold || !slices.Equal(next.Records, s.Records) || model.DNSChanged(s, next, true) {
			t.Fatal(action, p)
		}
	}
	if !next.CommonRecords[0].Disabled || p.Items[0].References != 3 {
		t.Fatal(p)
	}
	edit = next.CommonRecords[0]
	edit.Value = "192.0.2.100"
	updated, p := previewCommon(t, next, commonRequest{Action: "edit", Record: edit})
	if !updated.CommonRecords[0].Disabled || updated.Records[2].Value != edit.Value || p.Affected != 3 || !p.Hold {
		t.Fatal(updated, p)
	}
}

func TestCommonPlanMoveAndRestore(t *testing.T) {
	s := commonPlanFixture(t)
	next, p := previewCommon(t, s, commonRequest{Action: "relink", Source: "a", Target: "b", IDs: []string{"r1", "r2", "r3"}})
	if !p.Hold || p.Changed != 3 || p.Affected != 3 || p.Enabled != 1 || p.Disabled != 1 || p.Expired != 1 || p.Views != 2 || p.Projects != 2 || !model.DNSChanged(s, next, true) {
		t.Fatal(p)
	}
	for i, old := range s.Records {
		if i < 3 {
			old.Value = "192.0.2.2"
			old.CommonRecordID = "b"
		}
		if next.Records[i] != old {
			t.Fatalf("移动改变了其他属性：%+v", next.Records[i])
		}
	}
	unlinked, p := previewCommon(t, next, commonRequest{Action: "unlink", Source: "b", IDs: []string{"r1"}})
	if p.Affected != 1 || unlinked.Records[0].CommonRecordID != "" || unlinked.Records[0].Value != "192.0.2.2" || model.DNSChanged(next, unlinked, true) {
		t.Fatal(p)
	}
	restored := s.CommonRecords[1]
	restored.Value = "192.0.2.77"
	final, p := previewCommon(t, unlinked, commonRequest{Action: "restore", Record: restored})
	if p.Affected != 3 || !p.Hold || final.Records[0].Value != "192.0.2.2" || final.Records[1].Value != restored.Value || final.Records[3].Value != restored.Value {
		t.Fatal(p)
	}
}

func TestCommonPlanAtomicRejections(t *testing.T) {
	s := commonPlanFixture(t)
	s.Records = append(s.Records, model.Record{ID: "independent", Name: "one.test.", View: "office", Type: "A", Value: "192.0.2.2", TTL: 60})
	before := model.Hash(s)
	unchanged, p, err := commonPlan(s, commonRequest{Action: "delete", IDs: []string{"a", "unused"}}, 100)
	if err != nil || !p.Blocked || p.Token != "" || p.Changed != 0 || len(p.Items) != 2 || p.Items[0].References != 3 || p.Items[1].References != 0 || model.Hash(unchanged) != before {
		t.Fatal(err, p)
	}
	for _, q := range []commonRequest{
		{Action: "relink", Source: "a", Target: "b", IDs: []string{"r1", "r2"}},
		{Action: "relink", Source: "a", Target: "v6", IDs: []string{"r1"}},
		{Action: "relink", Source: "v6", Target: "other", IDs: []string{"r5"}},
		{Action: "unlink", Source: "a", IDs: []string{"r1", "r4"}},
		{Action: "unlink", Source: "a", IDs: []string{"r1", "missing"}},
		{Action: "merge", IDs: []string{"v6", "other"}, Target: "other"},
		{Action: "merge", IDs: []string{"a", "b"}, Target: "a"},
		{Action: "merge", IDs: []string{"a", "b"}, Target: "unused"},
		{Action: "edit", Record: model.CommonRecord{ID: "a", Type: "AAAA", Value: "2001:db8::7"}},
		{Action: "delete", IDs: []string{"missing", "unused"}},
		{Action: "create", Record: s.CommonRecords[0]},
	} {
		if _, _, err := commonPlan(s, q, 100); err == nil || model.Hash(s) != before {
			t.Fatal(q, err)
		}
	}
	loop := model.Default()
	loop.CommonRecords = []model.CommonRecord{{ID: "alias", Type: "CNAME", Value: "other.test."}}
	loop.Records = []model.Record{{ID: "r", Name: "alias.test.", Type: "CNAME", TTL: 30, CommonRecordID: "alias"}}
	if err := model.Normalize(&loop); err != nil {
		t.Fatal(err)
	}
	edit := loop.CommonRecords[0]
	edit.Value = "alias.test."
	if _, _, err = commonPlan(loop, commonRequest{Action: "edit", Record: edit}, 100); err == nil || !strings.Contains(err.Error(), "循环") {
		t.Fatal(err)
	}
}

func TestCommonPlanMergeSameDNS(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seed := commonPlanFixture(t)
	res := db.ApplyCommand(store.Command{ID: "seed", Actor: "admin", Restore: true, Expected: db.State.Load().Revision, Time: 100, State: seed, TrackRecordHistory: true})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	s := *db.State.Load()
	next, p := previewCommon(t, s, commonRequest{Action: "merge", IDs: []string{"v6", "other"}, Target: "v6"})
	if p.Removed != 1 || p.Affected != 1 || !p.Hold || len(p.Items) != 2 || p.AfterReferences != 2 || next.CommonRecords[3] != s.CommonRecords[3] || next.Records[5].CommonRecordID != "v6" {
		t.Fatal(next, p)
	}
	res = db.ApplyCommand(store.Command{ID: "merge", Actor: "admin", Expected: s.Revision, Time: 101, State: next, TrackRecordHistory: true, CommonAction: "merge", CommonTarget: "v6"})
	if res.Error != "" || db.State.Load().DNSRevision != s.DNSRevision || db.State.Load().Revision != s.Revision+1 {
		t.Fatal(res)
	}
	if err := db.Reload(); err != nil {
		t.Fatal(err)
	}
	live := db.State.Load()
	if len(live.CommonRecords) != 4 || live.Records[5].Value != "2001:db8::1" || live.Records[5].CommonRecordID != "v6" {
		t.Fatal(live)
	}
}

func TestCommonPlanImportAndImpact(t *testing.T) {
	s := commonPlanFixture(t)
	update := s.CommonRecords[0]
	update.CreatedBy = "spoof"
	update.Value = "192.0.2.88"
	update.Name = "新入口"
	file := model.CommonImport{Format: "hmengine-dns-common-records/1", CommonRecords: []model.CommonRecord{update, {Name: "副本", Value: update.Value, Type: "A"}}}
	q := commonRequest{ID: "request", Action: "import", Import: &file}
	next, p := previewCommon(t, s, q)
	if !p.Hold || p.Added != 1 || p.Overwritten != 1 || p.Affected != 3 || next.CommonRecords[0].CreatedBy != "alice" || next.Records[1].Value != update.Value || len(p.Duplicates) != 2 {
		t.Fatal(p)
	}
	if next.CommonRecords[len(next.CommonRecords)-1].ID == "" || file.CommonRecords[1].ID != "" {
		t.Fatal("导入 ID")
	}
	_, expired, err := commonPlan(s, q, 300)
	if err != nil || expired.Token == p.Token {
		t.Fatal(err, expired)
	}
	file.CommonRecords[1].ID = "a"
	if _, _, err = commonPlan(s, q, 100); err == nil {
		t.Fatal("导入文件 ID 不能冲突")
	}
}

func TestCommonPlanRevisionAndToken(t *testing.T) {
	b, err := Open(baseConfig(t, "common-preview"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	call := func(route string, q commonRequest, status int) commonPreview {
		t.Helper()
		raw, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		b.commonAPI(w, httptest.NewRequest("POST", "/api/common_records/"+route, bytes.NewReader(raw)))
		if w.Code != status {
			t.Fatalf("%s: %d: %s", route, w.Code, w.Body.String())
		}
		var p commonPreview
		if route == "preview" && status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	q := commonRequest{Action: "create", ID: "op-1", Actor: "admin", Expected: b.Store.State.Load().Revision, Record: model.CommonRecord{ID: "first", Type: "A", Value: "192.0.2.1", Name: "测试记录"}}
	second := q
	second.ID = "op-2"
	second.Record.ID = "second"
	q.Token = call("preview", q, 200).Token
	second.Token = call("preview", second, 200).Token
	bad := q
	bad.Record.Value = "192.0.2.9"
	call("apply", bad, 409)
	bad = q
	bad.Actor = "other"
	call("apply", bad, 409)
	if len(b.Store.State.Load().CommonRecords) != 0 {
		t.Fatal("预览或无效令牌造成写入")
	}
	call("apply", q, 200)
	call("apply", second, 409)
	second.Expected = b.Store.State.Load().Revision
	p := call("preview", second, 200)
	if len(p.Duplicates) != 1 || p.Duplicates[0].ID != "first" {
		t.Fatal(p)
	}
	second.Token = p.Token
	call("apply", second, 200)
	if n := len(b.Store.State.Load().CommonRecords); n != 2 {
		t.Fatal(n)
	}

	// 恢复时以审计原文为准，不能把浏览器提交的其他值当成历史版本。
	edit := commonRequest{Action: "edit", ID: "op-3", Actor: "editor", Expected: b.Store.State.Load().Revision, Record: q.Record}
	edit.Record.Name = "新名称"
	edit.Record.Value = "192.0.2.47"
	edit.Token = call("preview", edit, 200).Token
	call("apply", edit, 200)
	restore := commonRequest{Action: "restore", ID: "op-4", Actor: "editor", Expected: b.Store.State.Load().Revision, Event: "op-3", Before: true, Record: model.CommonRecord{ID: "first", Value: "192.0.2.99"}}
	unknown := restore
	unknown.Record.ID = "second"
	call("preview", unknown, 409)
	restore.Token = call("preview", restore, 200).Token
	call("apply", restore, 200)
	got := b.Store.State.Load().CommonRecords[0]
	if got.Name != q.Record.Name || got.Value != q.Record.Value || got.CreatedBy != "admin" {
		t.Fatal(got)
	}
}
