// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"testing"

	"hmengine-dns/backend/internal/model"
)

func TestBlockIndexedHistoryPendingTransferAndBackfill(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	ctx := context.Background()
	apply := func(command string, rule model.Block) {
		state := *s.State.Load()
		state.Blocks = []model.Block{rule}
		r := s.ApplyCommand(Command{ID: command, Actor: "alice", Expected: state.Revision, Time: 42, TrackRecordHistory: true, State: state, BlockAction: "save", BlockImpact: 3})
		if r.Error != "" {
			t.Fatal(r)
		}
	}
	apply("one", model.Block{ID: "test", Name: "API.Example.Test", Owner: "owner"})
	if s.State.Load().Blocks[0].EditRevision != 1 {
		t.Fatal("missing edit revision")
	}
	v, err := s.BlockHistory(ctx, "test", 1)
	if err != nil || len(v) != 1 || v[0].After.CreatedBy != "alice" || v[0].Action != "block.save" || v[0].Affected != 3 {
		t.Fatal(v, err)
	}
	var raw []byte
	if err = s.DB.QueryRow("SELECT data FROM outbox WHERE id='one'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Audi.Exec("INSERT INTO events(id,time,data) VALUES('one',42,?)", raw); err != nil {
		t.Fatal(err)
	}
	v, err = s.BlockHistory(ctx, "test", 1)
	if err != nil || len(v) != 1 {
		t.Fatal("double counted", v, err)
	}
	if err = s.Drain(); err != nil {
		t.Fatal(err)
	}
	apply("two", model.Block{ID: "test", Name: "api.example.test.", Category: "其他", Remark: "metadata"})
	if s.State.Load().DNSRevision != 1 || s.State.Load().Blocks[0].Generation != 0 {
		t.Fatal("metadata changed DNS policy")
	}
	apply("three", model.Block{ID: "test", Name: "api.example.test.", Action: "allow"})
	if s.State.Load().DNSRevision != 2 || s.State.Load().Blocks[0].Generation != 3 {
		t.Fatal("action must change generation")
	}
	before, err := s.HistoricalBlock(ctx, "two", "test", true)
	if err != nil || before.Owner != "owner" || before.ID != "test" {
		t.Fatal(before, err)
	}
	if _, err = s.HistoricalBlock(ctx, "three", "other-id", false); err == nil {
		t.Fatal("historical rule identity mismatch accepted")
	}
	const drop = "DROP TRIGGER block_event_insert; DROP TRIGGER block_event_update; DROP TABLE block_events"
	if _, err = s.DB.Exec(drop); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Audi.Exec(drop); err != nil {
		t.Fatal(err)
	}
	s.Close()
	replacement, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s = replacement
	v, err = s.BlockHistory(ctx, "test", 1)
	if err != nil || len(v) != 3 || v[0].ID != "three" || v[2].ID != "one" {
		t.Fatal("backfill", v, err)
	}
}

func TestBlockRowDeletionOnlyRemovesSelectedIDs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	state := *s.State.Load()
	state.Blocks = []model.Block{{ID: "a", Name: "a.test."}, {ID: "b", Name: "b.test."}, {ID: "c", Name: "c.test."}}
	if r := s.ApplyCommand(Command{ID: "add", Actor: "alice", State: state}); r.Error != "" {
		t.Fatal(r)
	}
	// 拦截任何对未选择行的更新或删除，避免仅校验最终内容而漏掉整段回写。
	if _, err = s.DB.Exec(`CREATE TRIGGER guard_delete BEFORE DELETE ON domain_blocks WHEN OLD.id!='a' BEGIN SELECT RAISE(ABORT,'unexpected delete'); END;
        CREATE TRIGGER guard_update BEFORE UPDATE ON domain_blocks BEGIN SELECT RAISE(ABORT,'unexpected update'); END`); err != nil {
		t.Fatal(err)
	}
	state = *s.State.Load()
	state.Blocks = state.Blocks[1:]
	if r := s.ApplyCommand(Command{ID: "del", Actor: "alice", State: state, Time: 88, Expected: 1, RecycleOmitted: true}); r.Error != "" {
		t.Fatal(r)
	}
	if err = s.Reload(); err != nil {
		t.Fatal(err)
	}
	got := s.State.Load()
	if len(got.BlockRecycleBin) != 1 || got.BlockRecycleBin[0].Rule.ID != "a" || got.Blocks[0].ID != "b" {
		t.Fatal(got)
	}
}
