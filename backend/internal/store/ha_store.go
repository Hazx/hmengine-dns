// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"hmengine-dns/backend/internal/model"
)

// AppliedState 与业务状态在同一事务内更新。Index 指实际应用的业务日志位置。
// 配置变更、空日志和未完成的分块不改变业务版本。
type AppliedState struct {
	Index       uint64 `json:"index"`
	Term        uint64 `json:"term"`
	Revision    uint64 `json:"revision"`
	Digest      string `json:"digest"`
	ReceiptHash string `json:"receipt_hash,omitempty"`
	LogHash     string `json:"log_hash,omitempty"`
}
type haState struct {
	notifications chan struct{}
	applied       atomic.Pointer[AppliedState]
	receipts      atomic.Pointer[string]
	lastWriteMS   atomic.Int64
	replaying     atomic.Bool
	raftMode      bool
	parts         *raftAssembly
	snapInfo      atomic.Pointer[snapshotInfo]
	restoreAt     atomic.Int64
}

var errCommitGuard = errors.New("提交资格已变化")

func (s *Store) Published() <-chan struct{} { return s.notifications }
func (s *Store) Applied() AppliedState {
	if a := s.applied.Load(); a != nil {
		return *a
	}
	return AppliedState{}
}
func (s *Store) ReceiptDigest() string {
	if h := s.receipts.Load(); h != nil {
		return *h
	}
	return ""
}
func nextReceipt(prev string, op Operation) string {
	op.Actor = ""
	op.RequestHash = ""
	return model.Hash(struct {
		Previous string
		Op       Operation
	}{prev, op})
}
func (s *Store) BeginRaft() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Healthy.Load() || s.Replication {
		return errors.New("不能从当前存储状态启动 Raft")
	}
	s.raftMode = true
	s.replaying.Store(s.Applied().Index > 0 || s.State.Load().Revision > 0)
	return nil
}
func putApplied(tx *sql.Tx, a AppliedState) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO applied_state(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", raw)
	return err
}
func saveOperation(tx *sql.Tx, op Operation, actor string) error {
	if _, err := tx.Exec("INSERT INTO operations(id,hash,revision) VALUES(?,?,?)", op.ID, op.Hash, op.Revision); err != nil {
		return err
	}
	if actor != "" {
		_, err := tx.Exec("INSERT INTO operation_actor(id,actor,request_hash) VALUES(?,?,?)", op.ID, actor, op.RequestHash)
		return err
	}
	return nil
}

// OperationReceipt 只返回属于当前操作者并已持久化的业务回执。
// 旧库没有独立操作者时可由同版本业务审计补证，缺少依据的回执不能认定成功。
func (s *Store) OperationReceipt(id, actor string) (uint64, bool, error) {
	if id == "" || actor == "" || len(id) > 128 {
		return 0, false, errors.New("需要操作标识和操作者")
	}
	return s.CheckReceipt(context.Background(), id, actor, "")
}

