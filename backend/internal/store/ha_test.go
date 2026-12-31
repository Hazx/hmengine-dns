// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
)

type recoverySink struct {
	bytes.Buffer
	canceled, closed bool
}

func (s *recoverySink) ID() string    { return "shard" }
func (s *recoverySink) Close() error  { s.closed = true; return nil }
func (s *recoverySink) Cancel() error { s.canceled = true; return nil }

func raftStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.BeginRaft(); err != nil {
		t.Fatal(err)
	}
	return s
}
func checkpoint(t *testing.T, s *Store) []byte {
	t.Helper()
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Release()
	sink := new(recoverySink)
	if err = snap.Persist(sink); err != nil || !sink.closed || sink.canceled {
		t.Fatal(err, sink.closed, sink.canceled)
	}
	return sink.Bytes()
}
func sampleChange(s *Store, seq int) Command {
	old := *s.State.Load()
	old.Records = append([]model.Record(nil), old.Records...)
	old.Records = append(old.Records, model.Record{ID: fmt.Sprintf("r-%d", seq), Name: fmt.Sprintf("app-%d.test.", seq), Type: "A", Value: "192.0.2.10", TTL: 45})
	return Command{ID: fmt.Sprintf("op-%d", seq), Actor: "user", Expected: old.Revision, RequestHash: model.Hash(seq), State: old, Time: 100 + int64(seq), TrackRecordHistory: true}
}
func frames(t *testing.T, s *Store, c Command, index uint64, modern bool) []*raft.Log {
	t.Helper()
	data, err := s.RaftCommands(c, modern)
	if err != nil {
		t.Fatal(err)
	}
	var out []*raft.Log
	for i, b := range data {
		out = append(out, &raft.Log{Index: index + uint64(i), Term: 4, Type: raft.LogCommand, Data: b})
	}
	return out
}
func applyFrames(t *testing.T, s *Store, entries []*raft.Log, revision uint64) {
	t.Helper()
	for _, entry := range entries {
		r := s.Apply(entry).(Result)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
	}
	if s.State.Load().Revision != revision {
		t.Fatalf("取得 %d，期待 %d", s.State.Load().Revision, revision)
	}
}
func TestCommittedWatermarkAndRestart(t *testing.T) {
	dir := t.TempDir()
	s := raftStore(t, dir)
	old := frames(t, s, sampleChange(s, 1), 3, false)
	applyFrames(t, s, old, 1)
	snap := checkpoint(t, s)
	newer := frames(t, s, sampleChange(s, 2), 5, true)
	applyFrames(t, s, newer, 2)
	pos := s.Applied()
	if pos.Index != 5 || pos.Term != 4 || pos.Revision != 2 || pos.Digest != model.Hash(*s.State.Load()) {
		t.Fatal(pos)
	}
	s.Close()
	other := raftStore(t, dir)
	if err := other.Restore(io.NopCloser(bytes.NewReader(snap))); err != nil {
		t.Fatal(err)
	}
	if other.Applied() != pos || other.State.Load().Revision != 2 {
		t.Fatal("旧快照回退了已提交状态")
	}
	if _, err := other.Snapshot(); !errors.Is(err, raft.ErrNothingNewToSnapshot) {
		t.Fatal("允许重放期间制作快照")
	}
	applyFrames(t, other, old, 2)
	applyFrames(t, other, newer, 2)
	if other.SnapshotStatus()["replaying"] != false {
		t.Fatal("未追到实际应用水位")
	}
	if _, ok, e := other.OperationReceipt("op-2", "user"); e != nil || !ok || !other.MatchRequest("op-2", model.Hash(2)) {
		t.Fatal("未保留业务操作回执")
	}
	if _, ok, _ := other.OperationReceipt("op-2", "wrong"); ok || other.MatchRequest("op-2", model.Hash(3)) {
		t.Fatal("不匹配的回执")
	}
	modern := checkpoint(t, other)
	later := raftStore(t, t.TempDir())
	if err := later.Restore(io.NopCloser(bytes.NewReader(modern))); err != nil {
		t.Fatal(err)
	}
	if later.Applied() != pos || other.ReceiptDigest() != later.ReceiptDigest() {
		t.Fatal("快照恢复丢失水位或操作依据")
	}
	count, _ := later.Pending()
	if count != 2 {
		t.Fatal(count)
	}
}
func TestGuardedCommitAndDelta(t *testing.T) {
	s, peer := openRecordStore(t, t.TempDir()), openRecordStore(t, t.TempDir())
	for _, db := range []*Store{s, peer} {
		if err := db.InitReplica(); err != nil {
			t.Fatal(err)
		}
		db.Replication = true
		db.ReplicaLogLimit = 2
	}
	stop := func() error { return errors.New("冻结交接") }
	if r := s.ApplyGuarded(sampleChange(s, 1), stop); !strings.Contains(r.Error, "冻结交接") || !s.Healthy.Load() || s.State.Load().Revision != 0 {
		t.Fatal(r)
	}
	for _, name := range []string{"operations", "operation_actor", "outbox", "replica_log"} {
		var n int
		if err := s.DB.QueryRow("SELECT COUNT(*) FROM " + name).Scan(&n); err != nil || n != 0 {
			t.Fatal(name, n, err)
		}
	}
	var base string
	for i := 1; i <= 3; i++ {
		c := sampleChange(s, i)
		if i == 1 {
			c.State.Records[0].Remark = strings.Repeat("r", 3000)
		}
		before := s.Digest(s.State.Load())
		if i == 2 {
			base = before
		}
		if r := s.ApplyGuarded(c, nil); r.Error != "" {
			t.Fatal(r)
		}
		full, err := s.ReplicaNext(uint64(i-1), before)
		if err != nil || full.Patch != nil || full.State.Revision != uint64(i) || full.Operation.RequestHash != "" {
			t.Fatal("旧版日志", err)
		}
		var legacy struct {
			Before, After string
			State         model.State
			Event         json.RawMessage
			Operation     struct {
				ID, Hash string
				Revision uint64
			}
		}
		wire, _ := json.Marshal(full)
		dec := json.NewDecoder(bytes.NewReader(wire))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&legacy); err != nil || legacy.State.Revision != uint64(i) {
			t.Fatal("旧版严格解码不兼容", err)
		}
		v, err := s.ReplicaNextV2(uint64(i-1), before)
		if err != nil || v == nil || v.Patch == nil || v.Revision() != uint64(i) {
			t.Fatal("增量", err)
		}
		if i > 1 && len(v.Patch.Data) > 1024 {
			t.Fatalf("未改变的记录被重复发送 %d", len(v.Patch.Data))
		}
		bad := *v
		bad.After = model.Hash("wrong")
		if err = peer.ApplyReplica(bad); err == nil || peer.State.Load().Revision != uint64(i-1) {
			t.Fatal("未拒绝错误摘要")
		}
		if err = peer.ApplyReplica(*v); err != nil {
			t.Fatal(err)
		}
		if !peer.MatchRequest(c.ID, c.RequestHash) || peer.ReceiptDigest() != s.ReceiptDigest() {
			t.Fatal("回执未同步")
		}
	}
	if hash, err := s.ReplicaHash(1); hash != base || err != nil {
		t.Fatal("日志保留边界未提供证据")
	}
	if at, err := s.ReplicaOldest(1); err != nil || at != 102 {
		t.Fatal(at, err)
	}
	if n, b, err := peer.ReplicaStats(); n != 2 || b == 0 || err != nil {
		t.Fatal(n, b, err)
	}
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	snap, err := s.ExportReplica()
	if err != nil || SnapshotReceiptDigest(snap) != s.ReceiptDigest() {
		t.Fatal("快照历史", err)
	}
	snap.State.Records[0].Remark = "conflict"
	if err = peer.InstallReplica(snap, nil); err == nil {
		t.Fatal("同版本冲突被覆盖")
	}
}
func TestChunkedReplayAtomically(t *testing.T) {
	dir := t.TempDir()
	s := raftStore(t, dir)
	c := sampleChange(s, 1)
	random := rand.New(rand.NewSource(71))
	for i := 0; i < 130; i++ {
		buf := make([]byte, 1900)
		_, _ = random.Read(buf)
		row := sampleChange(s, 10+i).State.Records[0]
		row.Remark = hex.EncodeToString(buf)
		c.State.Records = append(c.State.Records, row)
	}
	entries := frames(t, s, c, 14, true)
	if len(entries) < 2 {
		t.Fatal("大笔变更未分块")
	}
	for _, l := range entries {
		if len(l.Data) > 256<<10 {
			t.Fatal("单次日志过大")
		}
	}
	applyFrames(t, s, entries[:1], 0)
	if s.Applied().Index != 0 {
		t.Fatal("分块提前确认")
	}
	if _, err := s.Snapshot(); !errors.Is(err, raft.ErrNothingNewToSnapshot) {
		t.Fatal("分块期间快照未受保护")
	}
	s.Close()
	s = raftStore(t, dir)
	applyFrames(t, s, entries, 1)
	if s.Applied().Index != entries[len(entries)-1].Index || len(s.State.Load().Records) != len(c.State.Records) {
		t.Fatal("分块重放未原子完成")
	}
	t.Logf("records=%d chunks=%d", len(c.State.Records), len(entries))
	broken := raftStore(t, t.TempDir())
	entries[len(entries)-1].Data[frameHeader] ^= 1
	for _, l := range entries {
		broken.Apply(l)
	}
	if broken.State.Load().Revision != 0 || broken.Healthy.Load() {
		t.Fatal("损坏的分块应隔离")
	}
}
func TestSnapshotMergeAndVerification(t *testing.T) {
	a, b := raftStore(t, t.TempDir()), raftStore(t, t.TempDir())
	first := frames(t, a, sampleChange(a, 1), 2, true)
	for _, s := range []*Store{a, b} {
		applyFrames(t, s, first, 1)
	}
	applyFrames(t, a, frames(t, a, sampleChange(a, 2), 3, true), 2)
	if err := a.Drain(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Audi.Exec("DELETE FROM events WHERE id='op-1'"); err != nil {
		t.Fatal(err)
	}
	if err := b.LocalEvent(Event{ID: "local", Actor: "admin", Time: 90, Action: "pause", Result: "success"}); err != nil {
		t.Fatal(err)
	}
	raw := checkpoint(t, a)
	var old SnapshotData
	if err := json.Unmarshal(raw, &old); err != nil || len(old.Operations) != 2 || len(old.Pending) != 1 {
		t.Fatal(err, len(old.Pending))
	}
	if err := b.Restore(io.NopCloser(bytes.NewReader(raw))); err != nil {
		t.Fatal(err)
	}
	if count, _ := b.Pending(); count != 2 {
		t.Fatal("本地待转存或已归档业务事件丢失", count)
	}
	if err := b.Drain(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"op-1", "op-2", "local"} {
		if event, err := b.GetEvent(id); event == nil || err != nil {
			t.Fatal(id, err)
		}
	}
	damaged := bytes.Replace(raw, []byte("app-2"), []byte("app-x"), 1)
	if err := b.Restore(io.NopCloser(bytes.NewReader(damaged))); err == nil || b.State.Load().Records[1].Name != "app-2.test." {
		t.Fatal("损坏快照被应用")
	}
	if err := b.Restore(io.NopCloser(bytes.NewReader(append(raw, '0')))); err == nil {
		t.Fatal("尾随内容未拒绝")
	}
	sink := new(recoverySink)
	if err := persistSnapshot(bytes.NewReader(damaged), sink); err == nil || sink.closed || !sink.canceled {
		t.Fatal("损坏快照提交")
	}
	cap := limitedWriter{w: io.Discard, size: snapshotLimit}
	if _, err := cap.Write([]byte("x")); err == nil {
		t.Fatal("快照可写过上限")
	}
	f, err := b.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	applyFrames(t, b, frames(t, b, sampleChange(b, 3), 5, true), 3)
	last := new(recoverySink)
	if err = f.Persist(last); err != nil {
		t.Fatal(err)
	}
	var stable SnapshotData
	if json.Unmarshal(last.Bytes(), &stable) != nil || stable.State.Revision != 2 || len(stable.Operations) != 2 {
		t.Fatal("快照包含生成之后的业务状态")
	}
	path := f.(*snapshotFile).file
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
	f.Release()
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("临时文件未回收")
	}
}

