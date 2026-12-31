// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var historyKinds = []string{"record", "common", "block", "routing", "zone", "view", "policy"}

// 只展开一次 changes。通过视图将去重后的对象键分派到各分页索引，无需写入暂存表。
// 空 common 键见证业务历史连续性，@deleted 用于回收站。
func historyFeed(input string) string {
	return `INSERT INTO history_feed(kind,event_id,record_id,time,revision)
 WITH src AS MATERIALIZED (
  SELECT id,CAST(data AS TEXT) AS body FROM (` + input + `) WHERE json_valid(CAST(data AS TEXT))
 ), meta AS MATERIALIZED (
  SELECT id,coalesce(json_extract(body,'$.time'),0) AS t,coalesce(json_extract(body,'$.revision'),0) AS rev,
   CASE WHEN json_extract(body,'$.action')='common.merge' THEN json_extract(body,'$.common_target') END AS target FROM src
 ), changes AS MATERIALIZED (
  SELECT src.id AS event_id,json_extract(j.value,'$.kind') AS k,
  json_extract(j.value,'$.before.id') AS b,json_extract(j.value,'$.after.id') AS a,
  json_extract(j.value,'$.before.common_record_id') AS cb,json_extract(j.value,'$.after.common_record_id') AS ca,
  coalesce(json_type(j.value,'$.after'),'null')='null' AS removed
  FROM src CROSS JOIN json_each(src.body,'$.changes') AS j WHERE j.type='object'
 ), keys AS (
  SELECT CASE k WHEN 'record' THEN 'record' WHEN 'common_record' THEN 'common' WHEN 'block' THEN 'block'
      WHEN 'view' THEN 'view' WHEN 'zone' THEN 'zone' WHEN 'policy' THEN 'policy' WHEN 'source_rule' THEN 'policy'
      WHEN 'source_default' THEN 'policy' WHEN 'group' THEN 'routing' WHEN 'forward' THEN 'routing' END AS kind,event_id,
      CASE side WHEN 0 THEN b ELSE a END AS obj FROM changes CROSS JOIN (SELECT 0 AS side UNION ALL SELECT 1)
  UNION ALL SELECT 'common',event_id,cb FROM changes WHERE k='record'
  UNION ALL SELECT 'common',event_id,ca FROM changes WHERE k='record'
  UNION ALL SELECT 'routing',event_id,'bootstrap_dns' FROM changes WHERE k='bootstrap_dns'
  UNION ALL SELECT 'common',id,target FROM meta
  UNION ALL SELECT CASE WHEN k IN ('zone','view') THEN k ELSE 'policy' END,event_id,'@deleted'
    FROM changes WHERE k IN ('zone','view','source_rule','source_default','policy') AND b IS NOT NULL AND removed
 )
 SELECT DISTINCT kind,event_id,obj,t,rev FROM keys JOIN meta ON meta.id=keys.event_id
 WHERE kind IS NOT NULL AND coalesce(obj,'')<>''
 UNION ALL SELECT 'common',id,'',t,rev FROM meta WHERE rev>0;`
}

func ensureHistoryIndex(db *sql.DB, source string) error {
	return rebuildHistory(context.Background(), db, source, false)
}

func rebuildHistory(ctx context.Context, db *sql.DB, source string, force bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = buildHistory(ctx, tx, source, force); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for {
		done, err := repairHistoryBatch(ctx, db, source)
		if err != nil || done {
			return err
		}
	}
}

