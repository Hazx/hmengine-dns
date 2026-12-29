// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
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
func (s *Store) loadHA(st *model.State) error {
	var data []byte
	err := s.DB.QueryRow("SELECT data FROM applied_state WHERE id=1").Scan(&data)
	if err == nil {
		var v AppliedState
		if err = json.Unmarshal(data, &v); err != nil {
			return err
		}
		if v.Digest == "" || v.Revision != st.Revision || v.Digest != model.Hash(*st) {
			return errors.New("Raft 已应用位置与业务数据不匹配")
		}
		s.applied.Store(&v)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := s.DB.Query("SELECT id,hash,revision FROM operations ORDER BY revision,id")
	if err != nil {
		return err
	}
	defer rows.Close()
	digest := ""
	for rows.Next() {
		var op Operation
		if err = rows.Scan(&op.ID, &op.Hash, &op.Revision); err != nil {
			return err
		}
		digest = nextReceipt(digest, op)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if known := s.Applied().ReceiptHash; known != "" && known != digest {
		return errors.New("本地 Raft 操作回执与持久化记录不匹配")
	}
	s.receipts.Store(&digest)
	return nil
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
	var rev uint64
	var who string
	var raw []byte
	err := s.DB.QueryRow(`SELECT o.revision, coalesce(a.actor,''), b.data FROM operations o LEFT JOIN operation_actor a ON o.id=a.id LEFT JOIN outbox b ON o.id=b.id WHERE o.id=?`, id).Scan(&rev, &who, &raw)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if who == "" {
		if len(raw) == 0 {
			err = s.Audi.QueryRow("SELECT data FROM events WHERE id=?", id).Scan(&raw)
			if err == sql.ErrNoRows {
				return 0, false, nil
			}
			if err != nil {
				return 0, false, err
			}
		}
		var ev Event
		if err = json.Unmarshal(raw, &ev); err != nil {
			return 0, false, err
		}
		if ev.ID != id || ev.Revision != rev || ev.Result != "success" {
			return 0, false, nil
		}
		who = ev.Actor
	}
	if who != actor {
		return 0, false, errors.New("操作回执与操作者不匹配")
	}
	return rev, true, nil
}

func (s *Store) persistChange(old *model.State, entry ReplicaEntry, actor string, guard func() error, a *AppliedState) error {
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
	digest := nextReceipt(s.ReceiptDigest(), entry.Operation)
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = persistState(tx, entry.State, old); err != nil {
		return err
	}
	if err = saveOperation(tx, entry.Operation, actor); err != nil {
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
		a.Digest = model.Hash(entry.State)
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
		return err
	}
	if a != nil {
		s.applied.Store(a)
		s.replaying.Store(false)
	}
	s.receipts.Store(&digest)
	s.publishState(&entry.State)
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
