// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"slices"
	"testing"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func blockImportRows(lines ...string) *blockImport {
	v := &blockImport{}
	for _, line := range lines {
		v.Rows = append(v.Rows, json.RawMessage(line))
	}
	return v
}

func TestBlockImportFieldsIdentityAndValidation(t *testing.T) {
	s := model.Default()
	s.Blocks = []model.Block{{ID: "old", Name: "abc.test.", Remark: "keep", Owner: "Alice", Disabled: true, CreatedBy: "owner"}}
	original := model.Hash(s)
	q := blockCommand{ID: "job", Actor: "operator", Action: "import", Import: blockImportRows(
		`{"id":"fake","name":"AbC.Test","created_by":"fake","owner":"Bob"}`,
		`{"name":"*.abc.test","created_by":"fake"}`,
		`{"name":"**.abc.test"}`,
		`{"name":"*.ABC.TEST."}`,
		`{"name":"*.wild.test","action":"allow"}`,
		`{"name":"abc.test","view":"unknown"}`,
		`{"name":"."}`,
		`{"name":"broken","disabled":"false"}`,
	)}
	next, p, err := blockPlan(s, q, 100)
	if err != nil || !p.Blocked || p.Items[3].Kind != "duplicate" || p.Items[4].Kind != "invalid" || model.Hash(next) != original {
		t.Fatal("invalid rows must block entire import", p, err)
	}
	q.Import.Exclude = []int{4, 5, 6, 7, 8}
	for _, mode := range []string{"", "preserve", "add", "explicit", "replace"} {
		q.Import.Mode = mode
		next, p, err = blockPlan(s, q, 100)
		if err != nil || p.Blocked || len(next.Blocks) != 3 || len(next.BlockBatches) != 1 || model.Hash(s) != original {
			t.Fatal(mode, p, err)
		}
		if next.Blocks[1].CreatedBy != "" || next.Blocks[0].ID != "old" || next.Blocks[0].CreatedBy != "owner" {
			t.Fatal("external identity leaked")
		}
		switch mode {
		case "explicit":
			if next.Blocks[0].Owner != "Bob" || next.Blocks[0].Remark != "keep" || !next.Blocks[0].Disabled {
				t.Fatal(next.Blocks)
			}
		case "replace":
			if next.Blocks[0].Owner != "Bob" || next.Blocks[0].Remark != "" || next.Blocks[0].Disabled {
				t.Fatal(next.Blocks)
			}
		default:
			if next.Blocks[0] != s.Blocks[0] {
				t.Fatal("default overwrite", next.Blocks)
			}
		}
		if _, later, err := blockPlan(s, q, 105); err != nil || later.Token != p.Token {
			t.Fatal("unstable preview token", err)
		}
	}
	q.Import = blockImportRows(`{"name":"abc.test","remark":"","disabled":false}`)
	q.Import.Mode = "explicit"
	next, p, err = blockPlan(s, q, 100)
	if err != nil || p.Blocked || next.Blocks[0].Remark != "" || next.Blocks[0].Disabled {
		t.Fatal(next, p, err)
	}
}

