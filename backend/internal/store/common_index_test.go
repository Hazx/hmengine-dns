// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hmengine-dns/backend/internal/model"
	"io"
	"path/filepath"
	"slices"
	"testing"
)

func TestCommonHistoryMigrationAndPagination(t *testing.T) {
	dir := t.TempDir()
	// 模拟已有普通记录索引的库，保留两库重叠的第 51 个操作。
	db, err := OpenDB(filepath.Join(dir, "business.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	audit, err := OpenDB(filepath.Join(dir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	if _, err = db.Exec("CREATE TABLE outbox(id TEXT PRIMARY KEY,data BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err = audit.Exec("CREATE TABLE events(id TEXT PRIMARY KEY,time INTEGER NOT NULL,data BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	for _, conn := range []*sql.DB{db, audit} {
		if _, err = conn.Exec("CREATE TABLE record_events(event_id TEXT NOT NULL,record_id TEXT NOT NULL,time INTEGER NOT NULL,revision INTEGER NOT NULL,PRIMARY KEY(event_id,record_id)) WITHOUT ROWID"); err != nil {
			t.Fatal(err)
		}
	}
	before := model.Record{ID: "host", Name: "site.example.", Type: "A", Value: "192.0.2.2", CommonRecordID: "a"}
	after := before
	after.CommonRecordID = "b"
	for i := 1; i <= 53; i++ {
		ev := Event{ID: fmt.Sprintf("op-%d", i), Revision: uint64(i), Actor: "admin", Time: 100, Action: "common.merge", CommonTarget: "target", Changes: []model.Change{
			{Kind: "record", Before: before}, {Kind: "record", After: after},
			{Kind: "common_record", Before: model.CommonRecord{ID: "a", Name: "previous"}, After: model.CommonRecord{ID: "a", Name: "next"}},
		}}
		raw, _ := json.Marshal(ev)
		if i <= 51 {
			if _, err = audit.Exec("INSERT INTO events(id,time,data) VALUES (?,?,?)", ev.ID, ev.Time, raw); err != nil {
				t.Fatal(err)
			}
		}
		if i >= 51 {
			if _, err = db.Exec("INSERT INTO outbox(id,data) VALUES (?,?)", ev.ID, raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	db.Close()
	audit.Close()
	s := openRecordStore(t, dir)
	check := func() {
		t.Helper()
		for _, id := range []string{"a", "b", "target"} {
			for page, n := range []int{26, 26, 3, 0} {
				history, err := s.CommonHistory(context.Background(), id, page+1)
				if err != nil || len(history) != n {
					t.Fatal(id, page, n, len(history), err)
				}
				for i, entry := range history {
					if entry.Revision != uint64(53-page*25-i) {
						t.Fatal("分页错误", entry)
					}
					if id == "a" && (entry.Removed != 1 || entry.Before == nil || entry.After == nil) || id == "b" && entry.Added != 1 {
						t.Fatal(id, entry)
					}
				}
			}
		}
	}
	check()
	if err = s.Drain(); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err = s.Audi.Exec("DELETE FROM events WHERE id='op-1'"); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEvent(Event{ID: "op-2", Time: 120, Actor: "other", Action: "pause", Result: "success"}); err == nil {
		t.Fatal("节点操作不得覆盖业务审计")
	}
	// 用旧库 SQL 模拟内容更改，继续覆盖更新触发器的索引回收路径。
	replacement, _ := json.Marshal(Event{ID: "op-2", Time: 120, Actor: "other"})
	if _, err = s.Audi.Exec("UPDATE events SET data=? WHERE id=?", replacement, "op-2"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.Audi.QueryRow("SELECT count(*) FROM common_events WHERE record_id='a'").Scan(&count); err != nil || count != 51 {
		t.Fatal(count, err)
	}
	if err = s.DB.QueryRow("SELECT count(*) FROM common_events").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestCommonHistoryComparisonAndGaps(t *testing.T) {
	st := openRecordStore(t, t.TempDir())
	commit := func(id string, v model.State) {
		t.Helper()
		r := st.ApplyCommand(Command{ID: id, Actor: "admin", Expected: v.Revision, Time: 101, State: v, TrackRecordHistory: true})
		if r.Error != "" {
			t.Fatal(r)
		}
	}
	current := func() model.State {
		v := *st.State.Load()
		v.CommonRecords = slices.Clone(v.CommonRecords)
		v.Records = slices.Clone(v.Records)
		return v
	}
	s := current()
	s.CommonRecords = []model.CommonRecord{{ID: "a", Type: "A", Value: "192.0.2.1"}, {ID: "b", Type: "A", Value: "192.0.2.2"}}
	s.Records = []model.Record{
		{ID: "first", Name: "first.example.", Type: "A", TTL: 60, CommonRecordID: "a"},
		{ID: "second", Name: "other.example.", Type: "A", TTL: 60, CommonRecordID: "a"},
		{ID: "third", Name: "third.example.", Type: "A", TTL: 60, CommonRecordID: "b"},
	}
	commit("create", s)
	s = current()
	s.CommonRecords[0].Value = "192.0.2.3"
	commit("edit", s)
	if err := st.Drain(); err != nil {
		t.Fatal(err)
	}
	s = current()
	s.Records[1].CommonRecordID = "b"
	s.Records[2].CommonRecordID = "a"
	commit("move", s)
	s = current()
	s.RetentionDays = 14
	commit("unrelated", s)
	check := func(before bool, expected string) {
		t.Helper()
		d, err := st.CommonHistoryDetail(context.Background(), "a", "edit", current(), before)
		if err != nil || !d.Complete || len(d.Changes) != 2 || len(d.Added) != 1 || len(d.Removed) != 1 || len(d.Both) != 1 ||
			d.Added[0].ID != "third" || d.Removed[0].ID != "second" || d.Both[0].ID != "first" || d.Both[0].Value != expected {
			t.Fatalf("%+v %v", d, err)
		}
	}
	check(true, "192.0.2.1")
	check(false, "192.0.2.3")
	if err := st.Drain(); err != nil {
		t.Fatal(err)
	}
	check(false, "192.0.2.3")
	d, err := st.CommonHistoryDetail(context.Background(), "a", "move", current(), true)
	if err != nil || len(d.Changes) != 2 || d.Changes[0].Before.CommonRecordID != "a" || d.Changes[0].After.CommonRecordID != "b" {
		t.Fatal(d, err)
	}
	if _, err = st.CommonHistoryDetail(context.Background(), "a", "unrelated", current(), false); err == nil {
		t.Fatal("不可查询无关事件")
	}
	if _, err = st.Audi.Exec("DELETE FROM events WHERE id='move'"); err != nil {
		t.Fatal(err)
	}
	d, err = st.CommonHistoryDetail(context.Background(), "a", "edit", current(), false)
	if err != nil || d.Complete || len(d.Changes) != 2 || len(d.Both)+len(d.Removed)+len(d.Added) != 0 {
		t.Fatal("审计缺口不应推断完整关联集", d, err)
	}
}

func TestCommonRecyclePersistence(t *testing.T) {
	dir := t.TempDir()
	master := openRecordStore(t, dir)
	standby := openRecordStore(t, t.TempDir())
	for _, s := range []*Store{master, standby} {
		if err := s.InitReplica(); err != nil {
			t.Fatal(err)
		}
		s.Replication = true
	}
	commit := func(id string, s model.State, omitted bool) {
		t.Helper()
		hash := model.Hash(*master.State.Load())
		cmd := Command{ID: id, Actor: "alice", Time: 100 + int64(s.Revision), Expected: s.Revision, State: s, TrackRecordHistory: true, RecycleOmitted: omitted}
		if err := master.CheckCapacity(cmd); err != nil {
			t.Fatal(err)
		}
		if r := master.ApplyCommand(cmd); r.Error != "" {
			t.Fatal(r.Error)
		}
		e, err := master.ReplicaNext(s.Revision, hash)
		if err != nil || e == nil {
			t.Fatal(err)
		}
		if err = standby.ApplyReplica(*e); err != nil {
			t.Fatal(err)
		}
	}
	s := *master.State.Load()
	s.CommonRecords = []model.CommonRecord{{ID: "entry", Type: "A", Value: "192.0.2.1", Owner: "alice", Disabled: true}}
	s.CommonRetentionDays = 15
	commit("create", s, false)
	s = *master.State.Load()
	rec := s.CommonRecords[0]
	rev := s.DNSRevision
	s.CommonRecords = nil
	commit("delete", s, true)
	master.Close()
	master = openRecordStore(t, dir)
	snap, err := master.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	raft := openRecordStore(t, t.TempDir())
	if err = raft.Restore(io.NopCloser(bytes.NewReader(snap.(snapshot)))); err != nil {
		t.Fatal(err)
	}
	cp, err := master.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	remote := openRecordStore(t, t.TempDir())
	if err = remote.InitReplica(); err != nil {
		t.Fatal(err)
	}
	if err = remote.InstallReplica(cp, nil); err != nil {
		t.Fatal(err)
	}
	for _, node := range []*Store{master, standby, raft, remote} {
		state := node.State.Load()
		if state.CommonRetention() != 15 || len(state.CommonRecycleBin) != 1 || state.CommonRecycleBin[0].Record != rec || state.DNSRevision != rev {
			t.Fatal("恢复元信息丢失", state)
		}
		full := model.Backup{Format: "hmengine-dns/1", State: *state, SHA256: model.Hash(*state)}
		if err = full.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	s = *master.State.Load()
	s.CommonRecycleBin = nil
	s.CommonRecords = []model.CommonRecord{rec}
	s.CommonRecords[0].CreatedBy = "spoof"
	result := master.ApplyCommand(Command{ID: "recover", Time: 177, Actor: "bob", State: s, Expected: s.Revision, TrackRecordHistory: true, CommonAction: "recycle_restore"})
	got := master.State.Load().CommonRecords[0]
	if result.Error != "" || got.CreatedBy != "alice" || got.CreatedAt != 100 || got.UpdatedAt != 177 || !got.Disabled || master.State.Load().DNSRevision != rev {
		t.Fatal(result, got)
	}
}
