// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hmengine-dns/backend/internal/audit"
)

// 业务版本只由已提交的业务事件携带，控制指令即使与业务同名也不能进入复制快照。
func Summarize(raw []byte) (audit.Row, error) {
	var ev struct {
		ID, Actor, Action, Result, Executor, Origin, Related, Risk string
		Time                                                       int64
		Revision                                                   uint64
		DNS                                                        *uint64 `json:"dns_revision"`
		Affected                                                   int     `json:"affected_records"`
		Changes                                                    []audit.Change
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return audit.Row{}, err
	}
	digest := sha256.Sum256(raw)
	row := audit.Row{ID: ev.ID, At: ev.Time * 1000, Actor: ev.Actor, Action: ev.Action, Result: ev.Result, Revision: ev.Revision, DNS: ev.DNS, Affected: ev.Affected, Node: ev.Executor, Hash: hex.EncodeToString(digest[:]), Source: ev.Origin, Related: ev.Related, Risk: ev.Risk}
	if row.Actor == "system" && row.Source == "" {
		row.Source = "system"
	}
	if row.Revision > 0 {
		row.Category, _, _ = strings.Cut(ev.Action, ".")
		row.Describe(ev.Changes)
		if row.Action == "state.replace" && strings.HasPrefix(row.ID, "recycle-") && row.Actor == "system" {
			row.Action = "recycle.cleanup"
			row.Object = "回收站"
			row.Source = "system"
		}
	} else {
		row.Category = "node"
		if strings.HasPrefix(ev.Action, "pair.switch.") {
			row.Action = "switch"
		}
		if row.Action == "maintenance.resume" {
			row.Source = "auto"
		}
		if row.Risk == "" {
			row.Risk = audit.Risk(row.Action, 0)
		}
	}
	switch row.Result {
	case "success", "failed", "unknown", "running", "timeout", "skipped", "denied":
	case "partial":
		row.Result = "unknown"
	case "requested":
		row.Result = "running"
	case "":
		row.Result = "unknown"
	default:
		row.Result = "failed"
	}
	return row, nil
}

const insertCatalog = "INSERT OR REPLACE INTO audit_catalog(id,at,actor,category,object,revision,summary,action,result,risk,source,affected,bytes,protected) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)"

func putCatalog(stmt *sql.Stmt, r audit.Row, size int) error {
	summary, err := json.Marshal(r)
	if err != nil {
		return err
	}
	hold := r.Revision == 0 && (r.Result == "running" || r.Result == "unknown" || r.Result == "timeout")
	_, err = stmt.Exec(r.ID, r.At, r.Actor, r.Category, r.Object, r.Revision, summary, r.Action, r.Result, r.Risk, r.Source, max(r.Affected, r.Count), size, hold)
	return err
}

func (s *Store) initCatalog() error {
	if err := ensureHistoryIndex(s.Audi, "events"); err != nil {
		return err
	}
	return s.refreshCatalog(context.Background(), false)
}

