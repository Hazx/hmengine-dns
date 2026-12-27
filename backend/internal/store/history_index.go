// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"time"
)

// 两个库各自维护引用索引。索引与事件同事务写入，源事件删除时级联清除。
// 改名前后的两条变更按记录 ID 和事件 ID 合并。历史库只在第一次建表时回填。
func ensureHistoryIndex(db *sql.DB, source string) error {
	if source != "events" && source != "outbox" {
		return errors.New("无效的审计来源")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='record_events')").Scan(&exists); err != nil {
		return err
	}
	if exists {
		return tx.Commit()
	}
	if _, err = tx.Exec(`CREATE TABLE record_events(
        event_id TEXT NOT NULL REFERENCES ` + source + `(id) ON DELETE CASCADE,
        record_id TEXT NOT NULL, time INTEGER NOT NULL, revision INTEGER NOT NULL,
        PRIMARY KEY(event_id,record_id)
    ) WITHOUT ROWID`); err != nil {
		return err
	}
	// 先按事件解析一次元数据。若在展开后的每行提取整份 JSON 的时间与版本，
	// 大批导入时会重复扫描大事件。回填也只暂存操作 ID 和两个数值。
	indexRows := func(row string) string {
		from, join := "", ""
		if row == "src" {
			from = " FROM " + source + " AS src"
			join = " CROSS JOIN " + source + " AS src ON src.id=meta.event_id"
		}
		raw := "CAST(" + row + ".data AS TEXT)"
		return `INSERT INTO record_events(event_id,record_id,time,revision)
            WITH meta AS MATERIALIZED (
                SELECT ` + row + `.id AS event_id,coalesce(json_extract(` + raw + `,'$.time'),0) AS time,
                       coalesce(json_extract(` + raw + `,'$.revision'),0) AS revision` + from + `
            )
            SELECT DISTINCT meta.event_id,json_extract(change.value,side.path),meta.time,meta.revision
            FROM meta` + join + ` CROSS JOIN json_each(` + raw + `,'$.changes') AS change
            CROSS JOIN (SELECT '$.before.id' AS path UNION ALL SELECT '$.after.id') AS side
            WHERE json_extract(change.value,'$.kind')='record'
            AND coalesce(json_extract(change.value,side.path),'')<>''`
	}
	for _, stmt := range []string{
		indexRows("src"),
		`CREATE INDEX record_events_page ON record_events(record_id,time DESC,revision DESC,event_id DESC)`,
		`CREATE TRIGGER record_event_insert AFTER INSERT ON ` + source + ` BEGIN ` + indexRows("NEW") + `; END`,
		`CREATE TRIGGER record_event_update AFTER UPDATE OF data ON ` + source + ` BEGIN
            DELETE FROM record_events WHERE event_id=OLD.id; ` + indexRows("NEW") + `; END`,
	} {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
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

func (s *Store) RecordHistory(ctx context.Context, id string, page int) ([]RecordVersion, error) {
	if page > 1000000 {
		return nil, errors.New("页码超出范围")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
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
	defer tx.Rollback()
	// 转存先写入 audit，再从 pending 删除。先固定 pending 的读取快照，避免恰好漏读。
	var found int
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pending.record_events WHERE record_id=?)", id).Scan(&found); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, recordHistoryPage, id, (max(page, 1)-1)*25)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := make([]RecordVersion, 0, 26)
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		v, err := readVersion(raw, id)
		if err != nil {
			return nil, err
		}
		if v.Before != nil || v.After != nil {
			versions = append(versions, v)
		}
	}
	return versions, rows.Err()
}
