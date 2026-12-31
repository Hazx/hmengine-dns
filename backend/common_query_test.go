// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestLibraryQueries(t *testing.T) {
	s := commonPlanFixture(t)
	b := &Backend{Store: &store.Store{}}
	b.Store.State.Store(&s)
	query := func(input string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		b.commonAPI(w, httptest.NewRequest("POST", "/api/common_records/query", bytes.NewBufferString(input)))
		if w.Code != 200 {
			t.Fatalf("%s: %s", input, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for raw, count := range map[string]int{
		`{"filter":{"linked":false}}`:                                                                       1,
		`{"filter":{"duplicate":true,"types":["AAAA"],"status":"disabled"}}`:                                1,
		`{"filter":{"minRefs":2,"maxRefs":3,"owner":"","createdBy":"alice","createdFrom":7,"updatedTo":9}}`: 1,
		`{"search":"domain:ONE.test"}`:                                                                      1,
		`{"search":"ip:2001:db8::1"}`:                                                                       2,
		`{"search":"ip:192.0.2.0/24"}`:                                                                      3,
		`{"search":"name:入口"}`:                                                                              2,
		`{"search":"project:另一个项目"}`:                                                                        1,
		`{"search":"owner:BOB"}`:                                                                            1,
		`{"mode":"links","id":"a","filter":{"project":"项目A","view":"office"}}`:                              1,
	} {
		out := query(raw)
		if out["matched"] != float64(count) {
			t.Fatal(raw, out)
		}
	}
	rows := query(`{"sort":"references","direction":"desc"}`)["common_records"].([]any)
	if rows[0].(map[string]any)["id"] != "a" {
		t.Fatal(rows)
	}
	recent := query(`{"mode":"picker","type":"AAAA","recent":["other","gone","v6","a","v6"]}`)
	if recent["total"] != float64(1) || len(recent["recent"].([]any)) != 1 {
		t.Fatal(recent)
	}
	selected := query(`{"mode":"link_export","id":"a","ids":["r2"]}`)["records"].([]any)
	if len(selected) != 1 || selected[0].(map[string]any)["common_record_id"] != nil || selected[0].(map[string]any)["value"] != "192.0.2.1" {
		t.Fatal(selected)
	}
	export := query(`{"mode":"export","ids":["v6"]}`)["common_records"].([]any)
	if len(export) != 1 || export[0].(map[string]any)["name"] != "保留项" || export[0].(map[string]any)["references"] != nil {
		t.Fatal(export)
	}
	old := b.libraryIndex(&s)
	next := s
	next.Records = slices.Clone(s.Records)
	next.Records[0].CommonRecordID = "b"
	b.Store.State.Store(&next)
	updated := b.libraryIndex(&next)
	if old == updated || old.entries["a"].References != 3 || updated.entries["a"].References != 2 {
		t.Fatal("关联索引没有按快照隔离")
	}
}

func TestLibraryPageSizeAndReverseLookup(t *testing.T) {
	s := model.Default()
	for i := 0; i < 5000; i++ {
		s.CommonRecords = append(s.CommonRecords, model.CommonRecord{ID: fmt.Sprint(i), Name: fmt.Sprintf("入口%d", i), Type: "A", Value: fmt.Sprintf("192.0.%d.%d", i/256, i%256)})
	}
	for i := 0; i < 100000; i++ {
		r := model.Record{ID: fmt.Sprint(i), Name: fmt.Sprintf("api%d.example.test.", i), Type: "A", TTL: 60}
		if i < 30000 {
			r.CommonRecordID = s.CommonRecords[i%5000].ID
		}
		s.Records = append(s.Records, r)
	}
	b := &Backend{}
	start := time.Now()
	idx := b.libraryIndex(&s)
	if b.libraryIndex(&s) != idx || len(idx.entries) != 5000 || len(idx.links["99"]) != 6 {
		t.Fatal("反向索引不匹配")
	}
	t.Log("建立索引", time.Since(start))
	for _, q := range []libraryQuery{{Sort: "name", Direction: "asc", Page: 2}, {Search: "domain:api99.example.test"}} {
		start = time.Now()
		data, err := b.queryLibrary(context.Background(), &s, q)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(data)
		if err != nil || len(raw) > 10000 || data["records"] != nil {
			t.Fatal(err, len(raw))
		}
		rows := data["common_records"].([]*libraryRow)
		if q.Search == "" && (len(rows) != 25 || rows[0].ID != "25" || rows[0].References != 6) || q.Search != "" && (len(rows) != 1 || rows[0].ID != "99") {
			t.Fatal(rows)
		}
		t.Logf("返回 %d 条，%d 字节，耗时 %s", len(rows), len(raw), time.Since(start))
	}
}

func TestCommonAssociationHistoryAndSnapshots(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.InitReplica(); err != nil {
		t.Fatal(err)
	}
	s := commonPlanFixture(t)
	if result := db.ApplyCommand(store.Command{ID: "seed", Actor: "admin", Restore: true, Expected: db.State.Load().Revision, State: s, Time: 1}); result.Error != "" {
		t.Fatal(result)
	}
	before := *db.State.Load()
	next, _ := previewCommon(t, before, commonRequest{Action: "relink", Source: "a", Target: "b", IDs: []string{"r2", "r3"}})
	if result := db.ApplyCommand(store.Command{ID: "move", Actor: "admin", Expected: before.Revision, State: next, Time: 2, TrackRecordHistory: true, CommonAction: "relink", CommonTarget: "b"}); result.Error != "" {
		t.Fatal(result)
	}
	for i := 0; i < 2; i++ {
		for _, id := range []string{"a", "b"} {
			rows, err := db.CommonHistory(context.Background(), id, 1)
			if err != nil || len(rows) != 2 || rows[0].Affected != 2 || rows[0].Action != "common.relink" || id == "a" && rows[0].Removed != 2 || id == "b" && rows[0].Added != 2 {
				t.Fatal(err, rows)
			}
		}
		if err = db.Drain(); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := db.ExportReplica()
	if err != nil || len(snap.Pending) != 2 {
		t.Fatal(err, len(snap.Pending))
	}
	backup := model.Backup{State: *db.State.Load(), SHA256: model.Hash(*db.State.Load()), Format: "hmengine-dns/1"}
	raw, _ := json.Marshal(backup)
	var restored model.Backup
	if err := json.Unmarshal(raw, &restored); err != nil || restored.Validate() != nil || restored.State.CommonRecords[0].Name != "入口" || restored.State.Records[1].CommonRecordID != "b" {
		t.Fatal(err)
	}
}
