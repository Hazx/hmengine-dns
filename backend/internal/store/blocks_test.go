// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"encoding/json"
	"hmengine-dns/backend/internal/model"
	"io"
	"testing"
)

func TestBlockHistoryStorageAndRestore(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := *s.State.Load()
	raw, _ := json.Marshal(before)
	if bytes.Contains(raw, []byte("blocks")) {
		t.Fatal("empty rules changed legacy checksum")
	}
	old := model.Backup{State: before, SHA256: model.Hash(before), Format: "hmengine-dns/1"}
	if err = old.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("DROP TABLE domain_blocks"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	next := *s.State.Load()
	next.Blocks = []model.Block{{ID: "deny", Name: "**.Example", CreatedBy: "fake"}}
	if r := s.ApplyCommand(Command{ID: "new", Actor: "admin", Time: 1, State: next, TrackRecordHistory: true}); r.Error != "" {
		t.Fatal(r)
	}
	if err = s.Drain(); err != nil {
		t.Fatal(err)
	}
	ev, err := s.GetEvent("new")
	if err != nil || ev == nil || len(ev.Changes) != 1 || ev.Changes[0].Kind != "block" {
		t.Fatal(ev, err)
	}
	version := s.State.Load().DNSRevision
	next = *s.State.Load()
	next.Blocks = []model.Block{{ID: "deny", Name: "**.example.", CreatedBy: "fake", Remark: "test"}}
	if r := s.ApplyCommand(Command{ID: "edit", Actor: "user", Time: 2, Expected: 1, State: next, TrackRecordHistory: true}); r.Error != "" {
		t.Fatal(r)
	}
	if s.State.Load().DNSRevision != version || version != 1 {
		t.Fatal("metadata changed DNS revision")
	}
	prev := *s.State.Load()
	s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Reload(); err != nil {
		t.Fatal(err)
	}
	b := s.State.Load().Blocks[0]
	if b.CreatedAt != 1 || b.UpdatedAt != 2 || b.CreatedBy != "admin" || b.Remark != "test" {
		t.Fatal(b)
	}
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if r := s.ApplyCommand(Command{ID: "restore", Actor: "admin", Expected: 2, State: old.State, Restore: true}); r.Error != "" {
		t.Fatal(r)
	}
	if err = s.Reload(); err != nil || len(s.State.Load().Blocks) != 0 {
		t.Fatal(err)
	}
	if err = s.Restore(io.NopCloser(bytes.NewReader(snap.(snapshot)))); err != nil {
		t.Fatal(err)
	}
	if err = s.Reload(); err != nil || model.Hash(*s.State.Load()) != model.Hash(prev) {
		t.Fatal("snapshot mismatch", err)
	}
}

func TestBlockRowChangesKeepSnapshotOrder(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for n, ids := range []string{"abcd", "abcde", "abce", "baec", "bae", "bae", ""} {
		next := *s.State.Load()
		next.Blocks = nil
		for _, r := range ids {
			rule := model.Block{ID: string(r), Name: string(r) + ".test."}
			if n == 5 && r == 'a' {
				rule.Disabled = true
				rule.Remark = "changed"
			}
			next.Blocks = append(next.Blocks, rule)
		}
		if result := s.ApplyCommand(Command{ID: string(rune('a' + n)), Actor: "admin", Expected: next.Revision, State: next}); result.Error != "" {
			t.Fatal(result)
		}
		expected := model.Hash(*s.State.Load())
		if err = s.Reload(); err != nil || model.Hash(*s.State.Load()) != expected {
			t.Fatal(n, err)
		}
	}
}