func buildHistory(ctx context.Context, tx *sql.Tx, source string, force bool) error {
	if source != "outbox" && source != "events" {
		return errors.New("无效的审计来源")
	}
	var expected []string
	for _, k := range historyKinds {
		expected = append(expected, k+"_events", k+"_events_page", k+"_event_insert", k+"_event_update")
	}
	run := func(sql string) error { _, e := tx.ExecContext(ctx, sql); return e }
	if err := run("CREATE TABLE IF NOT EXISTS history_repair(id INTEGER PRIMARY KEY, cursor TEXT NOT NULL)"); err != nil {
		return err
	}
	var n, v2, old int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name IN ('"+strings.Join(expected, "','")+"')").Scan(&n); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name IN ('history_feed','history_v2_insert','history_v2_update')").Scan(&v2); err != nil {
		return err
	}
	if n == len(expected) && v2 == 3 && !force {
		return nil
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND tbl_name=? AND name IN ('"+strings.Join(expected, "','")+"')", source).Scan(&old); err != nil {
		return err
	}
	// 旧七组索引语义不变，完整时仅切换触发器，避免重扫历史原文。
	legacy := n == len(expected) && v2 == 0 && old == 2*len(historyKinds)
	if err := run(`DROP TRIGGER IF EXISTS history_v2_insert; DROP TRIGGER IF EXISTS history_v2_update;
 DROP VIEW IF EXISTS history_feed;
 CREATE VIEW history_feed(kind,event_id,record_id,time,revision) AS SELECT NULL,NULL,NULL,NULL,NULL WHERE 0;`); err != nil {
		return err
	}
	for _, k := range historyKinds {
		table := k + "_events"
		if err := run(`DROP TRIGGER IF EXISTS ` + k + `_event_insert; DROP TRIGGER IF EXISTS ` + k + `_event_update;
    CREATE TABLE IF NOT EXISTS ` + table + `(
    event_id TEXT NOT NULL REFERENCES ` + source + `(id) ON DELETE CASCADE,
    record_id TEXT NOT NULL,time INTEGER NOT NULL,revision INTEGER NOT NULL,
    PRIMARY KEY(event_id,record_id)) WITHOUT ROWID;
    CREATE INDEX IF NOT EXISTS ` + table + `_page ON ` + table + `(record_id,time DESC,revision DESC,event_id DESC);
    CREATE TRIGGER ` + k + `_event_insert INSTEAD OF INSERT ON history_feed WHEN NEW.kind='` + k + `' BEGIN
      INSERT INTO ` + table + ` VALUES(NEW.event_id,NEW.record_id,NEW.time,NEW.revision); END;
    CREATE TRIGGER ` + k + `_event_update BEFORE UPDATE OF data ON ` + source + ` BEGIN
      DELETE FROM ` + table + ` WHERE event_id=OLD.id; END;`); err != nil {
			return err
		}
	}
	body := historyFeed("SELECT NEW.id AS id,NEW.data AS data")
	if err := run("CREATE TRIGGER history_v2_insert AFTER INSERT ON " + source + " BEGIN " + body + " END;" +
		"CREATE TRIGGER history_v2_update AFTER UPDATE OF data ON " + source + " BEGIN " + body + " END;"); err != nil {
		return err
	}
	if legacy && !force {
		return nil
	}
	return run("INSERT OR REPLACE INTO history_repair VALUES(1,'')")
}

