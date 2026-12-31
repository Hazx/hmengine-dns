// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

type auditState struct {
	historyReaders chan struct{}
	slowHistory    atomic.Int64
	lastArchiveMS  atomic.Int64
	rebuilding     atomic.Bool
	drainMu        sync.Mutex
	archived       atomic.Int64
	failures       atomic.Int64
}

func (s *Store) SlowHistory() int64   { return s.slowHistory.Load() }
func (s *Store) LastArchiveMS() int64 { return s.lastArchiveMS.Load() }

// outbox 仍是唯一待归档原文。工作表只存有界元数据，跨版本快照继续使用原文。
// 每次接收快照时由接收方划入历史队列，不能消耗新操作的条数配额。
func (s *Store) initAuditQueue() error {
	s.historyReaders = make(chan struct{}, max(1, s.Storage.MaxReaders))
	if err := ensureHistoryIndex(s.DB, "outbox"); err != nil {
		return err
	}
	return s.repairQueue(context.Background())
}
func (s *Store) repairQueue(ctx context.Context) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS audit_queue(
 id TEXT PRIMARY KEY REFERENCES outbox(id) ON DELETE CASCADE,
 lane INTEGER NOT NULL DEFAULT 0, bytes INTEGER NOT NULL, queued INTEGER NOT NULL,
 at INTEGER NOT NULL DEFAULT 0, retries INTEGER NOT NULL DEFAULT 0,
 first_failure INTEGER NOT NULL DEFAULT 0, retry_at INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT ''
 ) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS audit_queue_usage(
 id INTEGER PRIMARY KEY CHECK(id=1),live INTEGER NOT NULL,backfill INTEGER NOT NULL,bytes INTEGER NOT NULL);
 CREATE TRIGGER IF NOT EXISTS queue_usage_insert AFTER INSERT ON audit_queue BEGIN
 UPDATE audit_queue_usage SET live=live+(NEW.lane=0),backfill=backfill+(NEW.lane=1),bytes=bytes+NEW.bytes WHERE id=1;
 END;
 CREATE TRIGGER IF NOT EXISTS queue_usage_update AFTER UPDATE OF lane,bytes ON audit_queue BEGIN
 UPDATE audit_queue_usage SET live=live+(NEW.lane=0)-(OLD.lane=0),backfill=backfill+(NEW.lane=1)-(OLD.lane=1),bytes=bytes+NEW.bytes-OLD.bytes WHERE id=1;
 END;
 CREATE TRIGGER IF NOT EXISTS queue_usage_delete AFTER DELETE ON audit_queue BEGIN
 UPDATE audit_queue_usage SET live=live-(OLD.lane=0),backfill=backfill-(OLD.lane=1),bytes=bytes-OLD.bytes WHERE id=1;
 END;
 CREATE INDEX IF NOT EXISTS audit_queue_next ON audit_queue(lane,retry_at,queued,id);
 CREATE INDEX IF NOT EXISTS audit_queue_failures ON audit_queue(first_failure,id) WHERE retries>0;
 CREATE INDEX IF NOT EXISTS audit_queue_queued ON audit_queue(queued);
 CREATE INDEX IF NOT EXISTS audit_queue_at ON audit_queue(at DESC,id DESC);
 CREATE TRIGGER IF NOT EXISTS queue_enqueue AFTER INSERT ON outbox BEGIN
 INSERT INTO audit_queue(id,bytes,queued,retry_at,at) VALUES(NEW.id,length(NEW.data),unixepoch(),unixepoch(),
 CASE WHEN json_valid(CAST(NEW.data AS TEXT)) THEN coalesce(json_extract(CAST(NEW.data AS TEXT),'$.time')*1000,0) ELSE 0 END);
 END;
 CREATE TRIGGER IF NOT EXISTS queue_replace AFTER UPDATE OF data ON outbox BEGIN
 UPDATE audit_queue SET bytes=length(NEW.data),at=CASE WHEN json_valid(CAST(NEW.data AS TEXT))
 THEN coalesce(json_extract(CAST(NEW.data AS TEXT),'$.time')*1000,0) ELSE 0 END,
 retries=0,first_failure=0,retry_at=0,error='' WHERE id=NEW.id;
 END;
 DELETE FROM audit_queue WHERE NOT EXISTS(SELECT 1 FROM outbox WHERE id=audit_queue.id);
 INSERT INTO audit_queue(id,bytes,queued,at)
 SELECT id,length(data),unixepoch(),CASE WHEN json_valid(CAST(data AS TEXT)) THEN coalesce(json_extract(CAST(data AS TEXT),'$.time')*1000,0) ELSE 0 END
 FROM outbox WHERE NOT EXISTS(SELECT 1 FROM audit_queue q WHERE q.id=outbox.id);
 INSERT OR REPLACE INTO audit_queue_usage SELECT 1,count(*) FILTER(WHERE lane=0),count(*) FILTER(WHERE lane=1),coalesce(sum(bytes),0) FROM audit_queue;`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MergeBackfill(tx *sql.Tx, id string, raw []byte) error {
	res, err := tx.Exec("INSERT INTO outbox(id,data) VALUES(?,?) ON CONFLICT(id) DO NOTHING", id, raw)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// 原有实时任务不得被降级。
		return mergePending(tx, id, raw)
	}
	_, err = tx.Exec("UPDATE audit_queue SET lane=1 WHERE id=?", id)
	return err
}

func (s *Store) Pending() (int, error) {
	var n int
	err := s.ReadDB.QueryRow("SELECT count(*) FROM outbox").Scan(&n)
	return n, err
}
func (s *Store) PendingLive() (int, error) {
	var n int
	err := s.ReadDB.QueryRow("SELECT live FROM audit_queue_usage WHERE id=1").Scan(&n)
	return n, err
}
func (s *Store) AuditPressure() error {
	if s.AuditUnavailable() {
		return errors.New("审计库不可用，暂停管理写入")
	}
	var live int
	var size int64
	if err := s.ReadDB.QueryRow("SELECT live,bytes FROM audit_queue_usage WHERE id=1").Scan(&live, &size); err != nil {
		return err
	}
	if live >= s.MaxPending {
		return errors.New("审计积压达到上限，暂停管理写入")
	}
	if cap := StorageBytes(s.Storage.AuditPendingMaxSize); cap > 0 && size >= cap {
		return errors.New("待归档审计容量达到上限，暂停管理写入")
	}
	return nil
}

func (s *Store) QueueStatus(ctx context.Context) (map[string]any, error) {
	var live, backfill, isolated int
	var size, oldest int64
	if err := s.ReadDB.QueryRowContext(ctx, `SELECT live,backfill,(SELECT count(*) FROM audit_queue WHERE retries>0),
 bytes,(SELECT coalesce(min(queued),0) FROM audit_queue) FROM audit_queue_usage WHERE id=1`).Scan(&live, &backfill, &isolated, &size, &oldest); err != nil {
		return nil, err
	}
	retry := []map[string]any{}
	if isolated > 0 {
		rows, err := s.ReadDB.QueryContext(ctx, "SELECT id,error,first_failure,retries,retry_at FROM audit_queue WHERE retries>0 ORDER BY first_failure,id LIMIT 50")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, msg string
			var first, next, n int64
			if err = rows.Scan(&id, &msg, &first, &n, &next); err != nil {
				return nil, err
			}
			retry = append(retry, map[string]any{"id": id, "error": msg, "first_failure": first, "retries": n, "retry_at": next})
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	return map[string]any{"live": live, "backfill": backfill, "isolated": isolated, "bytes": size, "oldest": oldest, "failures": s.failures.Load(), "archived": s.archived.Load(), "retry": retry,
		"warning":   live >= s.Storage.AuditPendingWarningEntries || isolated > 0,
		"max_bytes": StorageBytes(s.Storage.AuditPendingMaxSize)}, nil
}

type auditWork struct {
	id     string
	raw    []byte
	failed string
}

func (s *Store) RetryAudit(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("缺少隔离事件 ID")
	}
	return s.transfer(ctx, 0, id)
}
func (s *Store) Drain() error {
	ctx := context.Background()
	return errors.Join(s.transfer(ctx, 0, ""), s.transfer(ctx, 1, ""))
}

func (s *Store) transfer(ctx context.Context, lane int, id string) error {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	start := time.Now()
	limit := s.Storage.AuditBatchEntries
	if lane == 1 {
		limit = s.Storage.AuditBackfillBatchEntries
	}
	sizeLimit := StorageBytes(s.Storage.AuditBatchSize)
	stmt := `SELECT q.id,p.data FROM audit_queue q JOIN outbox p ON p.id=q.id WHERE `
	args := []any{lane, time.Now().Unix(), limit}
	if id == "" {
		stmt += "q.lane=? AND q.retry_at<=? ORDER BY q.retry_at,q.queued,q.id LIMIT ?"
	} else {
		stmt += "q.id=? AND q.retries>0"
		args = []any{id}
	}
	rows, err := s.ReadDB.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	var items []auditWork
	var size int64
	for rows.Next() {
		var x auditWork
		if err = rows.Scan(&x.id, &x.raw); err != nil {
			rows.Close()
			return err
		}
		size += int64(len(x.raw))
		if len(items) > 0 && sizeLimit > 0 && size > sizeLimit {
			break
		}
		items = append(items, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(items) == 0 {
		if id != "" {
			return errors.New("隔离事件不存在或已归档")
		}
		return nil
	}
	defer func() { s.lastArchiveMS.Store(time.Since(start).Milliseconds()) }()
	if err = s.archiveBatch(ctx, items); err != nil {
		s.failures.Add(1)
		return err
	}
	// 先提交审计库，后按原始内容回收业务库。第二步失败可按 ID 和原文重放。
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	reclaim, err := tx.PrepareContext(ctx, "DELETE FROM outbox WHERE id=? AND CAST(data AS BLOB)=?")
	if err != nil {
		return err
	}
	var archived, failed int64
	var isolated error
	for _, x := range items {
		var res sql.Result
		if x.failed != "" {
			res, err = tx.ExecContext(ctx, `UPDATE audit_queue SET error=?,retries=retries+1,
 first_failure=CASE WHEN retries=0 THEN unixepoch() ELSE first_failure END,
 retry_at=unixepoch()+min(3600,5 << min(retries,10))
 WHERE id=? AND EXISTS(SELECT 1 FROM outbox WHERE id=audit_queue.id AND CAST(data AS BLOB)=?)`, x.failed, x.id, x.raw)
		} else {
			res, err = reclaim.ExecContext(ctx, x.id, x.raw)
		}
		if err != nil {
			return err
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		if x.failed != "" && n > 0 {
			failed++
			isolated = errors.New(x.failed)
		} else {
			archived += n
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.archived.Add(archived)
	s.failures.Add(failed)
	return isolated
}

func (s *Store) archiveBatch(ctx context.Context, items []auditWork) error {
	tx, err := s.Audi.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	insert, err := tx.PrepareContext(ctx, "INSERT INTO events(id,time,data) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING")
	if err != nil {
		return err
	}
	catalog, err := tx.PrepareContext(ctx, insertCatalog)
	if err != nil {
		return err
	}
	for i := range items {
		x := &items[i]
		row, e := Summarize(x.raw)
		if e != nil || x.id == "" || row.ID != x.id || row.Revision == 0 || row.Actor == "" {
			x.failed = "待转存审计原文格式或身份异常，保留原件"
			continue
		}
		if _, e = tx.ExecContext(ctx, "SAVEPOINT archive_one"); e != nil {
			return e
		}
		r, e := insert.ExecContext(ctx, x.id, row.At/1000, x.raw)
		if e != nil {
			var coded interface{ Code() int }
			if !errors.As(e, &coded) || coded.Code()&255 != 19 {
				return e
			}
			// 仅隔离该事件上的约束冲突。磁盘、锁、架构等系统错误整批回滚重试。
			if _, e = tx.ExecContext(ctx, "ROLLBACK TO archive_one; RELEASE archive_one"); e != nil {
				return e
			}
			x.failed = "审计原文违反归档约束，保留待转存事件"
			continue
		}
		if _, e = tx.ExecContext(ctx, "RELEASE archive_one"); e != nil {
			return e
		}
		n, e := r.RowsAffected()
		if e != nil {
			return e
		}
		if n == 0 {
			var prior []byte
			if e = tx.QueryRowContext(ctx, "SELECT data FROM events WHERE id=?", x.id).Scan(&prior); e != nil {
				return e
			}
			if !bytes.Equal(prior, x.raw) {
				x.failed = "审计操作 ID 内容冲突，保留待转存事件"
				continue
			}
		}
		if err = putCatalog(catalog, row, len(x.raw)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) AuditLoop(stop <-chan struct{}, retention time.Duration) {
	if s.AuditUnavailable() {
		return
	}
	live := time.NewTicker(s.Storage.AuditFlushInterval)
	backfill := time.NewTicker(s.Storage.AuditBackfillInterval)
	clean := time.NewTicker(time.Minute)
	defer live.Stop()
	defer backfill.Stop()
	defer clean.Stop()
	var issues [2]error
	for {
		lane := 0
		select {
		case <-stop:
			return
		case <-live.C:
		case <-backfill.C:
			lane = 1
		case <-clean.C:
			if e := s.pruneAudit(retention); e != nil {
				msg := e.Error()
				s.CleanupError.Store(&msg)
			} else {
				s.CleanupError.Store(nil)
				s.LastCleanup.Store(time.Now().UnixMilli())
			}
			continue
		}
		issues[lane] = s.transfer(context.Background(), lane, "")
		if err := errors.Join(issues[0], issues[1]); err != nil {
			msg := err.Error()
			s.AuditError.Store(&msg)
		} else {
			s.AuditError.Store(nil)
		}
	}
}

// 节点指令只允许成功登记一次。重复请求在上层按原指纹查询回执，不可再次执行。
func (s *Store) LocalEvent(ev Event) error {
	var business bool
	if err := s.ReadDB.QueryRow("SELECT EXISTS(SELECT 1 FROM operations WHERE id=?1) OR EXISTS(SELECT 1 FROM outbox WHERE id=?1)", ev.ID).Scan(&business); err != nil {
		return err
	}
	if business {
		return errors.New("节点操作标识与业务审计冲突")
	}
	if ev.ID == "" || ev.Revision != 0 || ev.Action == "" {
		return errors.New("节点审计标识或版本无效")
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return s.saveEvent(ev, raw, false)
}
func (s *Store) FinishEvent(ev Event) error {
	if ev.ID == "" || ev.Revision != 0 || ev.Result == "" {
		return errors.New("节点操作标识、结果或版本无效")
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return s.saveEvent(ev, raw, true)
}
