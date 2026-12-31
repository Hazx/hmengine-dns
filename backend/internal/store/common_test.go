// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"testing"

	"hmengine-dns/backend/internal/model"
)

func TestCommonAtomicChangesAndRestore(t *testing.T) {
	dir := t.TempDir()
	initial := model.Default()
	raw, _ := json.Marshal(initial)
	if bytes.Contains(raw, []byte("common_record")) {
		t.Fatal("empty list changed existing state")
	}
	legacyStoreFiles(t, dir, initial)
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	next := func() model.State {
		v := *s.State.Load()
		v.CommonRecords = slices.Clone(v.CommonRecords)
		v.Records = slices.Clone(v.Records)
		return v
	}
	write := func(id string, st model.State, ok bool) {
		t.Helper()
		hash := model.Hash(*s.State.Load())
		result := s.ApplyCommand(Command{ID: id, Actor: "admin", Time: 100 + int64(st.Revision), Expected: st.Revision, TrackRecordHistory: true, State: st})
		if (result.Error == "") != ok {
			t.Fatalf("%s: %+v", id, result)
		}
		if !ok {
			if err := s.Reload(); err != nil || model.Hash(*s.State.Load()) != hash {
				t.Fatal("partial update", id, err)
			}
		}
	}
	st := next()
	st.CommonRecords = []model.CommonRecord{
		{ID: "one", Type: "A", Value: "192.0.2.1", Project: "项目A", CreatedBy: "spoof"},
		{ID: "two", Type: "A", Value: "192.0.2.1", Project: "项目B"}}
	write("common", st, true)
	st = next()
	if st.DNSRevision != initial.DNSRevision || st.CommonRecords[0].CreatedBy != "admin" {
		t.Fatal(st)
	}
	st.Records = []model.Record{
		{ID: "r1", Name: "app.test.", Type: "A", Value: "stale", CommonRecordID: "one", TTL: 30, Owner: "a"},
		{ID: "r2", Name: "other.test.", Type: "A", CommonRecordID: "one", TTL: 300, Disabled: true},
		{ID: "r3", Name: "app.test.", Type: "A", Value: "192.0.2.3", TTL: 30},
		{ID: "r4", Name: "independent.test.", Type: "A", CommonRecordID: "two", TTL: 300}}
	write("bind", st, true)
	st = next()
	if st.Records[0].Value != "192.0.2.1" || st.Records[1].Value != st.Records[0].Value || st.Records[0].Owner != "a" {
		t.Fatal(st)
	}
	version := st.DNSRevision
	st.CommonRecords[0].Disabled = true
	st.CommonRecords[0].Owner = "新负责人"
	write("disable", st, true)
	st = next()
	if st.DNSRevision != version {
		t.Fatal("metadata changed DNS version")
	}
	st.Records[3].CommonRecordID = "one"
	write("disable-new", st, false)
	st = next()
	st.CommonRecords[0].Type = "AAAA"
	st.CommonRecords[0].Value = "2001:db8::1"
	write("bad-type", st, false)
	st = next()
	st.CommonRecords = st.CommonRecords[1:]
	write("bad-delete", st, false)
	st = next()
	st.CommonRecords[0].Value = "192.0.2.3"
	write("conflict", st, false)
	st = next()
	st.CommonRecords[0].Value = "192.0.2.5"
	write("propagate", st, true)
	if err = s.Drain(); err != nil {
		t.Fatal(err)
	}
	ev, err := s.GetEvent("propagate")
	if err != nil || ev == nil || ev.AffectedRecords != 2 || len(ev.Changes) != 3 {
		t.Fatal(ev, err)
	}
	st = next()
	if st.DNSRevision != version+1 || st.Records[0].Value != "192.0.2.5" || st.Records[1].Value != "192.0.2.5" || st.Records[3].Value != "192.0.2.1" {
		t.Fatal(st)
	}
	var stored []byte
	if err = s.DB.QueryRow("SELECT data FROM state WHERE id=1").Scan(&stored); err != nil || bytes.Contains(stored, []byte("common_records")) || bytes.Contains(stored, []byte("common_record_id")) {
		t.Fatal(err, string(stored))
	}
	var count int
	if err = s.DB.QueryRow("SELECT count(*) FROM dns_records WHERE json_extract(CAST(data AS TEXT),'$.common_record_id') IS NOT NULL").Scan(&count); err != nil || count != 3 {
		t.Fatal("常用记录关联未分表保存", err, count)
	}
	if err = s.DB.QueryRow("SELECT count(*) FROM common_records").Scan(&count); err != nil || count != 2 {
		t.Fatal(err, count)
	}
	s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if model.Hash(*s.State.Load()) != model.Hash(st) {
		t.Fatal("restart mismatch")
	}
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	detached := next()
	detached.Records[0].CommonRecordID = ""
	detached.Records[1].CommonRecordID = ""
	write("unlink", detached, true)
	if next().DNSRevision != st.DNSRevision {
		t.Fatal("unlink invalidated cache")
	}
	detached = next()
	detached.CommonRecords = detached.CommonRecords[1:]
	write("delete", detached, true)
	if err = s.Restore(io.NopCloser(bytes.NewReader(snap.(snapshot)))); err != nil {
		t.Fatal(err)
	}
	if err = s.Reload(); err != nil || model.Hash(*s.State.Load()) != model.Hash(st) {
		t.Fatal("snapshot mismatch", err)
	}
	b := model.Backup{State: st, SHA256: model.Hash(st), Format: "hmengine-dns/1"}
	if err = b.Validate(); err != nil {
		t.Fatal(err)
	}
	if result := s.ApplyCommand(Command{ID: "old", Expected: st.Revision, Actor: "test", Restore: true, State: initial}); result.Error != "" {
		t.Fatal(result)
	}
	if result := s.ApplyCommand(Command{ID: "restore", Expected: next().Revision, Actor: "test", Restore: true, State: b.State}); result.Error != "" {
		t.Fatal(result)
	}
	if err = s.Reload(); err != nil || !slices.Equal(next().CommonRecords, st.CommonRecords) || !slices.Equal(next().Records, st.Records) {
		t.Fatal("backup mismatch", err)
	}
}
