// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"testing"

	"hmengine-dns/backend/internal/model"
)

func TestRecordImportShowsIndirectChanges(t *testing.T) {
	s := model.Default()
	s.Records = []model.Record{
		{ID: "one", Name: "one.test.", Type: "A", TTL: 300, Value: "192.0.2.1", Remark: "旧"},
		{ID: "two", Name: "one.test.", Type: "A", TTL: 300, Value: "192.0.2.2"},
		{ID: "other", Name: "other.test.", Type: "A", TTL: 300, Value: "192.0.2.3"},
		{ID: "same", Name: "same.test.", Type: "A", TTL: 300, Value: "192.0.2.4"},
		{ID: "keep", Name: "keep.test.", Type: "A", TTL: 300, Value: "192.0.2.5"},
	}
	in := model.RecordImport{Format: "hmengine-dns-records/2", Records: []model.Record{
		{Name: "one.test.", Type: "A", TTL: 120, Value: "192.0.2.1", Remark: "新"},
		{Name: "other.test.", Type: "CNAME", TTL: 300, Value: "one.test."},
		s.Records[3],
	}}
	old := model.Hash(s)
	_, preview, err := recordPlan(s, recordRequest{ID: "import", Action: "import", Actor: "admin", Import: &in}, 100)
	if err != nil {
		t.Fatal(err)
	}
	rows, ok := preview.ImportDiff.([]importDifference)
	if !ok || len(rows) != 5 || preview.Added != 1 || preview.Disabled != 1 || preview.Overwritten != 1 || preview.Changed != 4 {
		t.Fatal(preview)
	}
	for i, kind := range []string{"updated", "ttl", "conflict", "unchanged", "added"} {
		if rows[i].Kind != kind {
			t.Fatal(rows)
		}
	}
	if rows[0].Changes["remark"] != [2]any{"旧", "新"} || rows[1].Changes["ttl"] != [2]any{uint32(300), uint32(120)} ||
		rows[2].Changes["disabled"] != [2]any{false, true} || rows[4].Value != "one.test." {
		t.Fatal(rows)
	}
	if model.Hash(s) != old {
		t.Fatal("预览不可修改原数据")
	}
	if _, err := json.Marshal(preview); err != nil {
		t.Fatal(err)
	}
	in.Records = in.Records[2:]
	_, unchanged, err := recordPlan(s, recordRequest{ID: "same", Action: "import", Actor: "admin", Import: &in}, 100)
	if err != nil || unchanged.Changed != 0 || len(unchanged.ImportDiff.([]importDifference)) != 1 {
		t.Fatal(unchanged, err)
	}
}