// 原文、抽取和游标推进使用同一个短事务。修复中断会在下次打开时从已提交位置续接；
// 新增和变更仍由触发器维护，分页读取不会看到单批替换的中间状态。
func repairHistoryBatch(ctx context.Context, db *sql.DB, source string) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	cursor := ""
	err = tx.QueryRowContext(ctx, "SELECT cursor FROM history_repair WHERE id=1").Scan(&cursor)
	if err == sql.ErrNoRows {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,length(data) FROM "+source+" WHERE id>? ORDER BY id LIMIT 128", cursor)
	if err != nil {
		return false, err
	}
	last := cursor
	total := 0
	for rows.Next() {
		var size int
		if err = rows.Scan(&last, &size); err != nil {
			rows.Close()
			return false, err
		}
		total += size
		if total >= 4<<20 {
			break
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if last == cursor {
		if _, err = tx.ExecContext(ctx, "DELETE FROM history_repair WHERE id=1"); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	for _, k := range historyKinds {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+k+"_events WHERE event_id>? AND event_id<=?", cursor, last); err != nil {
			return false, err
		}
	}
	stmt := historyFeed("SELECT id,data FROM " + source + " WHERE id>? AND id<=?")
	if _, err = tx.ExecContext(ctx, stmt, cursor, last); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE history_repair SET cursor=? WHERE id=1", last); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

func (s *Store) RebuildAuditIndexes(ctx context.Context, kind string) error {
	if !s.rebuilding.CompareAndSwap(false, true) {
		return errors.New("索引正在重建")
	}
	defer s.rebuilding.Store(false)
	switch kind {
	case "business":
		if err := rebuildHistory(ctx, s.DB, "outbox", true); err != nil {
			return err
		}
		return s.repairQueue(ctx)
	case "audit":
		if err := rebuildHistory(ctx, s.Audi, "events", true); err != nil {
			return err
		}
		return s.refreshCatalog(ctx, true)
	default:
		return errors.New("未知的索引来源")
	}
}

// 分页仅合并索引列，最后读取本页及下一页的首项。转存期间同一操作只取待转存副本。
// 查询使用独立只读连接，不占用业务写入连接，也不执行跨库写事务。
const recordHistoryPage = `WITH page AS MATERIALIZED (
    SELECT event_id,time,revision FROM pending.record_events WHERE record_id=?1
    UNION ALL
    SELECT a.event_id,a.time,a.revision FROM audit.record_events a
        WHERE a.record_id=?1 AND NOT EXISTS (
            SELECT 1 FROM pending.record_events p WHERE p.event_id=a.event_id AND p.record_id=a.record_id
        )
    ORDER BY time DESC,revision DESC,event_id DESC LIMIT 26 OFFSET ?2
)
SELECT coalesce(p.data,a.data) FROM page
LEFT JOIN pending.outbox p ON p.id=page.event_id
LEFT JOIN audit.events a ON a.id=page.event_id
ORDER BY page.time DESC,page.revision DESC,page.event_id DESC`

type historyView struct {
	db   *sql.DB
	tx   *sql.Tx
	stop func()
}

func (v *historyView) close() {
	_ = v.tx.Rollback()
	_ = v.db.Close()
	v.stop()
}
func (s *Store) openHistory(ctx context.Context) (*historyView, error) {
	if s.AuditUnavailable() {
		return nil, s.AuditOpenError()
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "PRAGMA busy_timeout="+strconv.FormatInt(s.Storage.BusyTimeout.Milliseconds(), 10)); err != nil {
		return nil, err
	}
	readOnly := func(file string) string {
		path := url.URL{Path: filepath.ToSlash(filepath.Join(s.historyDir, file))}
		return "file:" + path.EscapedPath() + "?mode=ro"
	}
	if _, err = db.ExecContext(ctx, "ATTACH DATABASE ? AS pending", readOnly("business.db")); err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, "ATTACH DATABASE ? AS audit", readOnly("audit.db")); err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	// 转存先写入 audit，再从 pending 删除。先固定 pending 的读取快照，避免恰好漏读。
	var found int
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pending.outbox)").Scan(&found); err != nil {
		return nil, err
	}

	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM audit.events)").Scan(&found); err != nil {
		return nil, err
	}
	started := time.Now()
	slow := sync.OnceFunc(func() { s.slowHistory.Add(1) })
	timer := time.AfterFunc(time.Second, slow)
	return &historyView{db, tx, func() {
		timer.Stop()
		if time.Since(started) >= time.Second {
			slow()
		}
	}}, nil
}
func (s *Store) withHistory(ctx context.Context, fn func(*sql.Tx) error) error {
	// 管理历史查询单独限流，不占用高可用快照的读取名额。
	select {
	case s.historyReaders <- struct{}{}:
		defer func() { <-s.historyReaders }()
	case <-ctx.Done():
		return ctx.Err()
	}
	v, err := s.openHistory(ctx)
	if err != nil {
		return err
	}
	defer v.close()
	return fn(v.tx)
}

func (s *Store) historyPage(ctx context.Context, id string, page int, kind string, visit func([]byte) error) error {
	if page > 1000000 || id == "" {
		return errors.New("无效的历史记录 ID 或页码")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := recordHistoryPage
	switch kind {
	case "common", "block", "routing", "zone", "view", "policy":
		query = strings.ReplaceAll(query, "record_events", kind+"_events")
	case "record":
	default:
		return errors.New("未知的历史索引类型")
	}
	return s.withHistory(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, id, (max(page, 1)-1)*25)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				return err
			}
			if err = visit(raw); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

func (s *Store) RecordHistory(ctx context.Context, id string, page int) ([]RecordVersion, error) {
	versions := make([]RecordVersion, 0, 26)
	err := s.historyPage(ctx, id, page, "record", func(raw []byte) error {
		v, err := readVersion(raw, id)
		if err != nil {
			return err
		}
		if v.Before != nil || v.After != nil {
			versions = append(versions, v)
		}
		return nil
	})
	return versions, err
}