func (s *Store) refreshCatalog(ctx context.Context, force bool) error {
	tx, err := s.Audi.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var triggers int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name IN ('catalog_delete','catalog_update')").Scan(&triggers); err != nil {
		return err
	}
	if err = ensureCatalog(tx); err != nil {
		return err
	}
	if force || triggers != 2 {
		if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO history_repair VALUES(2,'')"); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// 摘要按 256 条或 4 MB 一批更新。完整重建可断点续接，原有可用摘要保留到当前批次提交。
	cursor := ""
	for {
		tx, e := s.Audi.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		n, e := fillCatalog(ctx, tx, &cursor)
		if e != nil {
			tx.Rollback()
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		if n == 0 {
			return nil
		}
	}
}

func ensureCatalog(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS audit_catalog(id TEXT PRIMARY KEY,at INTEGER NOT NULL,actor TEXT NOT NULL,category TEXT NOT NULL,object TEXT NOT NULL,revision INTEGER NOT NULL,summary BLOB NOT NULL);`)
	if err != nil {
		return err
	}
	// 新列都带默认值，旧格式的归档程序仍可写入，重开时补齐元数据。
	for _, field := range []string{"action", "result", "risk", "source", "affected", "bytes", "protected"} {
		var exists bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('audit_catalog') WHERE name=?)", field).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		typ := " TEXT NOT NULL DEFAULT ''"
		if field == "affected" || field == "bytes" || field == "protected" {
			typ = " INTEGER NOT NULL DEFAULT 0"
		}
		if _, err = tx.Exec("ALTER TABLE audit_catalog ADD COLUMN " + field + typ); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`
 CREATE INDEX IF NOT EXISTS audit_at ON audit_catalog(at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS audit_actor ON audit_catalog(actor,at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS audit_category ON audit_catalog(category,at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS audit_object ON audit_catalog(object,at DESC);
 CREATE INDEX IF NOT EXISTS audit_revision ON audit_catalog(revision);
 CREATE INDEX IF NOT EXISTS audit_result ON audit_catalog(result,at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS audit_risk ON audit_catalog(risk,at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS audit_action ON audit_catalog(action,at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS audit_retire ON audit_catalog(protected,at,id,bytes);
 CREATE TRIGGER IF NOT EXISTS catalog_delete AFTER DELETE ON events BEGIN DELETE FROM audit_catalog WHERE id=old.id; END;
 CREATE TRIGGER IF NOT EXISTS catalog_update AFTER UPDATE ON events BEGIN DELETE FROM audit_catalog WHERE id=old.id; END;
 DELETE FROM audit_catalog WHERE NOT EXISTS(SELECT 1 FROM events WHERE id=audit_catalog.id);`)
	return err
}

func fillCatalog(ctx context.Context, tx *sql.Tx, cursor *string) (int, error) {
	err := tx.QueryRowContext(ctx, "SELECT cursor FROM history_repair WHERE id=2").Scan(cursor)
	repair := err == nil
	condition := ""
	if err == sql.ErrNoRows {
		condition = " AND NOT EXISTS(SELECT 1 FROM audit_catalog c WHERE c.id=e.id AND c.bytes>0)"
	} else if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,data FROM events e WHERE e.id>?"+condition+" ORDER BY e.id LIMIT 256", *cursor)
	if err != nil {
		return 0, err
	}
	var batch []auditWork
	size := 0
	for rows.Next() {
		var x auditWork
		if err = rows.Scan(&x.id, &x.raw); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, x)
		*cursor = x.id
		size += len(x.raw)
		if size > 4<<20 {
			break
		}
	}
	err = rows.Err()
	rows.Close()
	if err == nil && repair {
		if len(batch) == 0 {
			_, err = tx.ExecContext(ctx, "DELETE FROM history_repair WHERE id=2")
		} else {
			_, err = tx.ExecContext(ctx, "UPDATE history_repair SET cursor=? WHERE id=2", *cursor)
		}
	}
	if err != nil || len(batch) == 0 {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, insertCatalog)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, x := range batch {
		r, e := Summarize(x.raw)
		if e != nil {
			return 0, e
		}
		if r.ID != x.id {
			return 0, errors.New("审计事件标识与原文不匹配")
		}
		if e = putCatalog(stmt, r, len(x.raw)); e != nil {
			return 0, e
		}
	}
	return len(batch), nil
}

func (s *Store) saveEvent(ev Event, raw []byte, update bool) error {
	tx, err := s.Audi.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var res sql.Result
	if update {
		var previous []byte
		if err = tx.QueryRow("SELECT data FROM events WHERE id=?", ev.ID).Scan(&previous); err != nil {
			return err
		}
		var old Event
		if json.Unmarshal(previous, &old) != nil || old.Revision != 0 || old.ID != ev.ID || old.Actor != ev.Actor ||
			old.Action != ev.Action || old.Fingerprint != ev.Fingerprint || old.Time != ev.Time {
			return errors.New("节点操作与登记依据不一致")
		}
		if bytes.Equal(previous, raw) {
			return nil
		}
		if old.Result != "requested" && old.Result != "running" && old.Result != "unknown" && old.Result != "partial" {
			return errors.New("节点操作已有最终结果")
		}
		if ev.Result == "requested" && !strings.HasPrefix(ev.Action, "pair.switch.") {
			return errors.New("不能回退节点操作状态")
		}
		res, err = tx.Exec("UPDATE events SET data=? WHERE id=? AND data=?", raw, ev.ID, previous)
	} else {
		res, err = tx.Exec("INSERT INTO events(id,time,data) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING", ev.ID, ev.Time, raw)
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("节点操作标识已使用或状态已变化，请核对原回执")
	}
	stmt, err := tx.Prepare(insertCatalog)
	if err != nil {
		return err
	}
	row, err := Summarize(raw)
	if err != nil {
		return err
	}
	if err = putCatalog(stmt, row, len(raw)); err != nil {
		return err
	}
	return tx.Commit()
}

// 容量按原文字节计算，空闲页由 SQLite 复用。限定每轮删除量，不能为满足配额删除未决指令。
func (s *Store) pruneAudit(retention time.Duration) error {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	tx, err := s.Audi.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	var size int64
	if err = tx.QueryRow("SELECT count(*),coalesce(sum(bytes),0) FROM audit_catalog").Scan(&n, &size); err != nil {
		return err
	}
	cap := StorageBytes(s.Storage.AuditMaxSize)
	deadline := time.Now().Add(-retention).UnixMilli()
	rows, err := tx.Query("SELECT id,at,bytes FROM audit_catalog WHERE protected=0 ORDER BY at,id LIMIT 1000")
	if err != nil {
		return err
	}
	var ids []any
	for rows.Next() {
		var id string
		var at, b int64
		if err = rows.Scan(&id, &at, &b); err != nil {
			rows.Close()
			return err
		}
		if at >= deadline && n <= s.MaxEvents && (cap <= 0 || size <= cap) {
			break
		}
		n--
		size -= b
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		if _, err = tx.Exec("DELETE FROM events WHERE id IN (?"+strings.Repeat(",?", len(ids)-1)+")", ids...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type AuditBatch struct {
	Rows   []audit.Row `json:"rows"`
	More   bool        `json:"more"`
	At     int64       `json:"at"`
	Cursor string      `json:"cursor"`
}

// 跨库只读快照先固定待转存侧。在同一秒发生的多项变更按 ID 继续读取。
func (s *Store) AuditRows(ctx context.Context, q audit.Query) (out AuditBatch, err error) {
	limit := min(4096, max(1, q.Limit))
	f := q.Filter
	err = s.withHistory(ctx, func(tx *sql.Tx) error {
		cond := "c.at>=?"
		args := []any{f.From}
		if f.To > 0 {
			cond += " AND c.at<=?"
			args = append(args, f.To)
		}
		if q.Cursor != "" {
			cond += " AND (c.at,c.id)<(?,?)"
			args = append(args, q.At, q.Cursor)
		}
		if f.Actor != "" {
			cond += " AND c.actor=?"
			args = append(args, f.Actor)
		}
		if f.Category != "" {
			cond += " AND c.category=?"
			args = append(args, f.Category)
		}
		if f.Low != nil {
			cond += " AND c.revision>=?"
			args = append(args, *f.Low)
		}
		if f.High != nil {
			cond += " AND c.revision<=?"
			args = append(args, *f.High)
		}
		for _, pair := range [][2]string{{"risk", f.Risk}, {"source", f.Source}, {"result", f.Result}} {
			if pair[1] == "" {
				continue
			}
			if pair[0] == "result" && pair[1] == "errors" {
				cond += " AND c.result IN ('failed','denied','timeout')"
				continue
			}
			cond += " AND c." + pair[0] + "=?"
			args = append(args, pair[1])
		}
		if f.Action != "" {
			cond += " AND (c.action=? OR substr(c.action,-length(?)-1)='.'||?)"
			args = append(args, f.Action, f.Action, f.Action)
		}
		if f.Min != nil {
			cond += " AND c.affected>=?"
			args = append(args, *f.Min)
		}
		if f.Max != nil {
			cond += " AND c.affected<=?"
			args = append(args, *f.Max)
		}
		needle := strings.ToLower(strings.TrimSpace(f.Search))
		if needle != "" {
			cond += " AND (instr(lower(CAST(c.summary AS TEXT)),?)>0 OR EXISTS(SELECT 1 FROM audit.events e WHERE e.id=c.id AND instr(lower(CAST(e.data AS TEXT)),?)>0))"
			args = append(args, needle, needle)
		}
		query := "SELECT c.id,c.at,c.summary,0 FROM audit.audit_catalog c WHERE " + cond + " AND NOT EXISTS(SELECT 1 FROM pending.audit_queue p WHERE p.id=c.id AND p.retries=0) UNION ALL SELECT q.id,q.at,p.data,1 FROM pending.audit_queue q JOIN pending.outbox p ON p.id=q.id WHERE q.at>=? AND (q.retries=0 OR NOT EXISTS(SELECT 1 FROM audit.audit_catalog c WHERE c.id=q.id))"
		args = append(args, f.From)
		if f.To > 0 {
			query += " AND q.at<=?"
			args = append(args, f.To)
		}
		if q.Cursor != "" {
			query += " AND (q.at,q.id)<(?,?)"
			args = append(args, q.At, q.Cursor)
		}
		query += " ORDER BY 2 DESC,1 DESC"
		rows, e := tx.QueryContext(ctx, query, args...)
		if e != nil {
			return e
		}
		defer rows.Close()
		bytes := 0
		for rows.Next() {
			var data []byte
			var pending bool
			var id string
			var at int64
			if e = rows.Scan(&id, &at, &data, &pending); e != nil {
				return e
			}
			var r audit.Row
			if pending {
				r, e = Summarize(data)
				if e != nil || r.ID != id {
					continue
				}
				if needle != "" && !strings.Contains(strings.ToLower(string(data)), needle) && !strings.Contains(r.Searchable(), needle) {
					continue
				}
				r.Pending = true
			} else {
				e = json.Unmarshal(data, &r)
			}
			if e != nil {
				return e
			}
			if !f.Match(r) {
				continue
			}
			if len(out.Rows) >= limit || bytes >= 5<<20 {
				out.More = true
				break
			}
			out.Rows = append(out.Rows, r)
			out.Cursor = id
			out.At = at
			if pending {
				bytes += 2048
			} else {
				bytes += len(data)
			}
		}
		return rows.Err()
	})
	return
}

// 正常重叠以待转存副本为准。隔离后如有同 ID 的旧原件，保留其查询、明细和导出入口。
// 冲突不会授予任一副本恢复资格，重试不覆盖同 ID 的不同原件。
const usePendingOriginal = `NOT EXISTS(SELECT 1 FROM pending.audit_queue q
 WHERE q.id=?1 AND q.retries>0 AND EXISTS(SELECT 1 FROM audit.audit_catalog c WHERE c.id=q.id))`
const auditOriginal = "SELECT data FROM pending.outbox WHERE id=?1 AND " + usePendingOriginal +
	" UNION ALL SELECT data FROM audit.events WHERE id=?1 LIMIT 1"

func (s *Store) AuditItem(ctx context.Context, id, hash string) (Event, []audit.Change, error) {
	ev, changes, _, err := s.AuditDetail(ctx, id, hash)
	return ev, changes, err
}
func (s *Store) AuditDetail(ctx context.Context, id, hash string) (Event, []audit.Change, bool, error) {
	current := false
	var ev Event
	var detail struct{ Changes []audit.Change }
	err := s.withHistory(ctx, func(tx *sql.Tx) error {
		var raw []byte
		if e := tx.QueryRowContext(ctx, auditOriginal, id).Scan(&raw); e != nil {
			return errors.New("审计事件不存在、正在转存或已过保留期")
		}
		sum := sha256.Sum256(raw)
		if hash == "" || hex.EncodeToString(sum[:]) != hash {
			return errors.New("事件内容发生变化，请刷新")
		}
		// 明细字段使用 RawMessage，避免将业务 ID 或时间转换为浮点数。
		if e := json.Unmarshal(raw, &detail); e != nil {
			return e
		}
		var base struct {
			ID, Actor, Action, Detail, Result string
			Time                              int64
			Revision                          uint64
		}
		if e := json.Unmarshal(raw, &base); e != nil {
			return e
		}
		if base.ID != id {
			return errors.New("审计事件标识不一致")
		}
		if base.Revision > 0 && base.Result == "success" {
			var e error
			current, e = branchMatches(ctx, tx, id, base.Actor, base.Revision)
			if e != nil {
				return e
			}
		}
		ev = Event{ID: base.ID, Actor: base.Actor, Action: base.Action, Detail: base.Detail, Result: base.Result, Time: base.Time, Revision: base.Revision}
		return nil
	})
	return ev, detail.Changes, current, err
}
func (s *Store) AuditInfo(ctx context.Context) (map[string]any, error) {
	var count int
	var first, last int64
	if e := s.withHistory(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT count(*),coalesce(min(at),0),coalesce(max(at),0) FROM audit.audit_catalog").Scan(&count, &first, &last)
	}); e != nil {
		return nil, e
	}
	var size int64
	for _, suffix := range []string{"", "-wal"} {
		if fi, e := os.Stat(filepath.Join(s.historyDir, "audit.db"+suffix)); e == nil {
			size += fi.Size()
		}
	}
	pending, e := s.Pending()
	m := map[string]any{"bytes": size, "count": count, "first": first, "last": last, "pending": pending, "max_pending": s.MaxPending, "max_entries": s.MaxEvents, "last_cleanup": s.LastCleanup.Load(), "now": time.Now().UnixMilli()}
	if a := s.AuditError.Load(); a != nil {
		m["transfer_error"] = *a
	}
	if a := s.CleanupError.Load(); a != nil {
		m["cleanup_error"] = *a
	}
	if e == nil {
		m["queue"], e = s.QueueStatus(ctx)
	}
	return m, e
}

func (s *Store) AuditSummary(ctx context.Context, id string) (audit.Row, error) {
	var row audit.Row
	e := s.withHistory(ctx, func(tx *sql.Tx) error {
		var raw []byte
		var pending bool
		err := tx.QueryRowContext(ctx, "SELECT data,1 FROM pending.outbox WHERE id=?1 AND "+usePendingOriginal+" UNION ALL SELECT summary,0 FROM audit.audit_catalog WHERE id=?1 LIMIT 1", id).Scan(&raw, &pending)
		if err != nil {
			return err
		}
		if !pending {
			return json.Unmarshal(raw, &row)
		}
		row, err = Summarize(raw)
		return err
	})
	return row, e
}

// 导出不读取现行配置。限定单次取数，调用方仅对省略的大事件按页补充。
func (s *Store) AuditExport(ctx context.Context, keys map[string]string) (map[string]json.RawMessage, error) {
	if len(keys) > 256 {
		return nil, errors.New("每批至多 256 个事件")
	}
	out := map[string]json.RawMessage{}
	err := s.withHistory(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, auditOriginal)
		if err != nil {
			return err
		}
		defer stmt.Close()
		size := 0
		for id, hash := range keys {
			var raw []byte
			if err = stmt.QueryRowContext(ctx, id).Scan(&raw); err != nil {
				if err == sql.ErrNoRows {
					continue
				}
				return err
			}
			sum := sha256.Sum256(raw)
			if hex.EncodeToString(sum[:]) != hash || len(raw) > 6<<20 {
				continue
			}
			out[id] = raw
			size += len(raw)
			if size >= 4<<20 {
				break
			}
		}
		return nil
	})
	return out, err
}
