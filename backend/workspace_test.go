// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"hmengine-dns/backend/internal/model"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceIndexAndLinks(t *testing.T) {
	s := model.Default()
	s.Revision = 8
	s.Views = []model.View{{Name: "研发", CIDRs: []string{"192.0.2.0/24"}}}
	s.Zones = []model.Zone{{Name: "example.org."}}
	s.CommonRecords = []model.CommonRecord{{ID: "one", Name: "示例", Type: "A", Value: "192.0.2.3", Disabled: true}}
	s.Blocks = []model.Block{{ID: "stop", Name: "**.example.org."}}
	s.Records = []model.Record{{ID: "foo", Type: "A", Name: "foo.example.org.", Value: "192.0.2.3", CommonRecordID: "one", View: "研发", TTL: 30}}
	before := model.Hash(s)
	b, e := Open(baseConfig(t, "catalog"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	b.Store.State.Store(&s)
	request := func(payload string, code int) string {
		r := httptest.NewRequest("POST", "/api/workspace", strings.NewReader(payload))
		w := httptest.NewRecorder()
		b.workspaceRead(w, r)
		if w.Code != code {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if !strings.Contains(request(`{"mode":"search","search":"192.0.2.9"}`, 200), "研发") {
		t.Fatal("未命中来源网段")
	}
	v := request(`{"mode":"links","kind":"records","id":"foo"}`, 200)
	for _, k := range []string{"common_records", "views", "zones", "blocks"} {
		if !strings.Contains(v, k) {
			t.Fatal("关联不全", k, v)
		}
	}
	request(`{"mode":"detail","revision":7,"kind":"records","id":"foo"}`, 409)
	result := request(`{"mode":"check"}`, 200)
	if !strings.Contains(result, "屏蔽") || !strings.Contains(result, "停用") {
		t.Fatal(result)
	}
	if before != model.Hash(s) {
		t.Fatal("检查改变业务数据")
	}
	changed := s
	changed.Revision++
	changed.Records = nil
	b.Store.State.Store(&changed)
	request(`{"mode":"detail","kind":"records","id":"foo"}`, 404)
}
func TestWorkspaceLargeSnapshot(t *testing.T) {
	s := model.Default()
	for i := range 10000 {
		s.Blocks = append(s.Blocks, model.Block{Name: fmt.Sprintf("x-%d.example.org.", i), ID: fmt.Sprint(i)})
	}
	now := time.Now()
	x := buildWork(&s)
	built := time.Since(now)
	raw, err := json.Marshal(x.check(context.Background(), time.Now().Unix()))
	if err != nil || len(x.rows) < 10000 || len(raw) > 8<<20 {
		t.Fatal(err, len(raw))
	}
	t.Log("10000 条屏蔽规则构建", built, "含检查", time.Since(now))
}