func TestBlockOfflineSourceAndBatchUndo(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	commit := func(q blockCommand) {
		t.Helper()
		old := *db.State.Load()
		q.Actor, q.Expected = "alice", old.Revision
		next, p, err := blockPlan(old, q, 100)
		if err != nil || p.Blocked || p.Changed == 0 {
			t.Fatalf("%s: %v %+v", q.ID, err, p)
		}
		c := store.Command{ID: q.ID, Actor: q.Actor, Time: 100, Expected: q.Expected, State: next, BlockAction: q.Action, TrackRecordHistory: true}
		if err = db.CheckCapacity(c); err != nil {
			t.Fatal(err)
		}
		if r := db.ApplyCommand(c); r.Error != "" {
			t.Fatal(r)
		}
	}
	first := blockImportRows(`{"name":"a.test","disabled":true}`, `{"name":"b.test"}`, `{"name":"c.test"}`)
	first.Source = "CERT Polska"
	commit(blockCommand{ID: "initial", Action: "import", Import: first})
	second := blockImportRows(`{"name":"b.test"}`)
	second.Source = "企业内部"
	commit(blockCommand{ID: "other", Action: "import", Import: second})
	third := blockImportRows(`{"name":"a.test","disabled":false}`, `{"name":"d.test"}`)
	third.Mode, third.Source, third.Removed = "explicit", "CERT Polska", "delete"
	commit(blockCommand{ID: "update", Action: "update_source", Import: third})
	s := db.State.Load()
	if !s.Blocks[0].Disabled || s.Blocks[1].Source != "企业内部" || s.Blocks[1].OtherSources != "" || len(s.BlockRecycleBin) != 1 || s.BlockRecycleBin[0].Rule.Name != "c.test." {
		t.Fatal(s)
	}
	saved := model.Hash(*s)
	if err = db.Reload(); err != nil || model.Hash(*db.State.Load()) != saved {
		t.Fatal("batch persistence", err)
	}
	backup := model.Backup{Format: "hmengine-dns/1", State: *db.State.Load(), SHA256: saved}
	if err = backup.Validate(); err != nil {
		t.Fatal("backup validation", err)
	}
	commit(blockCommand{ID: "disable", Action: "batch_disable", Target: "update"})
	commit(blockCommand{ID: "enable", Action: "batch_enable", Target: "update"})
	commit(blockCommand{ID: "undo", Action: "batch_undo", Target: "update"})
	s = db.State.Load()
	if !slices.Equal(s.Blocks[1].SourceNames(), []string{"CERT Polska", "企业内部"}) || s.Blocks[2].Name != "c.test." || s.BlockRecycleBin[0].Rule.Name != "d.test." || s.BlockBatches[2].UndoneAt == 0 {
		t.Fatal(s)
	}
	// 同秒人工修改再改回，仍然需要提示冲突。
	commit(blockCommand{ID: "enable-new", Action: "enable", IDs: []string{s.Blocks[0].ID}})
	commit(blockCommand{ID: "disable-new", Action: "disable", IDs: []string{s.Blocks[0].ID}})
	s = db.State.Load()
	undo := blockCommand{ID: "undo-again", Action: "batch_undo", Target: "initial", Actor: "alice", Expected: s.Revision}
	if _, p, err := blockPlan(*s, undo, 101); err != nil || !p.Blocked || len(p.Items) == 0 || p.Items[0].Kind != "conflict" {
		t.Fatal("missed later edit", p, err)
	}
	if _, p, err := blockPlan(*s, blockCommand{ID: "undo-skip", Action: "batch_undo", Target: "initial", Actor: "alice", Expected: s.Revision, Mode: "skip"}, 101); err != nil || p.Blocked || len(p.Items) == 0 || !p.Items[0].Excluded {
		t.Fatal("skip conflict", p, err)
	}
}

func TestBlockOptionsRecycleAndExpiry(t *testing.T) {
	s := model.Default()
	s.Blocks = []model.Block{{ID: "a", Name: "a.test.", Category: "其他", Source: "企业内部", ExpiresAt: 90}}
	change := func(q blockCommand) {
		t.Helper()
		q.ID, q.Actor = "job", "alice"
		next, p, err := blockPlan(s, q, 100)
		if err != nil || p.Blocked || p.Changed == 0 {
			t.Fatal(q, p, err)
		}
		s = next
	}
	change(blockCommand{Action: "category", Mode: "rename", Name: "其他", Value: "自定义"})
	change(blockCommand{Action: "source", Mode: "disable", Name: "企业内部"})
	if s.Blocks[0].Category != "自定义" || s.Blocks[0].Source != "企业内部" {
		t.Fatal(s)
	}
	if _, _, err := blockPlan(s, blockCommand{ID: "oops", Actor: "alice", Action: "save", Rule: model.Block{Name: "b.test", Source: "企业内部"}}, 100); err == nil {
		t.Fatal("disabled source accepted")
	}
	change(blockCommand{Action: "expire", IDs: []string{"a"}, ExpiresAt: 100, Days: 5})
	if s.Blocks[0].ExpiresAt != 100+5*daySeconds {
		t.Fatal(s.Blocks)
	}
	change(blockCommand{Action: "delete", IDs: []string{"a"}})
	if len(s.Blocks) != 0 || s.BlockRetention() != 30 || len(s.BlockRecycleBin) != 1 {
		t.Fatal(s)
	}
	if _, _, err := blockPlan(s, blockCommand{ID: "expired", Actor: "alice", Action: "undelete", IDs: []string{"a"}}, 100+30*daySeconds); err == nil {
		t.Fatal("expired tombstone recovered")
	}
	change(blockCommand{Action: "undelete", IDs: []string{"a"}})
	change(blockCommand{Action: "delete", IDs: []string{"a"}})
	before := model.DNSHash(s)
	change(blockCommand{Action: "retention", RetentionDays: 1})
	if purgeBlockOld(&s, 100+daySeconds) != 1 || model.DNSHash(s) != before {
		t.Fatal("recycle retention affected DNS")
	}
}