func TestLogStoreMixedFrameReaders(t *testing.T) {
	db, err := OpenRaft(filepath.Join(t.TempDir(), "raft.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.DB.Close()
	s := raftStore(t, t.TempDir())
	logs := append(frames(t, s, sampleChange(s, 1), 1, false), frames(t, s, sampleChange(s, 1), 2, true)...)
	logs = append(logs, &raft.Log{Index: 3, Data: []byte("cfg"), Type: raft.LogConfiguration})
	logs[1].Extensions = []byte("metadata")
	logs[1].AppendedAt = time.Now()
	if err = db.StoreLogs(logs); err != nil {
		t.Fatal(err)
	}
	var got raft.Log
	for i, want := range logs {
		if err = db.GetLog(want.Index, &got); err != nil {
			t.Fatal(err)
		}
		if got.Term != want.Term || got.Index != want.Index || got.Type != want.Type || !bytes.Equal(got.Data, want.Data) || !bytes.Equal(got.Extensions, want.Extensions) || !got.AppendedAt.Equal(want.AppendedAt) {
			t.Fatal("Raft 混合日志往返不一致", i)
		}
		var raw []byte
		if err = db.DB.QueryRow("SELECT data FROM logs WHERE idx=?", want.Index).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if (i == 1) != bytes.HasPrefix(raw, []byte(nativeLogMagic)) {
			t.Fatal("日志版本选择错误")
		}
	}
	if stats, err := db.LogStats(); err != nil || stats.Entries != len(logs) || stats.Bytes != stats.LastBytes {
		t.Fatal(stats, err)
	}
	if err = readRaftLog(0, []byte(nativeLogMagic), &got); err == nil {
		t.Fatal("损坏的日志头被接受")
	}
}

func TestRecoveryPreservesConflictingReceipts(t *testing.T) {
	local, peer := openRecordStore(t, t.TempDir()), openRecordStore(t, t.TempDir())
	for i, s := range []*Store{local, peer} {
		if err := s.InitReplica(); err != nil {
			t.Fatal(err)
		}
		cmd := sampleChange(s, 1)
		cmd.State.Records[0].Value = fmt.Sprintf("192.0.2.%d", i+10)
		if result := s.ApplyCommand(cmd); result.Error != "" {
			t.Fatal(result)
		}
		if err := s.Drain(); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := peer.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	snap.State.Revision++
	snap.State.DNSRevision++
	if err = local.InstallReplica(snap, nil); err == nil || local.State.Load().Revision != 1 {
		t.Fatal("普通恢复不能忽略分叉事件")
	}
	if err = local.InstallReplicaWithRecovery(snap, nil, true); err == nil {
		t.Fatal("无交接任务仍强制恢复")
	}
	if err = local.InstallReplicaWithRecovery(snap, map[string]string{"phase": "installed"}, true); err != nil {
		t.Fatal(err)
	}
	if n, err := local.RecoveryConflictCount(); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	list, err := local.RecoveryConflicts(1)
	if err != nil || len(list) != 1 || list[0].ID != "op-1" || list[0].Source != "events" || list[0].LocalHash == list[0].RemoteHash {
		t.Fatal(list, err)
	}
	var before, after []byte
	if err = local.DB.QueryRow("SELECT local_data,remote_data FROM recovery_conflicts").Scan(&before, &after); err != nil || !bytes.Equal(after, snap.Pending[0]) {
		t.Fatal("分叉审计未留存", err)
	}
	var localAudit []byte
	if err = local.Audi.QueryRow("SELECT data FROM events WHERE id='op-1'").Scan(&localAudit); err != nil || !bytes.Equal(localAudit, before) {
		t.Fatal("原有本地审计已被覆盖", err)
	}
	saved, err := local.ExportReplica()
	if err != nil || len(saved.Pending) != 1 || !bytes.Equal(saved.Pending[0], snap.Pending[0]) {
		t.Fatal("重新生成快照时引用了另一条提交历史", err)
	}
}
func TestLegacyRaftSnapshotAndReceiptHistory(t *testing.T) {
	old := openRecordStore(t, t.TempDir())
	first := sampleChange(old, 1)
	if r := old.ApplyCommand(first); r.Error != "" {
		t.Fatal(r.Error)
	}
	legacy, err := old.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	legacy.Operations[0].Actor = ""
	legacy.Operations[0].RequestHash = ""
	oldData, _ := json.Marshal(legacy)
	current := raftStore(t, t.TempDir())
	if err = current.Restore(io.NopCloser(bytes.NewReader(oldData))); err != nil {
		t.Fatal(err)
	}
	if _, found, err := current.OperationReceipt(first.ID, first.Actor); !found || err != nil {
		t.Fatal(err)
	}
	if current.MatchRequest(first.ID, first.RequestHash) {
		t.Fatal("不应补造旧请求摘要")
	}
	applyFrames(t, current, frames(t, current, sampleChange(current, 2), 12, true), 2)
	if current.Applied().Index != 12 || current.Applied().ReceiptHash != current.ReceiptDigest() {
		t.Fatal(current.Applied())
	}
	dir := current.historyDir
	if _, err = current.DB.Exec("DELETE FROM operations WHERE revision=1"); err != nil {
		t.Fatal(err)
	}
	broken, err := current.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	sink := new(recoverySink)
	if err = broken.Persist(sink); err == nil || sink.closed || !sink.canceled {
		t.Fatal("快照缺少回执却允许压缩旧日志")
	}
	broken.Release()
	current.Close()
	if reopened, e := Open(dir); e == nil {
		reopened.Close()
		t.Fatal("本地已提交的幂等依据缺失时未隔离")
	}
}

func TestMissingStateDoesNotReinitialize(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("DELETE FROM state"); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	if fresh, err := Open(dir); err == nil {
		fresh.Close()
		t.Fatal("丢失主状态后重新初始化了业务库")
	}
}
