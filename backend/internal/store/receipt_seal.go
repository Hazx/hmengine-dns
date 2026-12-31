// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hmengine-dns/backend/internal/model"
)

// 旧摘要只包含操作标识、版本和操作摘要，另存含操作者和请求指纹的校验值。
// 检查点仅随业务事务推进，恢复快照时由实际写入的行重算。
type receiptSeal struct {
	Count, Verified, Last uint64
	Legacy, Full          string
	Bytes                 int64
}

func (v *receiptSeal) add(op Operation) error {
	if op.ID == "" || len(op.Hash) != 64 || op.Revision == 0 || op.Revision <= v.Last || op.RequestHash != "" && len(op.RequestHash) != 64 {
		return errors.New("回执标识、顺序或指纹无效")
	}
	v.Count++
	v.Last = op.Revision
	if op.Actor != "" && op.RequestHash != "" {
		v.Verified++
	}
	v.Legacy = nextReceipt(v.Legacy, op)
	v.Full = model.Hash(struct {
		Previous string
		Op       Operation
	}{v.Full, op})
	raw, err := json.Marshal(op)
	v.Bytes += int64(len(raw) + 1)
	return err
}
func fetchSeal(tx *sql.Tx) (v receiptSeal, err error) {
	err = tx.QueryRow("SELECT n,verified,last_rev,legacy,full_hash,bytes FROM receipt_seal WHERE id=1").Scan(&v.Count, &v.Verified, &v.Last, &v.Legacy, &v.Full, &v.Bytes)
	return
}
func (v receiptSeal) put(tx *sql.Tx) error {
	_, e := tx.Exec("INSERT OR REPLACE INTO receipt_seal(id,n,verified,last_rev,legacy,full_hash,bytes,dirty) VALUES(1,?,?,?,?,?,?,0)", v.Count, v.Verified, v.Last, v.Legacy, v.Full, v.Bytes)
	return e
}
func ensureReceiptSeal(tx *sql.Tx) error {
	var ok int
	if e := tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='receipt_seal'").Scan(&ok); e != nil {
		return e
	}
	if ok > 0 {
		_, e := fetchSeal(tx)
		return e
	}
	if _, e := tx.Exec("CREATE TABLE receipt_seal(id INTEGER PRIMARY KEY CHECK(id=1),n INTEGER NOT NULL, verified INTEGER NOT NULL,last_rev INTEGER NOT NULL,legacy TEXT NOT NULL,full_hash TEXT NOT NULL,bytes INTEGER NOT NULL,dirty INTEGER NOT NULL)"); e != nil {
		return e
	}
	for _, table := range []string{"operations", "operation_actor"} {
		for _, action := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, e := tx.Exec(fmt.Sprintf("CREATE TRIGGER seal_%s_%s AFTER %s ON %s BEGIN UPDATE receipt_seal SET dirty=1 WHERE id=1 AND dirty=0; END", table, action, action, table)); e != nil {
				return e
			}
		}
	}
	_, err := resetReceiptSeal(tx, ^uint64(0))
	return err
}
func appendReceiptSeal(tx *sql.Tx, op Operation, actor string) error {
	v, e := fetchSeal(tx)
	if e != nil {
		return e
	}
	op.Actor = actor
	if e = v.add(op); e != nil {
		return e
	}
	return v.put(tx)
}
func calculateSeal(ctx context.Context, tx *sql.Tx, rev uint64) (receiptSeal, error) {
	var v receiptSeal
	rows, e := tx.QueryContext(ctx, "SELECT o.id,o.hash,o.revision,coalesce(a.actor,''),coalesce(a.request_hash,'') FROM operations o LEFT JOIN operation_actor a USING(id) ORDER BY o.revision,o.id")
	if e != nil {
		return v, e
	}
	defer rows.Close()
	for rows.Next() {
		var op Operation
		if e = rows.Scan(&op.ID, &op.Hash, &op.Revision, &op.Actor, &op.RequestHash); e != nil {
			return v, e
		}
		if op.Revision > rev {
			return v, errors.New("回执超出业务版本")
		}
		if e = v.add(op); e != nil {
			return v, e
		}
	}
	return v, rows.Err()
}
func resetReceiptSeal(tx *sql.Tx, rev uint64) (string, error) {
	v, e := calculateSeal(context.Background(), tx, rev)
	if e != nil {
		return "", e
	}
	return v.Legacy, v.put(tx)
}
func readReceiptSeal(tx *sql.Tx, rev uint64) (string, error) {
	v, e := fetchSeal(tx)
	if e != nil {
		return "", e
	}
	var dirty bool
	var last uint64
	if e = tx.QueryRow("SELECT dirty,(SELECT coalesce(max(revision),0) FROM operations) FROM receipt_seal WHERE id=1").Scan(&dirty, &last); e != nil {
		return "", e
	}
	if dirty || last != v.Last || last > rev || v.Verified > v.Count || v.Count > last || v.Count > 0 && (len(v.Full) != 64 || len(v.Legacy) != 64) {
		return "", errors.New("回执检查点与本机业务历史不一致")
	}
	return v.Legacy, nil
}
func (s *Store) VerifyReceipts(ctx context.Context) error {
	tx, e := s.ReadDB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	v, e := fetchSeal(tx)
	if e != nil {
		return e
	}
	if _, e = readReceiptSeal(tx, v.Last); e != nil {
		return e
	}
	actual, e := calculateSeal(ctx, tx, v.Last)
	if e != nil {
		return e
	}
	if actual != v {
		return errors.New("回执历史完整校验失败")
	}
	var orphan bool
	if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM operation_actor a WHERE NOT EXISTS(SELECT 1 FROM operations o WHERE o.id=a.id))").Scan(&orphan); e != nil {
		return e
	}
	if orphan {
		return errors.New("存在没有对应操作的回执身份")
	}
	return nil
}