func TestBlockSourceExclusionCannotRemoveRules(t *testing.T) {
	state := model.Default()
	state.Blocks = []model.Block{
		{ID: "a", Name: "a.test.", Source: "CERT Polska", Disabled: true},
		{ID: "b", Name: "b.test.", Source: "CERT Polska"},
	}
	for _, test := range []struct {
		line  string
		known bool
	}{
		{`{"name":"A.TEST","error":"格式错误"}`, true},
		{`{"name":"a.test","disabled":"false"}`, true},
		{`{"name":"a.test","disabled":false}`, true},
		{`{"name":"a.test","action":"unknown"}`, true},
		{`{"error":"无法识别"}`, false},
		{`{"name":"a.test","view":"missing"}`, false},
	} {
		f := blockImportRows(test.line, `{"name":"new.test"}`)
		f.Exclude = []int{1}
		f.Source, f.Removed = "CERT Polska", "delete"
		q := blockCommand{ID: "job", Actor: "operator", Action: "update_source", Import: f}
		next, p, err := blockPlan(state, q, 100)
		if err != nil || p.Blocked || next.Blocks[0] != state.Blocks[0] {
			t.Fatal(test, p, err)
		}
		if test.known {
			if len(next.BlockRecycleBin) != 1 || next.BlockRecycleBin[0].Rule.ID != "b" {
				t.Fatal(test, next)
			}
		} else if len(next.BlockRecycleBin) != 0 || len(p.Warnings) == 0 {
			t.Fatal("uncertain removal", next, p)
		}
	}
}

