// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"hmengine-dns/backend/internal/model"
)

func openRecordStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestRecordHistoryIndexMigrationAndPagination(t *testing.T) {
	dir := t.TempDir()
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
	before := model.Record{ID: "same", Name: "old.example.", Type: "A", Value: "192.0.2.1"}
	after := before
	after.Name = "new.example."
	for i := 1; i <= 53; i++ {
		// 旧版重命名跨两条变更，另有重名非域名对象，操作 51 在两库重叠。
		ev := Event{ID: fmt.Sprintf("op-%02d", i), Actor: "admin", Time: 100, Revision: uint64(i), Changes: []model.Change{
			{Kind: "record", Before: before}, {Kind: "record", After: after}, {Kind: "common_record", After: model.CommonRecord{ID: "common-only"}},
		}}
		raw, _ := json.Marshal(ev)
		if i <= 51 {
			if _, err = audit.Exec("INSERT INTO events(id,time,data) VALUES(?,?,?)", ev.ID, ev.Time, raw); err != nil {
				t.Fatal(err)
			}
		}
		if i >= 51 {
			if _, err = db.Exec("INSERT INTO outbox(id,data) VALUES(?,?)", ev.ID, raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	db.Close()
	audit.Close()
	s := openRecordStore(t, dir)
	check := func() {
		for page, want := range []int{26, 26, 3, 0} {
			versions, e := s.RecordHistory(context.Background(), "same", page+1)
			if e != nil || len(versions) != want {
				t.Fatalf("page=%d, rows=%d, err=%v", page+1, len(versions), e)
			}
			for i, v := range versions {
				if v.Revision != uint64(53-page*25-i) || v.Before == nil || *v.Before != before || v.After == nil || *v.After != after {
					t.Fatalf("历史分页或改名合并错误 %+v", v)
				}
			}
		}
	}
	check()
	if err = s.Drain(); err != nil {
		t.Fatal(err)
	}
	check()
	var count int
	if err = s.DB.QueryRow("SELECT count(*) FROM record_events").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err = s.Audi.Exec("DELETE FROM events WHERE id='op-01'"); err != nil {
		t.Fatal(err)
	}
	if err = s.Audi.QueryRow("SELECT count(*) FROM record_events").Scan(&count); err != nil || count != 52 {
		t.Fatal(count, err)
	}
	if err = s.FinishEvent(Event{ID: "op-02", Time: 120, Actor: "other", Action: "pause", Result: "success"}); err == nil {
		t.Fatal("节点操作不得覆盖业务审计")
	}
	// 用旧库 SQL 模拟内容更改，继续覆盖更新触发器的索引回收路径。
	replacement, _ := json.Marshal(Event{ID: "op-02", Time: 120, Actor: "other"})
	if _, err = s.Audi.Exec("UPDATE events SET data=? WHERE id=?", replacement, "op-02"); err != nil {
		t.Fatal(err)
	}
	if err = s.Audi.QueryRow("SELECT count(*) FROM record_events").Scan(&count); err != nil || count != 51 {
		t.Fatal(count, err)
	}
	versions, err := s.RecordHistory(context.Background(), "common-only", 1)
	if err != nil || len(versions) != 0 {
		t.Fatal(versions, err)
	}
}

func TestRecordReceiptAndRecycleReplication(t *testing.T) {
	dir := t.TempDir()
	master := openRecordStore(t, dir)
	standby := openRecordStore(t, t.TempDir())
	for _, s := range []*Store{master, standby} {
		if err := s.InitReplica(); err != nil {
			t.Fatal(err)
		}
		s.Replication = true
	}
	apply := func(id string, next model.State) Command {
		t.Helper()
		cmd := Command{ID: id, Actor: "admin", RecordFingerprint: model.Hash(id), Expected: next.Revision, Time: 100 + int64(next.Revision), TrackRecordHistory: true, State: next}
		if err := master.CheckCapacity(cmd); err != nil {
			t.Fatal(err)
		}
		if res := master.ApplyCommand(cmd); res.Error != "" {
			t.Fatal(res)
		}
		entry, e := master.ReplicaNext(cmd.Expected, model.Hash(*standby.State.Load()))
		if e != nil || entry == nil {
			t.Fatalf("复制日志缺失 %v", e)
		}
		if err := standby.ApplyReplica(*entry); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	st := *master.State.Load()
	st.Records = []model.Record{{ID: "r1", Type: "A", Name: "one.example.", Value: "192.0.2.10", TTL: 60}}
	create := apply("create", st)
	st = *master.State.Load()
	r := st.Records[0]
	st.RecycleBin = []model.DeletedRecord{{Record: r, DeletedAt: 101, DeletedBy: "admin"}}
	st.Records = nil
	remove := apply("remove", st)
	st = *master.State.Load()
	rev := st.DNSRevision
	st.RetentionDays = 14
	apply("retention", st)
	if standby.State.Load().DNSRevision != rev {
		t.Fatal("保留期改变解析版本")
	}
	master.Close()
	master = openRecordStore(t, dir)
	raftState, err := master.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	restored := openRecordStore(t, t.TempDir())
	if err = restored.Restore(io.NopCloser(bytes.NewReader(raftState.(snapshot)))); err != nil {
		t.Fatal(err)
	}
	data, err := master.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	peer := openRecordStore(t, t.TempDir())
	if err = peer.InitReplica(); err != nil {
		t.Fatal(err)
	}
	if err = peer.InstallReplica(data, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{master, standby, restored, peer} {
		state := s.State.Load()
		if len(state.RecycleBin) != 1 || state.RecycleBin[0].Record != r || state.RetentionDays != 14 {
			t.Fatal("回收站或配置不一致")
		}
		if res := s.ApplyCommand(create); res.Error != "" || res.Revision != 1 || s.State.Load().Revision != 3 {
			t.Fatal("重复提交改变版本", res)
		}
		result, e := s.RecordResult(remove.ID, remove.Actor, remove.RecordFingerprint)
		if e != nil || result == nil || result.Revision != 2 || result.Error != "" {
			t.Fatal(result, e)
		}
		for _, trial := range []struct{ actor, fingerprint string }{{"other", remove.RecordFingerprint}, {"admin", create.RecordFingerprint}} {
			result, e := s.RecordResult(remove.ID, trial.actor, trial.fingerprint)
			if e != nil || result == nil || result.Error == "" || result.Revision != 0 {
				t.Fatal("错误回执匹配", result, e)
			}
		}
		if missing, e := s.RecordResult("missing", "admin", model.Hash("missing")); e != nil || missing != nil {
			t.Fatal(missing, e)
		}
		if err = s.Drain(); err != nil {
			t.Fatal(err)
		}
		rows, e := s.RecordHistory(context.Background(), "r1", 1)
		if e != nil || len(rows) != 2 || rows[0].Before == nil || rows[0].After != nil {
			t.Fatal(e, rows)
		}
	}
	next := *restored.State.Load()
	next.RecycleBin = nil
	next.Records = []model.Record{r}
	next.Records[0].CreatedBy = "forged"
	if res := restored.ApplyCommand(Command{ID: "recover", Actor: "another", Expected: 3, State: next, Time: 120, TrackRecordHistory: true}); res.Error != "" {
		t.Fatal(res)
	}
	got := restored.State.Load().Records[0]
	if got.CreatedBy != "admin" || got.CreatedAt != 100 || got.UpdatedAt != 120 {
		t.Fatalf("恢复未保留原创建信息 %+v", got)
	}
	next = *peer.State.Load()
	next.RecycleBin = nil
	if res := peer.ApplyCommand(Command{ID: "purge", Actor: "admin", Expected: 3, State: next, Time: 130, TrackRecordHistory: true}); res.Error != "" || peer.State.Load().DNSRevision != rev {
		t.Fatal("清理改变解析版本", res)
	}
}

func TestCapacityIncludesMetadataAndReplicaAudit(t *testing.T) {
	s := openRecordStore(t, t.TempDir())
	if err := s.InitReplica(); err != nil {
		t.Fatal(err)
	}
	data := *s.State.Load()
	// 转义后的备注可模拟大批量变更，输入字段均在单条长度限制内。
	for i := 0; i < 380; i++ {
		data.Records = append(data.Records, model.Record{ID: fmt.Sprint(i), Name: fmt.Sprintf("app%d.example.", i), Type: "A", TTL: 30, Value: "192.0.2.1", Remark: strings.Repeat("<", 4096)})
	}
	cmd := Command{ID: "large", Actor: "admin", Time: 1760000000, TrackRecordHistory: true, State: data}
	cmd.State.Records = cmd.State.Records[:180]
	if e := s.CheckCapacity(cmd); e != nil {
		t.Fatalf("单节点的完整备份应可容纳 %v", e)
	}
	s.Replication = true
	if e := s.CheckCapacity(cmd); !errors.Is(e, errReplicaTooLarge) {
		t.Fatalf("应计入审计字节 %v", e)
	}
	if res := s.ApplyCommand(cmd); !strings.Contains(res.Error, "复制") {
		t.Fatal(res)
	}
	s.Replication = false
	cmd.State.Records = data.Records
	for {
		raw, _ := json.Marshal(cmd.State)
		extra := len(raw) - ((8 << 20) - 1024 - 2048)
		if extra < 0 {
			break
		}
		j := len(cmd.State.Records) - 1
		if extra > len(cmd.State.Records[j].Remark)*6 {
			cmd.State.Records = cmd.State.Records[:j]
		} else {
			cmd.State.Records[j].Remark = cmd.State.Records[j].Remark[(extra+5)/6:]
			break
		}
	}
	raw, _ := json.Marshal(cmd.State)
	if len(raw) > (8<<20)-1024 {
		t.Fatal("裸状态不应超限")
	}
	if err := s.CheckCapacity(cmd); err == nil || !strings.Contains(err.Error(), "备份") {
		t.Fatalf("补齐元数据后应超限 %v", err)
	}
	if cmd.State.Records[0].CreatedBy != "" {
		t.Fatal("预览改写了输入")
	}
	if res := s.ApplyCommand(cmd); !strings.Contains(res.Error, "备份") {
		t.Fatal(res)
	}
	if n, err := s.Pending(); err != nil || n != 0 || s.State.Load().Revision != 0 || !s.Healthy.Load() {
		t.Fatal("容量不足时产生部分写入或影响节点健康", err, n)
	}
}
