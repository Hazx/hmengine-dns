// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestCommonUnlinkedMatchAndExplicitBind(t *testing.T) {
	s := commonPlanFixture(t)
	s.Records = append(s.Records,
		model.Record{ID: "free", Name: "same.test.", Type: "AAAA", Value: "2001:0db8:0:0::1", View: "office", Owner: "user", Project: "项目", TTL: 115, ForceResolve: true, ExpiresAt: 210},
		model.Record{ID: "other-value", Name: "other.test.", Type: "AAAA", Value: "2001:db8::12", TTL: 126},
		model.Record{ID: "other-free", Name: "more.test.", Type: "AAAA", Value: "2001:db8::1", TTL: 100, Disabled: true})
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	b := new(Backend)
	out, err := b.queryLibrary(context.Background(), &s, libraryQuery{ID: "v6", Mode: "candidate_ids"})
	if err != nil || len(out["ids"].([]string)) != 2 {
		t.Fatal(out, err)
	}
	out, err = b.queryLibrary(context.Background(), &s, libraryQuery{DomainID: "free", Mode: "candidates", Search: "project:项目", IDs: []string{"other-free"}})
	if err != nil || out["matched"].(int) != 1 || len(out["alternatives"].([]*libraryRow)) != 2 || len(out["outside"].([]string)) != 1 {
		t.Fatal(out, err)
	}
	orig := model.Hash(s)
	q := commonRequest{Action: "bind", Target: "v6", IDs: []string{"free", "other-free"}}
	next, p := previewCommon(t, s, q)
	if model.DNSChanged(s, next, true) || p.LinkedOnly != 2 || p.Affected != 2 || !p.Hold {
		t.Fatal(p)
	}
	row := next.Records[len(next.Records)-3]
	if row.CommonRecordID != "v6" || row.Project != "项目" || row.Owner != "user" || row.TTL != 115 || row.View != "office" || row.ExpiresAt != 210 || !row.ForceResolve {
		t.Fatal(row)
	}
	for _, id := range []string{"r5", "r6", "missing", "free", "other-value"} {
		q.IDs = []string{"free", id}
		if _, _, err = commonPlan(s, q, 100); err == nil {
			t.Fatal("不允许绑定", id)
		}
	}
	q.IDs = []string{"free"}
	q.Target = "other"
	if _, _, err = commonPlan(s, q, 100); err == nil {
		t.Fatal("停用项不可新增关联")
	}
	q = commonRequest{Action: "create", IDs: []string{"free"}, Record: model.CommonRecord{ID: "new", Type: "AAAA", Value: "2001:db8::1"}}
	next, p = previewCommon(t, s, q)
	if p.Added != 1 || p.LinkedOnly != 1 || !p.Hold || len(p.Duplicates) == 0 || next.Records[len(s.Records)-3].CommonRecordID != "new" || model.DNSChanged(s, next, true) {
		t.Fatal(p)
	}
	if model.Hash(s) != orig {
		t.Fatal("预览污染了快照")
	}
}

func TestCommonRangesStatisticsAndExport(t *testing.T) {
	s := commonPlanFixture(t)
	now := time.Now().Unix()
	s.Records[0].ExpiresAt = now + 1000
	s.RecycleBin = []model.DeletedRecord{{Record: s.Records[0], DeletedBy: "admin", DeletedAt: now}}
	s.RecycleBin[0].Record.ID = "tomb"
	b := new(Backend)
	query := func(q libraryQuery) map[string]any {
		out, err := b.queryLibrary(context.Background(), &s, q)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	id := []string{"a", "b"}
	result := query(libraryQuery{Search: "project:另一个项目", IDs: id})
	if !slices.Equal(result["outside"].([]string), []string{"a"}) {
		t.Fatal(result)
	}
	rows := query(libraryQuery{Mode: "export", Search: "project:另一个项目", Scope: "filtered"})["common_records"].([]*model.CommonRecord)
	if len(rows) != 1 || rows[0].ID != "b" {
		t.Fatal(rows)
	}
	if len(query(libraryQuery{Mode: "export", IDs: id, Search: "no-match"})["common_records"].([]*model.CommonRecord)) != 2 {
		t.Fatal("已选项应优先")
	}
	if len(query(libraryQuery{Mode: "export", Search: "no-match"})["common_records"].([]*model.CommonRecord)) != 0 {
		t.Fatal("未匹配应返回空")
	}
	if query(libraryQuery{SameValue: "v6"})["matched"].(int) != 2 {
		t.Fatal("同值组应包含同类型的规范化等价值")
	}
	q := libraryQuery{Mode: "link_selection", ID: "a", Search: "domain:one.test", IDs: []string{"r1", "r2"}}
	out := query(q)
	if !slices.Equal(out["outside"].([]string), []string{"r2"}) || len(out["records"].([]*model.Record)) != 2 {
		t.Fatal(out)
	}
	stats := out["stats"].(map[string]int)
	if stats["enabled"] != 1 || stats["soon"] != 1 || stats["recycled"] != 1 || stats["disabled"] != 1 || stats["expired"] != 1 || stats["views"] != 2 || stats["projects"] != 2 {
		t.Fatal(stats)
	}
	q.Mode = "link_export"
	q.IDs = nil
	if len(query(q)["records"].([]*model.Record)) != 1 {
		t.Fatal("关联清单应按筛选导出")
	}
	for _, mode := range []string{"export", "link_export"} {
		if _, err := b.queryLibrary(context.Background(), &s, libraryQuery{Mode: mode, ID: "a", Scope: "unsupported"}); err == nil {
			t.Fatal("错误导出范围", mode)
		}
		if _, err := b.queryLibrary(context.Background(), &s, libraryQuery{Mode: mode, ID: "a", Scope: "selected"}); err == nil {
			t.Fatal(mode)
		}
	}
}

func TestCommonApplyReceiptAcrossRestart(t *testing.T) {
	cfg := baseConfig(t, "one")
	b, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if b != nil {
			b.Close()
		}
	}()
	call := func(action string, arg any, code int) []byte {
		request, _ := json.Marshal(arg)
		w := httptest.NewRecorder()
		b.commonAPI(w, httptest.NewRequest("POST", "/api/common_records/"+action, bytes.NewReader(request)))
		if w.Code != code {
			t.Fatalf("%s %d %s", action, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	q := commonRequest{Expected: b.Store.State.Load().Revision, Action: "create", ID: "request", Actor: "operator-a", Record: model.CommonRecord{ID: "item", Type: "A", Value: "192.0.2.10"}}
	var preview commonPreview
	if err := json.Unmarshal(call("preview", q, 200), &preview); err != nil || len(preview.Fingerprint) != 64 {
		t.Fatal(preview, err)
	}
	check := libraryQuery{Mode: "result", ID: q.ID, Actor: q.Actor, Fingerprint: preview.Fingerprint}
	if !bytes.Contains(call("query", check, 200), []byte(`"committed":false`)) {
		t.Fatal("提前确认")
	}
	q.Token = preview.Token
	var result store.Result
	if err := json.Unmarshal(call("apply", q, 200), &result); err != nil || result.Revision != q.Expected+1 {
		t.Fatal(result, err)
	}
	b.Close()
	b, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(call("query", check, 200), []byte(`"committed":true`)) {
		t.Fatal("回执丢失")
	}
	call("apply", q, 200)
	check.Actor = "operator-b"
	call("query", check, 409)
	q.Record.Name = "changed"
	call("apply", q, 409)
	if b.Store.State.Load().Revision != result.Revision {
		t.Fatal("操作被重复应用")
	}
}
