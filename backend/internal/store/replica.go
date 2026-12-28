// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hmengine-dns/backend/internal/model"
)

// ReplicaEntry 保存已提交的确定结果，复制时不重新生成时间或记录管理字段。
type ReplicaEntry struct {
	Chunked   bool            `json:"-"`
	Before    string          `json:"before"`
	After     string          `json:"after"`
	State     model.State     `json:"state"`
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

func putReplicaEntry(tx *sql.Tx, entry ReplicaEntry) error {
	raw, err := encodeReplicaEntry(entry)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO replica_log(revision,before_hash,after_hash,data) VALUES(?,?,?,?)", entry.State.Revision, entry.Before, entry.After, raw)
	return err
}

func (s *Store) ReplicaNext(revision uint64, hash string) (*ReplicaEntry, error) {
	var raw []byte
	err := s.DB.QueryRow("SELECT data FROM replica_log WHERE revision=? AND before_hash=?", revision+1, hash).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entry ReplicaEntry
	err = json.Unmarshal(raw, &entry)
	entry.Chunked = len(raw) > (8<<20)-4096
	return &entry, err
}

func (s *Store) ReplicaHash(revision uint64) (string, error) {
	var hash string
	err := s.DB.QueryRow("SELECT after_hash FROM replica_log WHERE revision=?", revision).Scan(&hash)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return hash, err
}

func (s *Store) ApplyReplica(entry ReplicaEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.State.Load()
	if entry.State.Revision == old.Revision && entry.After == model.Hash(*old) {
		return nil
	}
	if entry.State.Revision != old.Revision+1 || entry.Before != model.Hash(*old) || entry.After != model.Hash(entry.State) {
		return errors.New("复制日志不连续或摘要不匹配")
	}
	if err := model.Normalize(&entry.State); err != nil {
		return err
	}
	if entry.After != model.Hash(entry.State) {
		return errors.New("复制数据未规范化")
	}
	var event Event
	if err := json.Unmarshal(entry.Event, &event); err != nil {
		return err
	}
	if event.ID != entry.Operation.ID || event.Revision != entry.State.Revision || entry.Operation.Revision != entry.State.Revision {
		return errors.New("复制审计和操作版本不匹配")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = persistState(tx, entry.State, old); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO operations(id,hash,revision) VALUES(?,?,?)", entry.Operation.ID, entry.Operation.Hash, entry.Operation.Revision); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO outbox(id,data) VALUES(?,?) ON CONFLICT(id) DO NOTHING", event.ID, []byte(entry.Event)); err != nil {
		return err
	}
	if err = putReplicaEntry(tx, entry); err != nil {
		return err
	}
	if err = trimReplicaTx(tx, s.ReplicaLogLimit); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.publishState(&entry.State)
	return nil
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
	err = json.Unmarshal([]byte(snap.(snapshot)), &data)
	if err != nil {
		return data, err
	}
	// 快照恢复同时携带保留期内的业务审计，避免压缩复制日志后丢失变更依据。
	seen := map[string]bool{}
	for _, raw := range data.Pending {
		var event Event
		if err = json.Unmarshal(raw, &event); err != nil {
			return data, err
		}
		seen[event.ID] = true
	}
	// 与本次快照内的操作回执匹配，避免遗漏新模块或带入另一条提交历史。节点指令没有业务版本。
	receipts := make(map[string]uint64, len(data.Operations))
	for _, op := range data.Operations {
		receipts[op.ID] = op.Revision
	}
	rows, err := s.Audi.Query("SELECT e.data FROM audit_catalog c JOIN events e ON e.id=c.id WHERE c.revision>0 AND c.revision<=? ORDER BY c.at,c.id", data.State.Revision)
	if err != nil {
		return data, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return data, err
		}
		var event Event
		if err = json.Unmarshal(raw, &event); err != nil {
			return data, err
		}
		if !seen[event.ID] && receipts[event.ID] == event.Revision {
			data.Pending = append(data.Pending, json.RawMessage(raw))
			seen[event.ID] = true
		}
	}
	return data, rows.Err()
}

// InstallReplica 原子替换业务状态和幂等历史，保留本节点的审计依据及审计历史。
func (s *Store) InstallReplica(data SnapshotData, meta any) error {
	if err := model.Normalize(&data.State); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	knownAudit := map[string]bool{}
	rows, err := s.Audi.Query("SELECT id FROM events")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		knownAudit[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = persistState(tx, data.State, s.State.Load()); err != nil {
		return err
	}
	for _, q := range []string{"DELETE FROM operations", "DELETE FROM replica_log"} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	for _, op := range data.Operations {
		if _, err = tx.Exec("INSERT INTO operations(id,hash,revision) VALUES(?,?,?)", op.ID, op.Hash, op.Revision); err != nil {
			return err
		}
	}
	for _, event := range data.Pending {
		var ev Event
		if err = json.Unmarshal(event, &ev); err != nil {
			return err
		}
		if ev.ID == "" {
			return fmt.Errorf("快照审计缺少 ID")
		}
		if knownAudit[ev.ID] {
			continue
		}
		if _, err = tx.Exec("INSERT INTO outbox(id,data) VALUES(?,?) ON CONFLICT(id) DO NOTHING", ev.ID, []byte(event)); err != nil {
			return err
		}
	}
	if meta != nil {
		raw, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE replica_meta SET data=? WHERE id=1", raw); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.publishState(&data.State)
	s.Healthy.Store(true)
	return nil
}

func (s *Store) TrimReplica(keep int) error {
	_, err := s.DB.Exec("DELETE FROM replica_log WHERE revision IN (SELECT revision FROM replica_log ORDER BY revision DESC LIMIT -1 OFFSET ?)", keep)
	return err
}