func (s *Store) LastWriteMS() int64 { return s.lastWriteMS.Load() }
func (s *Store) persistChange(old *model.State, entry ReplicaEntry, actor string, guard func() error, a *AppliedState) (persistErr error) {
	start := time.Now()
	defer func() { s.lastWriteMS.Store(time.Since(start).Milliseconds()) }()
	if s.raftMode && a == nil {
		return fmt.Errorf("%w，Raft 业务写入须经过日志提交", errCommitGuard)
	}
	var logData []byte
	var err error
	if s.Replication {
		logData, err = replicaBytes(old, entry)
		if err != nil {
			return err
		}
	}
	// 双节点复制可直接调用此函数。只将明确的存储故障计入节点状态，
	// 资格变化、冲突、重试和传输限制不应中断已有解析。
	if s.Replication && a == nil {
		defer func() {
			switch ClassifyStorageError(persistErr) {
			case "full", "readonly", "io", "corrupt", "notadb", "cantopen", "mismatch", "commit_unknown":
				s.storageFailure(persistErr, false)
			}
		}()
	}
	digest := nextReceipt(s.ReceiptDigest(), entry.Operation)
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	before, after := s.Digest(old), entry.After
	if after == "" {
		after = model.Hash(entry.State)
	}
	if entry.Before != "" && entry.Before != before {
		return ErrStorageMismatch
	}
	if err = persistVersion(tx, entry.State, old, before, after); err != nil {
		return err
	}
	seal, sealErr := readReceiptSeal(tx, old.Revision)
	if sealErr != nil {
		return sealErr
	}
	if seal != s.ReceiptDigest() {
		return ErrStorageMismatch
	}
	if err = saveOperation(tx, entry.Operation, actor); err != nil {
		return err
	}
	if err = appendReceiptSeal(tx, entry.Operation, actor); err != nil {
		return err
	}
	if err = mergePending(tx, entry.Operation.ID, entry.Event); err != nil {
		return err
	}
	if s.Replication {
		if err = putReplicaEntry(tx, entry, logData); err != nil {
			return err
		}
		if err = trimReplicaTx(tx, s.ReplicaLogLimit); err != nil {
			return err
		}
	}
	if a != nil {
		a.Revision = entry.State.Revision
		a.Digest = after
		a.ReceiptHash = digest
		if err = putApplied(tx, *a); err != nil {
			return err
		}
	}
	if guard != nil {
		if err = guard(); err != nil {
			return fmt.Errorf("%w，%v", errCommitGuard, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("%w: %w", ErrCommitUnknown, err)
	}
	if a != nil {
		s.applied.Store(a)
		s.replaying.Store(false)
	}
	s.receipts.Store(&digest)
	s.publishDigest(&entry.State, after)
	return nil
}
func mergePending(tx *sql.Tx, id string, raw []byte) error {
	result, err := tx.Exec("INSERT INTO outbox(id,data) VALUES(?,?) ON CONFLICT(id) DO NOTHING", id, raw)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 0 {
		return err
	}
	var prior []byte
	if err = tx.QueryRow("SELECT data FROM outbox WHERE id=?", id).Scan(&prior); err != nil {
		return err
	}
	if string(prior) != string(raw) {
		return fmt.Errorf("待转存事件 %q 内容冲突", id)
	}
	return nil
}
func (s *Store) ReplicaOldest(after uint64) (int64, error) {
	var at int64
	err := s.DB.QueryRow("SELECT coalesce(CAST(json_extract(CAST(data AS TEXT),'$.event.time') AS INTEGER),0) FROM replica_log WHERE revision>? ORDER BY revision LIMIT 1", after).Scan(&at)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return at, err
}
func (s *Store) ReplicaStats() (count int, bytes int64, err error) {
	err = s.DB.QueryRow("SELECT count(*),coalesce(sum(length(data)),0) FROM replica_log").Scan(&count, &bytes)
	return
}

type snapshotInfo struct {
	success  int64
	duration int64
	size     int64
	index    uint64
	message  string
}

func (s *Store) SnapshotStatus() map[string]any {
	var v snapshotInfo
	if p := s.snapInfo.Load(); p != nil {
		v = *p
	}
	return map[string]any{"last_success": v.success, "bytes": v.size, "duration_ms": v.duration, "last_error": v.message, "limit_bytes": snapshotLimit, "last_restore": s.restoreAt.Load(), "index": v.index, "replaying": s.replaying.Load()}
}
func (s *Store) recordSnapshot(start time.Time, size int64, index uint64, err error) {
	v := snapshotInfo{success: time.Now().Unix(), size: size, index: index, duration: time.Since(start).Milliseconds()}
	if err != nil {
		if old := s.snapInfo.Load(); old != nil {
			v = *old
		} else {
			v.success = 0
		}
		v.message = err.Error()
	}
	s.snapInfo.Store(&v)
}

func (s *Store) MatchRequest(id, hash string) bool {
	if len(hash) != 64 || id == "" {
		return false
	}
	var present bool
	return s.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM operation_actor a JOIN operations o USING(id) WHERE a.id=? AND a.request_hash=?)", id, hash).Scan(&present) == nil && present
}