func TestBlockBackupAndReplicationRoundTrip(t *testing.T) {
	nodes := make([]*store.Store, 2)
	for i := range nodes {
		db, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err = db.InitReplica(); err != nil {
			t.Fatal(err)
		}
		db.Replication = true
		db.ReplicaLogLimit = 64
		nodes[i] = db
	}
	master, peer := nodes[0], nodes[1]
	apply := func(q blockCommand) {
		t.Helper()
		old := *master.State.Load()
		before := model.Hash(old)
		q.Actor, q.Expected = "alice", old.Revision
		next, p, err := blockPlan(old, q, 100)
		if err != nil || p.Blocked || p.Changed == 0 {
			t.Fatalf("%s: %v %+v", q.ID, err, p)
		}
		c := store.Command{ID: q.ID, Actor: q.Actor, Time: 100, Expected: q.Expected, State: next, BlockAction: q.Action, TrackRecordHistory: true}
		if err = master.CheckCapacity(c); err != nil {
			t.Fatal(err)
		}
		if r := master.ApplyCommand(c); r.Error != "" {
			t.Fatal(r)
		}
		entry, err := master.ReplicaNext(old.Revision, before)
		if err != nil || entry == nil {
			t.Fatal(err)
		}
		if err = peer.ApplyReplica(*entry); err != nil {
			t.Fatal(err)
		}
		if model.Hash(*master.State.Load()) != model.Hash(*peer.State.Load()) {
			t.Fatal("replica mismatch")
		}
	}
	apply(blockCommand{ID: "new-option", Action: "source", Mode: "add", Value: "外部名单"})
	f := blockImportRows(`{"name":"**.example.test","category":"企业访问限制","owner":"A"}`, `{"name":"allow.example.test","action":"allow","expires_at":200}`)
	f.Source = "外部名单"
	apply(blockCommand{ID: "batch", Action: "import", Import: f})
	apply(blockCommand{ID: "retention", Action: "retention", RetentionDays: 90})
	apply(blockCommand{ID: "delete", Action: "delete", IDs: []string{master.State.Load().Blocks[0].ID}})
	original := *master.State.Load()
	data, err := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: original, SHA256: model.Hash(original)})
	if err != nil {
		t.Fatal(err)
	}
	var backup model.Backup
	if err = json.Unmarshal(data, &backup); err != nil {
		t.Fatal(err)
	}
	if err = backup.Validate(); err != nil {
		t.Fatal(err)
	}
	apply(blockCommand{ID: "purge", Action: "batch_purge", Target: "batch"})
	apply(blockCommand{ID: "restore", Action: "undelete", IDs: []string{original.BlockRecycleBin[0].Rule.ID}})
	if r := master.ApplyCommand(store.Command{ID: "rollback", Actor: "alice", Expected: master.State.Load().Revision, Time: 500, State: backup.State, Restore: true}); r.Error != "" {
		t.Fatal(r)
	}
	snapshot, err := master.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	if err = peer.InstallReplica(snapshot, nil); err != nil {
		t.Fatal(err)
	}
	for _, db := range nodes {
		if err = db.Reload(); err != nil {
			t.Fatal(err)
		}
		got := *db.State.Load()
		got.Revision, got.DNSRevision = original.Revision, original.DNSRevision
		if model.Hash(got) != model.Hash(original) {
			t.Fatal("restored metadata mismatch", got)
		}
	}
}

func TestBlockBatchManualChangeAfterToggle(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	commit := func(q blockCommand) {
		t.Helper()
		old := *db.State.Load()
		q.Actor, q.Expected = "alice", old.Revision
		next, p, err := blockPlan(old, q, 100)
		if err != nil || p.Blocked || p.Changed == 0 {
			t.Fatal(err, p)
		}
		if r := db.ApplyCommand(store.Command{ID: q.ID, Actor: q.Actor, Time: 100, Expected: q.Expected, State: next, BlockAction: q.Action, TrackRecordHistory: true}); r.Error != "" {
			t.Fatal(r)
		}
	}
	commit(blockCommand{ID: "batch", Action: "import", Import: blockImportRows(`{"name":"a.test"}`, `{"name":"b.test"}`)})
	commit(blockCommand{ID: "toggle", Action: "batch_disable", Target: "batch"})
	protected := db.State.Load().Blocks[0].ID
	commit(blockCommand{ID: "manual-enable", Action: "enable", IDs: []string{protected}})
	commit(blockCommand{ID: "manual-disable", Action: "disable", IDs: []string{protected}})
	current := *db.State.Load()
	for _, verb := range []string{"batch_enable", "batch_disable", "batch_undo"} {
		q := blockCommand{ID: "attempt", Action: verb, Actor: "alice", Expected: current.Revision, Target: "batch"}
		next, p, err := blockPlan(current, q, 101)
		if err != nil || !p.Blocked || len(p.Items) != 1 || p.Items[0].Before.ID != protected || model.Hash(next) != model.Hash(current) {
			t.Fatal(verb, p, err)
		}
	}
	commit(blockCommand{ID: "skip", Action: "batch_undo", Target: "batch", Mode: "skip"})
	final := db.State.Load()
	if len(final.Blocks) != 1 || final.Blocks[0] != current.Blocks[0] || len(final.BlockRecycleBin) != 1 || final.BlockRecycleBin[0].Rule.ID != current.Blocks[1].ID {
		t.Fatal("manual edit was not protected", final)
	}
}
