// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
)

func recordFixture() model.State {
	s := model.Default()
	s.Records = []model.Record{
		{ID: "a", Name: "one.test.", Type: "A", Value: "192.0.2.1", TTL: 300, CreatedAt: 10, CreatedBy: "creator"},
		{ID: "b", Name: "two.test.", Type: "A", Value: "192.0.2.1", TTL: 300, CommonRecordID: "c"},
		{ID: "v6", Name: "v6.test.", Type: "AAAA", Value: "2001:db8::1", TTL: 300},
	}
	s.CommonRecords = []model.CommonRecord{{ID: "c", Type: "A", Value: "192.0.2.1"}}
	return s
}
func TestRecordSelectionFilters(t *testing.T) {
	r := recordFixture().Records[2]
	r.Owner = "张三"
	r.Project = "项目A"
	r.View = "lan"
	r.ForceResolve = true
	r.ExpiresAt = 200
	r.CreatedAt = 77
	for search, want := range map[string]bool{"DOMAIN:V6.TEST": true, "ip:2001:db8::/64": true, "ip:2001:db8:1::/64": false, "ip:2001:db8::01": true, "owner:张三": true, "owner:张": false, "project:项目a": true, "v6.": true, "domain:v6": false} {
		f, e := recordMatcher(search)
		if e != nil || f(r) != want {
			t.Fatal(search, e)
		}
	}
	if _, e := recordMatcher("ip:10.0.0.0/100"); e == nil {
		t.Fatal("invalid prefix")
	}
	linked := false
	f := recordFilter{Types: []string{"A", "AAAA"}, View: &r.View, Linked: &linked, Force: &r.ForceResolve, CreatedFrom: 77, ExpiresTo: 200, Status: "soon"}
	if !f.matches(r, recordStatus(r, 100)) || f.matches(r, recordStatus(r, 200)) {
		t.Fatal("filter")
	}
}
func TestPagedDomainSorting(t *testing.T) {
	s := model.Default()
	for i := 10000; i > 0; i-- {
		s.Records = append(s.Records, model.Record{ID: fmt.Sprint(i), Name: fmt.Sprintf("node%d.test.", i), Type: "A", Value: "192.0.2.1", CreatedAt: int64(i), TTL: uint32(i)})
	}
	b := &Backend{}
	for _, key := range []string{"name", "ttl", "created_at"} {
		w := httptest.NewRecorder()
		q := recordRequest{Size: 25, Page: 2, Sort: key, Direction: "asc"}
		start := time.Now()
		if e := b.recordQuery(w, httptest.NewRequest("POST", "/", nil), s, q); e != nil {
			t.Fatal(e)
		}
		var got struct {
			Total, Matched int
			Records        []model.Record
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Total != 10000 || got.Matched != 10000 || len(got.Records) != 25 || got.Records[0].ID != "26" || got.Records[24].ID != "50" || w.Body.Len() > 10000 {
			t.Fatal(err, got.Total, got.Matched, w.Body.Len(), got.Records[0])
		}
		t.Logf("10000 records sorted by %s, page 2, %d bytes, %v", key, w.Body.Len(), time.Since(start))
	}
	if s.Records[0].ID != "10000" {
		t.Fatal("changed read-only snapshot")
	}
}
func TestRecordBatchSafeguards(t *testing.T) {
	s := recordFixture()
	q := recordRequest{ID: "op", Actor: "alice", Action: "replace", All: true, Type: "A", From: "192.0.2.1", To: "192.0.2.33"}
	next, p, e := recordPlan(s, q, 100)
	if e != nil || p.Changed != 1 || len(p.Warnings) != 1 || next.Records[1].Value != q.From || next.Records[0].Value != q.To || s.Records[0].Value != q.From {
		t.Fatal(next, p, e)
	}
	q.To = "192.0.2.34"
	_, other, _ := recordPlan(s, q, 100)
	if p.Token == other.Token {
		t.Fatal("preview did not bind target")
	}
	q.Action = "expiry"
	q.Days = 7
	q.Anchor = 200
	q.All = false
	q.IDs = []string{"a", "b"}
	s.Records[0].ExpiresAt = 300
	next, _, e = recordPlan(s, q, 200)
	if e != nil || next.Records[0].ExpiresAt != 300+weekSeconds || next.Records[1].ExpiresAt != 200+weekSeconds {
		t.Fatal(e, next)
	}
	q.IDs = append(q.IDs, "unknown")
	if _, _, e = recordPlan(s, q, 200); e == nil {
		t.Fatal("missing selection")
	}
}
func TestRecordRisksAndImport(t *testing.T) {
	s := recordFixture()
	s.Blocks = []model.Block{{ID: "b", Name: "**.example.test."}}
	s.Records = append(s.Records, model.Record{ID: "w", Name: "*.example.test.", Type: "A", Value: "192.0.2.1", TTL: 300})
	incoming := model.Record{Name: "api.example.test.", Type: "A", TTL: 300, Value: "192.0.2.2"}
	q := recordRequest{ID: "import-id", Actor: "user", Action: "import", Import: &model.RecordImport{Format: "hmengine-dns-records/2", Records: []model.Record{incoming}}}
	next, p, e := recordPlan(s, q, 100)
	if e != nil || p.Changed != 1 || p.Added != 1 || len(p.Warnings) != 2 {
		t.Fatal(e, p)
	}
	again, p2, e := recordPlan(s, q, 100)
	if e != nil || model.Hash(next) != model.Hash(again) || p.Token != p2.Token {
		t.Fatal("import not repeatable")
	}
	incoming.ID = "new"
	q = recordRequest{Action: "create", Record: incoming}
	if _, _, e = recordPlan(next, q, 100); e == nil {
		t.Fatal("accepted duplicate")
	}
	q.Record.Value = "192.0.2.3"
	if _, p, e = recordPlan(next, q, 100); e != nil || !strings.Contains(strings.Join(p.Warnings, " "), "多个地址") {
		t.Fatal(p, e)
	}
	q.Record.Type = "CNAME"
	q.Record.Value = "target.test."
	if _, _, e = recordPlan(next, q, 100); e == nil {
		t.Fatal("accepted mixed CNAME")
	}
	q.Record.Name = "loop.test."
	q.Record.Value = "loop.test."
	if _, _, e = recordPlan(next, q, 100); e == nil || !strings.Contains(e.Error(), "循环") {
		t.Fatal(e)
	}
}
func TestRecordOperationHistoryAndStaleSubmission(t *testing.T) {
	b, e := Open(baseConfig(t, "one"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	call := func(path string, q recordRequest, want int) recordPreview {
		raw, _ := json.Marshal(q)
		w := httptest.NewRecorder()
		b.recordsAPI(w, httptest.NewRequest("POST", "/api/records/"+path, bytes.NewReader(raw)))
		if w.Code != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		var p recordPreview
		json.Unmarshal(w.Body.Bytes(), &p)
		return p
	}
	q := recordRequest{Action: "create", Actor: "creator", ID: "create-1", Expected: b.Store.State.Load().Revision, Record: recordFixture().Records[0]}
	q.Token = call("preview", q, 200).Token
	bad := q
	bad.Record.Owner = "modified"
	call("apply", bad, 409)
	call("apply", q, 200)
	call("apply", q, 409)
	q.Action = "edit"
	q.ID = "edit-2"
	q.Actor = "editor"
	q.Expected++
	q.Record.Name = "renamed.test."
	q.Token = call("preview", q, 200).Token
	call("apply", q, 200)
	for i := 0; i < 2; i++ {
		history, err := b.Store.RecordHistory(context.Background(), "a", 1)
		if err != nil || len(history) != 2 || history[0].Before.Name != "one.test." || history[0].After.Name != "renamed.test." || history[0].After.CreatedBy != "creator" || history[0].Actor != "editor" {
			t.Fatal(history, err)
		}
		if err = b.Store.Drain(); err != nil {
			t.Fatal(err)
		}
	}
}
