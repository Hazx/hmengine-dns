// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
)

// 快照生成、传输与恢复共用容量限制。顶层三项保留原格式，旧端可跳过新增校验字段。
const snapshotLimit = 256 << 20

type snapshot []byte
type snapshotFile struct {
	store    *Store
	view     *historyView
	state    *model.State
	file     string
	size     int64
	position AppliedState
	start    time.Time
}
type limitedWriter struct {
	w    io.Writer
	size int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > snapshotLimit-w.size {
		return 0, errors.New("高可用快照超过 256 MB，保留现有日志")
	}
	n, e := w.w.Write(p)
	w.size += int64(n)
	return n, e
}
func hashField(h hash.Hash, k string, data []byte) {
	fmt.Fprintf(h, "%s:%d:", k, len(data))
	h.Write(data)
}
func emitSeries(tx *sql.Tx, w io.Writer, h hash.Hash, kind, query string) error {
	rows, err := tx.Query(query)
	if err != nil {
		return err
	}
	defer rows.Close()
	if _, err = io.WriteString(w, ",\""+kind+"\":["); err != nil {
		return err
	}
	first := true
	for rows.Next() {
		var raw []byte
		if kind == "operations" {
			var op Operation
			if err = rows.Scan(&op.ID, &op.Hash, &op.Revision, &op.Actor, &op.RequestHash); err != nil {
				return err
			}
			if raw, err = json.Marshal(op); err != nil {
				return err
			}
		} else {
			if err = rows.Scan(&raw); err != nil {
				return err
			}
			if !json.Valid(raw) {
				return errors.New("快照内审计数据无效")
			}
		}
		if !first {
			if _, err = io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		hashField(h, kind, raw)
		if _, err = w.Write(raw); err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	_, err = io.WriteString(w, "]")
	return err
}

// 保留与本提交历史对应的业务审计。各节点本地控制事件不会进入集群快照。
func writeSnapshot(tx *sql.Tx, w io.Writer, st *model.State, pos AppliedState) error {
	h := sha256.New()
	applied, err := json.Marshal(pos)
	if err != nil {
		return err
	}
	body, err := json.Marshal(st)
	if err != nil {
		return err
	}
	hashField(h, "applied", applied)
	hashField(h, "state", body)
	if _, err = io.WriteString(w, `{"schema":2,"applied":`); err != nil {
		return err
	}
	if _, err = w.Write(applied); err != nil {
		return err
	}
	if _, err = io.WriteString(w, `,"state":`); err != nil {
		return err
	}
	if _, err = w.Write(body); err != nil {
		return err
	}
	if err = writeHistory(tx, w, h); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, `,"checksum":"%x"}`, h.Sum(nil))
	return err
}

func writeHistory(tx *sql.Tx, w io.Writer, h hash.Hash) error {
	var err error
	if err = emitSeries(tx, w, h, "operations", `SELECT o.id,o.hash,o.revision,coalesce(a.actor,''),coalesce(a.request_hash,'') FROM pending.operations o LEFT JOIN pending.operation_actor a ON a.id=o.id ORDER BY o.revision,o.id`); err != nil {
		return err
	}
	if err = emitSeries(tx, w, h, "pending", `WITH preferred AS (
 SELECT r.id,r.remote_data FROM pending.recovery_conflicts r JOIN pending.operations o ON o.id=r.id AND o.revision=r.revision AND o.hash=r.operation_hash WHERE r.selected=1)
 SELECT e.data FROM pending.outbox e JOIN pending.operations o ON e.id=o.id AND o.revision=json_extract(CAST(e.data AS TEXT),'$.revision')
 WHERE NOT EXISTS(SELECT 1 FROM preferred p WHERE p.id=e.id)
 UNION ALL SELECT e.data FROM audit.audit_catalog c JOIN audit.events e ON e.id=c.id JOIN pending.operations o ON o.id=c.id AND o.revision=c.revision WHERE c.revision>0 AND NOT EXISTS(SELECT 1 FROM pending.outbox p WHERE p.id=e.id)
 AND NOT EXISTS(SELECT 1 FROM preferred p WHERE p.id=e.id)
 UNION ALL SELECT remote_data FROM preferred`); err != nil {
		return err
	}
	return nil
}
func (s *Store) Snapshot() (raft.FSMSnapshot, error) {
	start := time.Now()
	s.mu.Lock()
	if !s.Healthy.Load() || s.parts != nil || s.replaying.Load() {
		s.mu.Unlock()
		return nil, raft.ErrNothingNewToSnapshot
	}
	st := s.State.Load()
	pos := s.Applied()
	if pos.Index > 0 && (pos.Revision != st.Revision || pos.Digest != s.Digest(st)) {
		s.mu.Unlock()
		return nil, errors.New("业务快照与 Raft 实际应用位置不一致")
	}
	pos.Revision = st.Revision
	pos.Digest = s.Digest(st)
	pos.ReceiptHash = s.ReceiptDigest()
	modern := s.raftMode
	// 仅在应用线程中固定只读视图。编码、磁盘写入和校验由 Persist 独立完成。
	view, err := s.openHistory(context.Background())
	s.mu.Unlock()
	if err != nil {
		s.recordSnapshot(start, 0, pos.Index, err)
		return nil, err
	}
	img := &snapshotFile{store: s, view: view, state: st, position: pos, start: start}
	if modern {
		return img, nil
	}
	defer img.Release()
	var buf bytes.Buffer
	if err = img.writeTo(&buf); err != nil {
		return nil, err
	}
	return snapshot(buf.Bytes()), nil
}
func (s *snapshotFile) writeTo(dest io.Writer) error {
	bounded := &limitedWriter{w: dest}
	bw := bufio.NewWriterSize(bounded, 128<<10)
	if err := writeSnapshot(s.view.tx, bw, s.state, s.position); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	s.size = bounded.size
	return nil
}
func (s snapshot) Persist(sink raft.SnapshotSink) error {
	return persistSnapshot(bytes.NewReader(s), sink)
}
func (s snapshot) Release() {}
func (s *snapshotFile) Persist(sink raft.SnapshotSink) (err error) {
	defer func() { s.store.recordSnapshot(s.start, s.size, s.position.Index, err) }()
	f, err := os.CreateTemp(s.store.historyDir, ".raft-snapshot-*")
	if err != nil {
		sink.Cancel()
		return err
	}
	defer f.Close()
	s.file = f.Name()
	if err = s.writeTo(f); err != nil {
		sink.Cancel()
		return err
	}
	s.view.close()
	s.view = nil
	if err = f.Sync(); err != nil {
		sink.Cancel()
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		sink.Cancel()
		return err
	}
	return persistSnapshot(f, sink)
}
func (s *snapshotFile) Release() {
	if s.view != nil {
		s.view.close()
		s.view = nil
	}
	if s.file != "" {
		_ = os.Remove(s.file)
	}
}

type imageDecoder struct {
	pos      AppliedState
	state    model.State
	version  int
	checksum string
	op       func(Operation) error
	event    func([]byte) error
}

func (d *imageDecoder) read(src io.Reader) error {
	bounded := &io.LimitedReader{R: src, N: snapshotLimit + 1}
	dec := json.NewDecoder(bounded)
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("快照头格式错误")
	}
	h := sha256.New()
	seen := map[string]bool{}
	var receipts string
	for dec.More() {
		k, e := dec.Token()
		if e != nil {
			return e
		}
		key, ok := k.(string)
		if !ok || seen[key] {
			return errors.New("快照包含重复字段")
		}
		seen[key] = true
		switch key {
		case "schema":
			if err = dec.Decode(&d.version); err != nil || d.version != 2 {
				return errors.New("快照版本无效")
			}
		case "checksum":
			if err = dec.Decode(&d.checksum); err != nil {
				return err
			}
		case "applied", "state":
			var raw json.RawMessage
			if err = dec.Decode(&raw); err != nil {
				return err
			}
			hashField(h, key, raw)
			if key == "state" {
				err = json.Unmarshal(raw, &d.state)
			} else {
				err = json.Unmarshal(raw, &d.pos)
			}
			if err != nil {
				return err
			}
		case "operations", "pending":
			token, e := dec.Token()
			if e != nil {
				return e
			}
			if token == nil {
				continue
			}
			if token != json.Delim('[') {
				return errors.New("快照列表无效")
			}
			for dec.More() {
				var row json.RawMessage
				if err = dec.Decode(&row); err != nil {
					return err
				}
				hashField(h, key, row)
				if key == "operations" {
					var op Operation
					if err = json.Unmarshal(row, &op); err != nil {
						return err
					}
					if op.ID == "" || op.Revision == 0 || len(op.Hash) != 64 {
						return errors.New("快照操作回执无效")
					}
					receipts = nextReceipt(receipts, op)
					if d.op != nil {
						if err = d.op(op); err != nil {
							return err
						}
					}
				} else {
					if d.event != nil {
						if err = d.event(row); err != nil {
							return err
						}
					} else {
						var ev struct {
							ID, Actor string
							Revision  uint64
						}
						if json.Unmarshal(row, &ev) != nil || ev.ID == "" || ev.Actor == "" || ev.Revision == 0 || ev.Revision > d.state.Revision {
							return errors.New("快照业务审计无效")
						}
					}
				}
			}
			if token, e = dec.Token(); e != nil || token != json.Delim(']') {
				return errors.New("快照列表不完整")
			}
		default:
			return errors.New("未知快照字段")
		}
	}
	if end, e := dec.Token(); e != nil || end != json.Delim('}') {
		return errors.New("快照不完整")
	}
	if err = dec.Decode(new(json.RawMessage)); err != io.EOF || bounded.N == 0 {
		return errors.New("快照包含多余数据或超过 256 MB")
	}
	if !seen["state"] || !seen["operations"] || !seen["pending"] {
		return errors.New("快照缺少必需字段")
	}
	if seen["applied"] || seen["checksum"] || d.version != 0 {
		if d.version != 2 || !seen["applied"] || d.checksum != hex.EncodeToString(h.Sum(nil)) {
			return errors.New("快照校验和不符")
		}
		if d.pos.ReceiptHash != "" && d.pos.ReceiptHash != receipts {
			return errors.New("快照与操作历史摘要不匹配")
		}
		if d.pos.Revision != d.state.Revision || d.pos.Digest != model.Hash(d.state) {
			return errors.New("快照应用位置与业务摘要不匹配")
		}
	}
	model.MigrateLegacyRemarks(&d.state)
	if err = model.Normalize(&d.state); err != nil {
		return err
	}
	if d.version == 2 && model.Hash(d.state) != d.pos.Digest {
		return errors.New("快照业务数据未规范化")
	}
	return nil
}
func persistSnapshot(r io.Reader, sink raft.SnapshotSink) error {
	// 逐条解码刚写出的快照。可恢复性或写入校验失败时取消提交，Raft 保留旧快照及日志。
	probe := imageDecoder{}
	if err := probe.read(io.TeeReader(r, sink)); err != nil {
		sink.Cancel()
		return err
	}
	return sink.Close()
}
func (s *Store) Restore(r io.ReadCloser) (restoreErr error) {
	defer func() {
		if restoreErr != nil {
			s.recordSnapshot(time.Now(), 0, 0, restoreErr)
		}
	}()
	defer r.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM operations;DELETE FROM operation_actor"); err != nil {
		return err
	}
	d := imageDecoder{}
	d.op = func(op Operation) error { return saveOperation(tx, op, op.Actor) }
	d.event = func(raw []byte) error { return s.mergeHistory(tx, raw, false) }
	if err = d.read(r); err != nil {
		return err
	}
	old := s.State.Load()
	last := s.Applied()
	if s.raftMode {
		if d.state.Revision == old.Revision && model.Hash(d.state) != s.Digest(old) {
			return errors.New("同一 Raft 业务版本存在不同摘要")
		}
		if d.pos.Index > 0 && d.pos.Index == last.Index && (d.pos.Term != last.Term || d.state.Revision != old.Revision || d.pos.LogHash != "" && last.LogHash != "" && d.pos.LogHash != last.LogHash) {
			return errors.New("相同 Raft 位置的快照任期、版本或日志不匹配")
		}
		if d.pos.Index > 0 && d.pos.Index < last.Index && d.state.Revision > old.Revision {
			return errors.New("较低位置的快照业务版本反而更高")
		}
		if d.state.Revision < old.Revision || d.pos.Index > 0 && d.pos.Index < last.Index {
			// 本节点已提交的数据比快照新，保留本地库并等日志重放到实际水位。
			if d.pos.Index > last.Index && last.Index > 0 {
				return errors.New("较高位置的快照业务版本反而更低")
			}
			s.parts = nil
			s.replaying.Store(true)
			return nil
		}
		if d.pos.Index == 0 && d.state.Revision == old.Revision && last.Index > 0 {
			d.pos = last
		}
	}
	if err = persistState(tx, d.state, old); err != nil {
		return err
	}
	digest, err := resetReceiptSeal(tx, d.state.Revision)
	if err != nil {
		return err
	}
	d.pos.Revision = d.state.Revision
	d.pos.Digest = model.Hash(d.state)
	if d.pos.ReceiptHash != "" && digest != d.pos.ReceiptHash {
		return errors.New("快照回执与应用位置摘要不匹配")
	}
	d.pos.ReceiptHash = digest
	if s.raftMode {
		if err = putApplied(tx, d.pos); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if s.raftMode {
		s.applied.Store(&d.pos)
	}
	s.parts = nil
	s.replaying.Store(false)
	s.receipts.Store(&digest)
	s.publishState(&d.state)
	s.Healthy.Store(true)
	s.restoreAt.Store(time.Now().Unix())
	return nil
}
func (s *Store) mergeHistory(tx *sql.Tx, raw []byte, force bool) error {
	var ev struct {
		ID, Actor string
		Revision  uint64
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return err
	}
	if ev.ID == "" || ev.Actor == "" || ev.Revision == 0 {
		return errors.New("无效的业务审计")
	}
	var actor, operation string
	err := tx.QueryRow("SELECT coalesce(a.actor,''),o.hash FROM operations o LEFT JOIN operation_actor a ON o.id=a.id WHERE o.id=? AND o.revision=?", ev.ID, ev.Revision).Scan(&actor, &operation)
	if err != nil || actor != "" && actor != ev.Actor {
		return errors.New("快照回执与审计不匹配")
	}
	var known []byte
	source := "events"
	err = s.Audi.QueryRow("SELECT data FROM events WHERE id=?", ev.ID).Scan(&known)
	if err == sql.ErrNoRows {
		source = "outbox"
		err = tx.QueryRow("SELECT data FROM outbox WHERE id=?", ev.ID).Scan(&known)
	}
	if err == sql.ErrNoRows {
		return s.MergeBackfill(tx, ev.ID, raw)
	}
	if err != nil {
		return err
	}
	if bytes.Equal(known, raw) {
		if force {
			_, err = tx.Exec("UPDATE recovery_conflicts SET selected=0 WHERE id=? AND selected=1", ev.ID)
		}
		return err
	}
	// 已归档和待转存原件都属于本地。强制交接时保留两份原文，在业务事务中
	// 标记所选历史；后续导出只携带符合所选回执的正文，不修改旧节点审计。
	a, b := digest(known), digest(raw)
	if !force {
		var ok bool
		err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM recovery_conflicts WHERE id=? AND selected=1 AND revision=? AND operation_hash=? AND local_hash=? AND remote_hash=?)", ev.ID, ev.Revision, operation, a, b).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("本地审计 %q 与快照内容冲突，保留原数据", ev.ID)
		}
		return nil
	}
	if _, err = tx.Exec("UPDATE recovery_conflicts SET selected=0 WHERE id=? AND selected=1", ev.ID); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO recovery_conflicts(id,revision,source,operation_hash,local_hash,remote_hash,local_data,remote_data,at,selected) VALUES(?,?,?,?,?,?,?,?,?,1)
 ON CONFLICT(id,revision,operation_hash,local_hash,remote_hash) DO UPDATE SET at=excluded.at,selected=1`, ev.ID, ev.Revision, source, operation, a, b, known, raw, time.Now().Unix())
	return err
}

type RecoveryConflict struct {
	ID         string `json:"id"`
	Revision   uint64 `json:"revision"`
	Source     string `json:"source"`
	LocalHash  string `json:"local_hash"`
	RemoteHash string `json:"remote_hash"`
	At         int64  `json:"at"`
}

func (s *Store) RecoveryConflictCount() (int, error) {
	var n int
	err := s.DB.QueryRow("SELECT count(*) FROM recovery_conflicts").Scan(&n)
	return n, err
}
func (s *Store) RecoveryConflicts(limit int) ([]RecoveryConflict, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.DB.Query("SELECT id,revision,source,local_hash,remote_hash,at FROM recovery_conflicts ORDER BY at DESC,id LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RecoveryConflict{}
	for rows.Next() {
		var c RecoveryConflict
		if err = rows.Scan(&c.ID, &c.Revision, &c.Source, &c.LocalHash, &c.RemoteHash, &c.At); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// WriteReplica 固定两库读视图，直接生成原三字段主备传输格式。
func (s *Store) WriteReplica(ctx context.Context, w io.Writer, expected string) error {
	s.mu.Lock()
	current := s.State.Load()
	if s.raftMode || !s.Healthy.Load() || expected != "" && expected != s.Digest(current) {
		s.mu.Unlock()
		return errors.New("主备快照状态已变化")
	}
	v, err := s.openHistory(ctx)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	defer v.close()
	if _, err = io.WriteString(w, `{"state":`); err != nil {
		return err
	}
	if err = json.NewEncoder(w).Encode(current); err != nil {
		return err
	}
	if err = writeHistory(v.tx, w, sha256.New()); err != nil {
		return err
	}
	_, err = io.WriteString(w, "}")
	return err
}
