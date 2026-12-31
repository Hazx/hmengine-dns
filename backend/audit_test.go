// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestAuditRecoverySelectionAndReplay(t *testing.T) {
	b, e := Open(baseConfig(t, "audit"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	actor := "tester"
	perform := func(id, value string) {
		st := commonCandidate(*b.Store.State.Load())
		st.Records = []model.Record{{ID: "one", Name: "one.example.", Type: "A", Value: value, TTL: 30}, {ID: "two", Name: "two.example.", Type: "A", Value: value, TTL: 30}}
		status, res := b.commitCommand(context.Background(), store.Command{ID: id, Actor: actor, State: st, Expected: st.Revision})
		if status != 200 {
			t.Fatal(status, res)
		}
	}
	perform("original", "192.0.2.1")
	perform("edit", "192.0.2.2")
	meta, e := b.Store.AuditSummary(context.Background(), "edit")
	if e != nil {
		t.Fatal(e)
	}
	invoke := func(q auditRecovery, want int) map[string]any {
		body, _ := json.Marshal(q)
		w := httptest.NewRecorder()
		b.auditRestore(w, httptest.NewRequest("POST", "/api/audit/restore", bytes.NewReader(body)))
		if w.Code != want {
			t.Fatalf("expected %d got %d %s", want, w.Code, w.Body.String())
		}
		var out map[string]any
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("响应格式")
		}
		return out
	}
	req := auditRecovery{Actor: actor, Event: "edit", Hash: meta.Hash, ID: "restore", Expected: meta.Revision, Indices: []int{0}, Mode: "preview", Before: true}
	p := invoke(req, 200)
	req.At = int64(p["at"].(float64))
	req.Token = p["token"].(string)
	req.Mode = "apply"
	forged := req
	forged.Indices = []int{1}
	invoke(forged, 409)
	forged = req
	forged.Actor = "other"
	invoke(forged, 409)
	forged = req
	forged.At = time.Now().Unix() - 122
	invoke(forged, 409)
	if b.Store.State.Load().Revision != meta.Revision {
		t.Fatal("拒绝后仍然变更")
	}
	invoke(req, 200)
	invoke(req, 200)
	req.Mode = "result"
	if !invoke(req, 200)["committed"].(bool) {
		t.Fatal("缺少回执")
	}
	st := b.Store.State.Load()
	if st.Revision != meta.Revision+1 || st.Records[0].Value != "192.0.2.1" || st.Records[1].Value != "192.0.2.2" {
		t.Fatal(st.Records)
	}
	r, e := b.Store.AuditSummary(context.Background(), "restore")
	if e != nil || r.Related != "edit" || r.Risk != "high" {
		t.Fatal(r, e)
	}
	old, e := b.Store.AuditSummary(context.Background(), "edit")
	if e != nil || old.Hash != meta.Hash {
		t.Fatal("历史记录被改写")
	}
	req.Mode = "apply"
	req.ID = "new"
	invoke(req, 409)
	items, err := b.Store.AuditExport(context.Background(), map[string]string{"edit": meta.Hash, "restore": r.Hash})
	if err != nil || len(items) != 2 {
		t.Fatal(err)
	}
	_, changes, e := b.Store.AuditItem(context.Background(), r.ID, r.Hash)
	if e != nil || len(changes) != 1 || changes[0].Operation() != "edit" {
		t.Fatal(e, changes)
	}

}
