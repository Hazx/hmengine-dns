// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hmengine-dns/backend/internal/model"
	"slices"
)

// ReplicaEntry 保存已提交的确定结果，复制时不重新生成时间或记录管理字段。
type ReplicaEntry struct {
	Patch     *StatePatch     `json:"patch,omitempty"`
	Chunked   bool            `json:"-"`
	Before    string          `json:"before"`
	After     string          `json:"after"`
	State     model.State     `json:"state,omitzero"`
	Operation Operation       `json:"operation"`
	Event     json.RawMessage `json:"event"`
}

func (s *Store) InitReplica() error {
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS replica_log(revision INTEGER PRIMARY KEY, before_hash TEXT NOT NULL, after_hash TEXT NOT NULL, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS replica_meta(id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL)`)
	return err
}

var errReplicaTooLarge = errors.New("变更及审计内容超过单次复制容量限制，请减少本次变更量")

func encodeReplicaEntry(entry ReplicaEntry) ([]byte, error) {
	raw, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	// 单次内部请求为 8MB，预留协议封装空间。
	if len(raw) > (8<<20)-4096 {
		var ev struct{ Action string }
		if len(raw) <= 32<<20 && json.Unmarshal(entry.Event, &ev) == nil && ev.Action == "backup.restore" {
			return raw, nil
		}
		return nil, fmt.Errorf("%w（本次约 %.3f MB，上限 8 MB，含封装）。请将变更拆为更小批次后重新预览", errReplicaTooLarge, float64(len(raw))/(1<<20))
	}
	return raw, nil
}

func putReplicaEntry(tx *sql.Tx, entry ReplicaEntry, raw []byte) error {
	_, err := tx.Exec("INSERT INTO replica_log(revision,before_hash,after_hash,data) VALUES(?,?,?,?)", entry.State.Revision, entry.Before, entry.After, raw)
	return err
}
func (s *Store) ReplicaNextV2(revision uint64, hash string) (*ReplicaEntry, error) {
	var raw []byte
	err := s.DB.QueryRow("SELECT data FROM replica_log WHERE revision=? AND before_hash=?", revision+1, hash).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entry ReplicaEntry
	if err = json.Unmarshal(raw, &entry); err != nil {
		return nil, err
	}
	if entry.Before != hash || entry.Revision() != revision+1 {
		return nil, errors.New("日志元数据与内容不匹配")
	}
	entry.Chunked = len(raw) > normalLimit
	return &entry, nil
}

// 旧端只接受完整状态。末尾日志复用当前版本，不再可重建的旧增量转为有依据的快照追平。
func (s *Store) ReplicaNext(revision uint64, hash string) (*ReplicaEntry, error) {
	entry, err := s.ReplicaNextV2(revision, hash)
	if err != nil || entry == nil {
		return entry, err
	}
	entry.Operation.Actor = ""
	entry.Operation.RequestHash = ""
	if entry.Patch == nil {
		return entry, nil
	}
	st := s.State.Load()
	if entry.Revision() != st.Revision || entry.After != s.Digest(st) {
		return nil, nil
	}
	entry.Patch = nil
	entry.State = *st
	raw, err := encodeReplicaEntry(*entry)
	if err != nil {
		return nil, err
	}
	entry.Chunked = len(raw) > normalLimit
	return entry, nil
}
func (s *Store) ReplicaHash(revision uint64) (string, error) {
	var hash string
	var n int
	err := s.DB.QueryRow("SELECT count(*),coalesce(min(h),'') FROM (SELECT after_hash h FROM replica_log WHERE revision=? UNION SELECT before_hash h FROM replica_log WHERE revision=?)", revision, revision+1).Scan(&n, &hash)
	if err == nil && n > 1 {
		return "", errors.New("本地复制日志前后摘要不连续")
	}
	if err == sql.ErrNoRows {
		return "", nil
	}
	return hash, err
}
func (s *Store) ApplyReplica(entry ReplicaEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.State.Load()
	if entry.Revision() == old.Revision && entry.After == s.Digest(old) {
		var existing string
		if err := s.DB.QueryRow("SELECT hash FROM operations WHERE id=? AND revision=?", entry.Operation.ID, old.Revision).Scan(&existing); err != nil || existing != entry.Operation.Hash {
			return errors.New("复制回执与本地历史冲突")
		}
		return nil
	}
	actor, err := expandChange(old, &entry)
	if err != nil {
		return err
	}
	return s.persistChange(old, entry, actor, nil, nil)
}
func trimReplicaTx(tx *sql.Tx, keep int) error {
	if keep < 1 {
		keep = 1024
	}
	_, err := tx.Exec("DELETE FROM replica_log WHERE revision IN (SELECT revision FROM replica_log ORDER BY revision DESC LIMIT -1 OFFSET ?)", keep)
	return err
}

func (s *Store) ReplicaMeta() ([]byte, error) {
	var raw []byte
	err := s.DB.QueryRow("SELECT data FROM replica_meta WHERE id=1").Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return raw, err
}

func (s *Store) SaveReplicaMeta(meta any) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec("INSERT INTO replica_meta(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", raw)
	return err
}

func (s *Store) ExportReplica() (SnapshotData, error) {
	snap, err := s.Snapshot()
	if err != nil {
		return SnapshotData{}, err
	}
	defer snap.Release()
	var data SnapshotData
	raw, ok := snap.(snapshot)
	if !ok {
		return data, errors.New("Raft 快照不能用作主备同步数据")
	}
	err = json.Unmarshal([]byte(raw), &data)
	return data, err
}
func SnapshotReceiptDigest(data SnapshotData) string {
	ops := slices.Clone(data.Operations)
	slices.SortFunc(ops, func(a, b Operation) int {
		if a.Revision != b.Revision {
			return cmp.Compare(a.Revision, b.Revision)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	h := ""
	for _, op := range ops {
		h = nextReceipt(h, op)
	}
	return h
}

// InstallReplica 原子替换业务状态和幂等历史，保留本节点的审计依据及审计历史。
func (s *Store) InstallReplica(data SnapshotData, meta any) error {
	return s.InstallReplicaWithRecovery(data, meta, false)
}

// 仅已获管理员明确授权、持有角色交接任务的覆盖恢复可接收同 ID 分叉审计。
func (s *Store) InstallReplicaWithRecovery(data SnapshotData, meta any, force bool) error {
	digest := model.Hash(data.State)
	if err := model.Normalize(&data.State); err != nil {
		return err
	}
	if digest != model.Hash(data.State) {
		return errors.New("快照规范化导致摘要改变")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.State.Load()
	if s.raftMode {
		return errors.New("Raft 成员不能安装主备快照")
	}
	if force && (meta == nil || data.State.Revision <= old.Revision) {
		return errors.New("强制恢复缺少高于当前版本的交接记录")
	}
	if data.State.Revision < old.Revision || data.State.Revision == old.Revision && digest != s.Digest(old) {
		return errors.New("禁止回退或覆盖同版本冲突的业务数据")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = persistState(tx, data.State, old); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM operations;DELETE FROM operation_actor;DELETE FROM replica_log"); err != nil {
		return err
	}
	for _, op := range data.Operations {
		if err = saveOperation(tx, op, op.Actor); err != nil {
			return err
		}
	}
	h, err := resetReceiptSeal(tx, data.State.Revision)
	if err != nil {
		return err
	}
	if data.State.Revision == old.Revision && h != s.ReceiptDigest() {
		return errors.New("同一版本的操作历史不匹配")
	}
	for _, event := range data.Pending {
		if err = s.mergeHistory(tx, event, force); err != nil {
			return err
		}
	}
	if meta != nil {
		raw, e := json.Marshal(meta)
		if e != nil {
			return e
		}
		if _, err = tx.Exec("INSERT INTO replica_meta(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", raw); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.receipts.Store(&h)
	s.publishState(&data.State)
	s.Healthy.Store(true)
	return nil
}
func (s *Store) TrimReplica(keep int) error {
	_, err := s.DB.Exec("DELETE FROM replica_log WHERE revision IN (SELECT revision FROM replica_log ORDER BY revision DESC LIMIT -1 OFFSET ?)", keep)
	return err
}
