// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/backend/internal/audit"
	"hmengine-dns/backend/internal/model"
)

func queueEvent(t *testing.T, id string) []byte {
	t.Helper()
	raw, err := json.Marshal(Event{ID: id, Actor: "owner", Time: time.Now().Unix(), Revision: 1, Action: "record.edit", Result: "success",
		Changes: []model.Change{{Kind: "record", After: model.Record{ID: "r", Name: "site.example.", Type: "A", Value: "192.0.2.8", TTL: 300}}}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestQueueIsolationAndExplicitRetry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := openRecordStore(t, dir)
	if err := s.LocalEvent(Event{ID: "collision", Action: "refresh", Actor: "operator", Result: "success", Time: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Audi.Exec(`CREATE TRIGGER reject_one AFTER INSERT ON events WHEN new.id='blocked' BEGIN SELECT raise(FAIL,'reject'); END`); err != nil {
		t.Fatal(err)
	}
	for id, raw := range map[string][]byte{
		"bad": []byte("{"), "blocked": queueEvent(t, "blocked"), "wrong": queueEvent(t, "other"),
		"good": queueEvent(t, "good"), "collision": queueEvent(t, "collision"),
	} {
		if _, err := s.DB.Exec("INSERT INTO outbox VALUES(?,?)", id, raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Drain(); err == nil {
		t.Fatal("invalid events not reported")
	}
	status, err := s.QueueStatus(ctx)
	if err != nil || status["isolated"] != 4 || status["live"] != 4 || status["archived"] != int64(1) || status["failures"] != int64(4) {
		t.Fatal(status, err)
	}
	if ev, err := s.GetEvent("good"); err != nil || ev == nil {
		t.Fatal("valid event blocked", err)
	}
	if ev, err := s.GetEvent("collision"); err != nil || ev == nil || ev.Actor != "operator" {
		t.Fatal("original overwritten", err)
	}
	info, e := s.AuditSummary(ctx, "collision")
	if e != nil || info.Actor != "operator" {
		t.Fatal(info, e)
	}
	if ev, _, canRestore, e := s.AuditDetail(ctx, info.ID, info.Hash); e != nil || canRestore || ev.Actor != "operator" {
		t.Fatal(ev, canRestore, e)
	}
	if items, e := s.AuditExport(ctx, map[string]string{info.ID: info.Hash}); e != nil || len(items) != 1 {
		t.Fatal(items, e)
	}
	if ev, err := s.GetEvent("blocked"); err != nil || ev != nil {
		t.Fatal("partial insert", err)
	}
	if _, err = s.AuditRows(ctx, audit.Query{Limit: 25}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = openRecordStore(t, dir)
	if _, err = s.Audi.Exec("DROP TRIGGER reject_one"); err != nil {
		t.Fatal(err)
	}
	if err = s.RetryAudit(ctx, "blocked"); err != nil {
		t.Fatal(err)
	}
	if err = s.RetryAudit(ctx, "good"); err == nil {
		t.Fatal("replayed non-isolated event")
	}
	status, err = s.QueueStatus(ctx)
	if err != nil || status["isolated"] != 3 || status["live"] != 3 {
		t.Fatal(status, err)
	}
}

func TestQueueReclaimInterruption(t *testing.T) {
	s := openRecordStore(t, t.TempDir())
	for _, id := range []string{"a", "b"} {
		if _, err := s.DB.Exec("INSERT INTO outbox VALUES(?,?)", id, queueEvent(t, id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.Exec(`CREATE TRIGGER stop_delete BEFORE DELETE ON outbox WHEN old.id='b' BEGIN SELECT raise(ABORT,'stop'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Drain(); err == nil {
		t.Fatal("reclaim fault ignored")
	}
	if n, err := s.PendingLive(); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if rows, err := s.Events(10, 0); err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if _, err := s.DB.Exec("DROP TRIGGER stop_delete"); err != nil {
		t.Fatal(err)
	}
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Pending(); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if rows, err := s.Events(10, 0); err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
}

func TestQueueIndependentBackfillAndCapacity(t *testing.T) {
	s := openRecordStore(t, t.TempDir())
	s.MaxPending = 1
	s.Storage.AuditBackfillBatchEntries = 1
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, id := range []string{"old1", "old2"} {
		if err = s.MergeBackfill(tx, id, queueEvent(t, id)); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = s.AuditPressure(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("INSERT INTO outbox VALUES('new',?)", queueEvent(t, "new")); err != nil {
		t.Fatal(err)
	}
	if err = s.AuditPressure(); err == nil {
		t.Fatal("live count limit missed")
	}
	if err = s.Drain(); err != nil {
		t.Fatal(err)
	}
	q, err := s.QueueStatus(context.Background())
	if err != nil || q["live"] != 0 || q["backfill"] != 1 {
		t.Fatal(q, err)
	}
	if err = s.AuditPressure(); err != nil {
		t.Fatal(err)
	}
	s.Storage.AuditPendingMaxSize = "1MB"
	if _, err = s.DB.Exec("UPDATE outbox SET data=zeroblob(1048576)"); err != nil {
		t.Fatal(err)
	}
	if err = s.AuditPressure(); err == nil {
		t.Fatal("byte limit missed")
	}
}

func TestLocalEventClaimAndRetention(t *testing.T) {
	s := openRecordStore(t, t.TempDir())
	ev := Event{ID: "task", Actor: "alice", Action: "pause", Time: 1, Result: "requested", Fingerprint: "request-1"}
	var claims atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.LocalEvent(ev) == nil {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatal("multiple operations registered", claims.Load())
	}
	for _, key := range []string{"actor", "action", "fingerprint", "time", "revision"} {
		update := ev
		update.Result = "success"
		switch key {
		case "actor":
			update.Actor = "bob"
		case "action":
			update.Action = "delete"
		case "fingerprint":
			update.Fingerprint = "request-2"
		case "time":
			update.Time = 2
		case "revision":
			update.Revision = 1
		}
		if s.FinishEvent(update) == nil {
			t.Fatal("accepted changed " + key)
		}
	}
	now := time.Now().Unix()
	for _, id := range []string{"old", "new"} {
		if err := s.LocalEvent(Event{ID: id, Actor: "a", Action: "refresh", Time: now, Result: "success", Detail: strings.Repeat("x", 600<<10)}); err != nil {
			t.Fatal(err)
		}
		now++
	}
	s.Storage.AuditMaxSize = "1MB"
	if err := s.pruneAudit(time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, e := s.GetEvent("old"); got != nil || e != nil {
		t.Fatal("capacity limit ignored", e)
	}
	if got, e := s.GetEvent("new"); got == nil || e != nil {
		t.Fatal("pruned beyond required capacity", e)
	}
	ev.Result = "success"
	if err := s.FinishEvent(ev); err != nil {
		t.Fatal("unresolved action lost", err)
	}
	ev.Result = "failed"
	if err := s.FinishEvent(ev); err == nil {
		t.Fatal("changed final result")
	}
}

func TestHistoryIndexRepairAndBranchGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := openRecordStore(t, dir)
	st := *s.State.Load()
	st.Records = []model.Record{{ID: "r", Name: "site.example.", Type: "A", Value: "192.0.2.9", TTL: 300}}
	if res := s.ApplyCommand(Command{ID: "historic", Actor: "alice", Time: time.Now().Unix(), State: st}); res.Error != "" {
		t.Fatal(res)
	}
	if _, err := s.Audi.Exec("DROP TRIGGER record_event_insert"); err != nil {
		t.Fatal(err)
	}
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = openRecordStore(t, dir)
	for _, kind := range []string{"business", "audit"} {
		if events, e := s.RecordHistory(ctx, "r", 1); e != nil || len(events) != 1 {
			t.Fatal(events, e)
		}
		if err := s.RebuildAuditIndexes(ctx, kind); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.HistoricalRecord(ctx, "historic", "r", false); err != nil {
		t.Fatal(err)
	}
	info, err := s.AuditSummary(ctx, "historic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`INSERT INTO recovery_conflicts SELECT id,revision,'events',hash,'old','new',x'7B7D',x'7B7D',1,1 FROM operations WHERE id='historic'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.HistoricalRecord(ctx, "historic", "r", false); err == nil {
		t.Fatal("restored superseded history")
	}
	if ev, _, ok, e := s.AuditDetail(ctx, info.ID, info.Hash); e != nil || ok || ev.ID != info.ID {
		t.Fatal(ev, ok, e)
	}
	if x, e := s.AuditExport(ctx, map[string]string{info.ID: info.Hash}); e != nil || len(x) != 1 {
		t.Fatal(x, e)
	}
}

func TestChunkedRepairAndIndexedRetention(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := openRecordStore(t, dir)
	tx, err := s.Audi.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DROP TRIGGER record_event_insert"); err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare("INSERT INTO events VALUES (?,?,?)")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for i := range 1152 {
		id := fmt.Sprintf("e-%06d", i)
		ev := Event{ID: id, Time: now, Actor: "reader", Revision: uint64(i + 1), Result: "success", Action: "record.create",
			Detail: fmt.Sprintf("note-%06d", i), Changes: []model.Change{{Kind: "record", After: model.Record{ID: "r", Name: "site.example.", Type: "A", Value: "192.0.2.10", TTL: 300}}}}
		raw, e := json.Marshal(ev)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = stmt.Exec(id, now, raw); e != nil {
			t.Fatal(e)
		}
	}
	if err = buildHistory(ctx, tx, "events", false); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if done, e := repairHistoryBatch(ctx, s.Audi, "events"); e != nil || done {
		t.Fatal(done, e)
	}
	var cursor string
	if e := s.ReadAudit.QueryRow("SELECT cursor FROM history_repair WHERE id=1").Scan(&cursor); e != nil || cursor != "e-000127" {
		t.Fatal(cursor, e)
	}
	// 模拟首批已提交后退出；重新打开应续接索引及摘要，并继续支持原文过滤。
	s.Close()
	s = openRecordStore(t, dir)
	var count int
	if e := s.ReadAudit.QueryRow("SELECT count(*) FROM history_repair").Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
	if e := s.ReadAudit.QueryRow("SELECT count(*) FROM record_events WHERE record_id='r'").Scan(&count); e != nil || count != 1152 {
		t.Fatal(count, e)
	}
	s.MaxEvents = 7
	for _, want := range []int{152, 7} {
		if e := s.pruneAudit(time.Hour); e != nil {
			t.Fatal(e)
		}
		if e := s.ReadAudit.QueryRow("SELECT count(*) FROM record_events WHERE record_id='r'").Scan(&count); e != nil || count != want {
			t.Fatal(count, e)
		}
	}
	item, e := s.AuditSummary(ctx, "e-001151")
	if e != nil {
		t.Fatal(e)
	}
	n := int64(1)
	q := audit.Query{Limit: 25, Filter: audit.Filter{Search: "NOTE-001151", Category: item.Category, Result: item.Result, Risk: item.Risk, Action: "create", Actor: "reader", Min: &n, Max: &n}}
	result, e := s.AuditRows(ctx, q)
	if e != nil || len(result.Rows) != 1 || result.Rows[0].ID != item.ID {
		t.Fatal(result, e)
	}
	if ev, changes, e := s.AuditItem(ctx, item.ID, item.Hash); e != nil || ev.ID != item.ID || len(changes) != 1 {
		t.Fatal(ev, e)
	}
	if _, e = s.AuditSummary(ctx, "e-000001"); e == nil {
		t.Fatal("obsolete summary retained")
	}
}
