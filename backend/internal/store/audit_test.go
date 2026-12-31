// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hmengine-dns/backend/internal/audit"
	"hmengine-dns/backend/internal/model"
)

func TestAuditCatalogPendingAndReplica(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.InitReplica(); err != nil {
		t.Fatal(err)
	}
	s.Replication = true
	st := *s.State.Load()
	st.Blocks = []model.Block{{ID: "rule", Name: "bad.test."}}
	res := s.ApplyCommand(Command{ID: "change", Actor: "alice", Time: 1000, Expected: st.Revision, State: st, BlockAction: "save"})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	ctx := context.Background()
	q := audit.Query{Limit: 25, Filter: audit.Filter{Search: "bad.test."}}
	before, e := s.AuditRows(ctx, q)
	if e != nil || len(before.Rows) != 1 || !before.Rows[0].Pending || before.Rows[0].Category != "block" {
		t.Fatal(before, e)
	}
	if e = s.Drain(); e != nil {
		t.Fatal(e)
	}
	after, e := s.AuditRows(ctx, q)
	if e != nil || len(after.Rows) != 1 || after.Rows[0].Pending || after.Rows[0].Hash != before.Rows[0].Hash {
		t.Fatal(after, e)
	}
	if e = s.LocalEvent(Event{ID: "node", Action: "refresh", Time: 1000, Actor: "alice", Result: "success"}); e != nil {
		t.Fatal(e)
	}
	snap, e := s.ExportReplica()
	if e != nil || len(snap.Pending) != 1 {
		t.Fatal("屏蔽审计缺少或混入本地事件", len(snap.Pending), e)
	}
	if _, e = s.DB.Exec("INSERT INTO outbox(id,data) VALUES(?,?)", "change", []byte(snap.Pending[0])); e != nil {
		t.Fatal(e)
	}
	pending, e := s.AuditRows(ctx, q)
	if e != nil || len(pending.Rows) != 1 || !pending.Rows[0].Pending {
		t.Fatal(pending, e)
	}
	if e = s.Drain(); e != nil {
		t.Fatal(e)
	}
	target, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if err = target.InitReplica(); err != nil {
		t.Fatal(err)
	}
	if e = target.InstallReplica(snap, nil); e != nil {
		t.Fatal(e)
	}
	ev, delta, e := target.AuditItem(ctx, "change", before.Rows[0].Hash)
	if e != nil || ev.Action != "block.save" || len(delta) != 1 {
		t.Fatal(ev, delta, e)
	}
	if _, _, e = target.AuditItem(ctx, "change", "invalid"); e == nil {
		t.Fatal("允许读取不同的审计内容")
	}
}
func TestAuditPaginationAndLegacyIndex(t *testing.T) {
	d := t.TempDir()
	s, e := Open(d)
	if e != nil {
		t.Fatal(e)
	}
	tx, e := s.Audi.Begin()
	if e != nil {
		t.Fatal(e)
	}
	for i := range 301 {
		ev := Event{Actor: "test", Time: 1234, Revision: uint64(i + 1), ID: fmt.Sprintf("id-%05d", i), Action: "state.replace", Result: "success", Changes: []model.Change{{Kind: "record", ID: "old", Before: map[string]string{"value": "192.0.2.22"}, After: map[string]string{"value": "192.0.2.23"}}}}
		raw, _ := json.Marshal(ev)
		if _, e = tx.Exec("INSERT INTO events(id,time,data) VALUES(?,?,?)", ev.ID, ev.Time, raw); e != nil {
			t.Fatal(e)
		}
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(d)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	q := audit.Query{Limit: 25, Filter: audit.Filter{From: 1234000, To: 1234000, Actor: "test", Search: "192.0.2.22"}}
	ids := map[string]bool{}
	for {
		out, e := s.AuditRows(context.Background(), q)
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range out.Rows {
			if ids[r.ID] || r.Action != "record.edit" {
				t.Fatal(r)
			}
			ids[r.ID] = true
		}
		if !out.More {
			break
		}
		q.Cursor, q.At = out.Cursor, out.At
	}
	if len(ids) != 301 {
		t.Fatal(len(ids))
	}
	if e = s.pruneAudit(time.Hour); e != nil {
		t.Fatal(e)
	}
	var n int
	if e = s.Audi.QueryRow("SELECT count(*) FROM audit_catalog").Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestAuditLargeEventAndRetirement(t *testing.T) {
	dir := t.TempDir()
	s, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	many := Event{ID: "large", Actor: "test", Time: time.Now().Unix(), Revision: 1, Action: "block.import", Result: "success"}
	for i := range 1958 {
		many.Changes = append(many.Changes, model.Change{Kind: "block", ID: fmt.Sprint(i), After: map[string]any{"id": fmt.Sprint(i), "name": fmt.Sprintf("domain-%d.example.", i), "remark": strings.Repeat("x", 900)}})
	}
	raw, _ := json.Marshal(many)
	if _, e = s.DB.Exec("INSERT INTO outbox(id,data) VALUES(?,?)", many.ID, raw); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Drain(); e != nil {
		t.Fatal(e)
	}
	page, e := s.AuditRows(context.Background(), audit.Query{Limit: 25, Filter: audit.Filter{Search: "domain-1957.example"}})
	if e != nil || len(page.Rows) != 1 || page.Rows[0].Added != 1958 || page.Rows[0].Risk != "high" {
		t.Fatal(page, e)
	}
	summary, _ := json.Marshal(page)
	if len(summary) > 2048 {
		t.Fatal("摘要包含大批量事件正文", len(summary))
	}
	if err := s.LocalEvent(Event{ID: "switching", Action: "pair.switch.test", Time: 1, Result: "requested"}); err != nil {
		t.Fatal(err)
	}
	if err := s.pruneAudit(time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.GetEvent("switching"); v == nil {
		t.Fatal("清理了交接中的审计")
	}
}