var ErrReceiptConflict = errors.New("业务回执的操作者或请求指纹不匹配")
var ErrReceiptEvidence = errors.New("历史回执缺少可信依据，请核对审计记录")

// 仅在同一个业务只读快照内判断归属和请求指纹；过期审计不能证明旧回执时返回未知。
func (s *Store) CheckReceipt(ctx context.Context, id, actor, fingerprint string) (uint64, bool, error) {
	if id == "" || actor == "" || len(id) > 128 {
		return 0, false, ErrReceiptConflict
	}
	tx, err := s.ReadDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var rev uint64
	var who, hash string
	var dirty bool
	if err = tx.QueryRowContext(ctx, "SELECT dirty FROM receipt_seal WHERE id=1").Scan(&dirty); err != nil {
		return 0, false, err
	}
	if dirty {
		return 0, false, ErrStorageMismatch
	}
	err = tx.QueryRowContext(ctx, `SELECT o.revision,coalesce(a.actor,''),coalesce(a.request_hash,'') FROM operations o LEFT JOIN operation_actor a USING(id) WHERE o.id=?`, id).Scan(&rev, &who, &hash)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if who == "" {
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT remote_data FROM recovery_conflicts r WHERE id=? AND selected=1 AND revision=? AND operation_hash=(SELECT hash FROM operations WHERE id=r.id)`, id, rev).Scan(&raw)
		if err == sql.ErrNoRows {
			err = tx.QueryRowContext(ctx, "SELECT data FROM outbox WHERE id=?", id).Scan(&raw)
		}
		if err == sql.ErrNoRows && !s.AuditUnavailable() {
			err = s.ReadAudit.QueryRowContext(ctx, "SELECT data FROM events WHERE id=?", id).Scan(&raw)
		}
		if err == sql.ErrNoRows {
			return 0, false, ErrReceiptEvidence
		}
		if err != nil {
			return 0, false, err
		}
		var ev Event
		if json.Unmarshal(raw, &ev) != nil || ev.ID != id || ev.Revision != rev || ev.Result != "success" || ev.Actor == "" {
			return 0, false, ErrReceiptEvidence
		}
		who = ev.Actor
	}
	if fingerprint != "" && hash == "" {
		return 0, false, ErrReceiptEvidence
	}
	if who != actor || fingerprint != "" && fingerprint != hash {
		return 0, false, ErrReceiptConflict
	}
	return rev, true, nil
}
func (s *Store) ReceiptStats(ctx context.Context) (map[string]any, error) {
	var count, verified, n int64
	var full string
	err := s.ReadDB.QueryRowContext(ctx, "SELECT n,verified,bytes,full_hash FROM receipt_seal WHERE id=1 AND dirty=0").Scan(&count, &verified, &n, &full)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(s.State.Load())
	estimate := int64(len(raw)) + n + 1024
	if err = s.withHistory(ctx, func(tx *sql.Tx) error {
		var total int64
		e := tx.QueryRowContext(ctx, `WITH active AS (SELECT r.id,length(r.remote_data)+1 size FROM pending.recovery_conflicts r JOIN pending.operations o ON o.id=r.id AND o.revision=r.revision AND o.hash=r.operation_hash WHERE r.selected=1)
 SELECT coalesce(sum(size),0) FROM (
 SELECT size FROM active UNION ALL
 SELECT length(e.data)+1 FROM pending.outbox e JOIN pending.operations o USING(id) WHERE NOT EXISTS(SELECT 1 FROM active a WHERE a.id=e.id)
 UNION ALL SELECT length(e.data)+1 FROM audit.audit_catalog c JOIN audit.events e USING(id) JOIN pending.operations o ON o.id=c.id AND o.revision=c.revision WHERE c.revision>0 AND NOT EXISTS(SELECT 1 FROM pending.outbox p WHERE p.id=e.id) AND NOT EXISTS(SELECT 1 FROM active a WHERE a.id=e.id))`).Scan(&total)
		estimate += total
		return e
	}); err != nil {
		return nil, err
	}
	return map[string]any{"count": count, "verified": verified, "bytes": n, "full_hash": full, "snapshot_estimate": estimate, "snapshot_limit": snapshotLimit}, nil
}

func (s *Store) CheckPrefix(data SnapshotData, rev uint64) error {
	var prefix receiptSeal
	var all receiptSeal
	for _, op := range data.Operations {
		if op.Revision > data.State.Revision {
			return errors.New("历史回执超过快照版本")
		}
		if err := all.add(op); err != nil {
			return err
		}
		if op.Revision <= rev {
			prefix = all
		}
	}
	if prefix.Legacy != s.ReceiptDigest() {
		return errors.New("主备快照与本地共同历史不一致")
	}
	var full string
	var n, verified int64
	if e := s.ReadDB.QueryRow("SELECT full_hash,n,verified FROM receipt_seal WHERE id=1 AND dirty=0").Scan(&full, &n, &verified); e != nil {
		return e
	}
	if n == verified && prefix.Count == prefix.Verified && full != prefix.Full {
		return errors.New("主备历史回执身份或请求指纹冲突")
	}
	return nil
}

// ValidateDisk 核对同一事务内的业务表、数据摘要和已提交位置，不重载内存。
func (s *Store) ValidateDisk(ctx context.Context) error {
	return VerifyDatabase(ctx, s.ReadDB, "business")
}

// VerifyDatabase 在只读事务内核对库类型、结构日志与业务提交位置。可直接检查在线备份副本。
func VerifyDatabase(ctx context.Context, db *sql.DB, name string) error {
	app := map[string]int{"business": businessID, "audit": auditID, "raft": raftID}[name]
	if app == 0 {
		return ErrStorageMismatch
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	legacy, err := inspectSchema(tx, app)
	if err != nil {
		return err
	}
	if legacy {
		return ErrStorageMismatch
	}
	if app != businessID {
		return nil
	}
	st, err := readState(tx)
	if err != nil {
		return err
	}
	if _, _, err = readApplied(tx, st); err != nil {
		return err
	}
	return nil
}
