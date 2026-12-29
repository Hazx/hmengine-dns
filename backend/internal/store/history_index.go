// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

func ensureHistoryIndex(db *sql.DB, source string) error {
	if source != "events" && source != "outbox" {
		return errors.New("无效的审计来源")
	}
	for _, name := range []string{"record", "common", "block", "routing", "zone", "view", "policy"} {
		if err := ensureEventIndex(db, source, name); err != nil {
			return err
		}
	}
	return nil
}

// 两个库各自维护索引。表名和来源只取自上方固定枚举。已有的域名索引不再回填。
// 每对事件和条目只写入一行，包括改名、合并、增加和解除关联等情况。
func ensureEventIndex(db *sql.DB, source, name string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	table := name + "_events"
	var exists bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", table).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return tx.Commit()
	}
	if _, err = tx.Exec(`CREATE TABLE ` + table + `(
        event_id TEXT NOT NULL REFERENCES ` + source + `(id) ON DELETE CASCADE,
        record_id TEXT NOT NULL, time INTEGER NOT NULL, revision INTEGER NOT NULL,
        PRIMARY KEY(event_id,record_id)
    ) WITHOUT ROWID`); err != nil {
		return err
	}
	// 时间、版本和合并目标只提取一次，避免大批量变更的每一行都扫描整段 JSON。
	indexRows := func(row string) string {
		from, join := "", ""
		if row == "src" {
			from = " FROM " + source + " AS src"
			join = " CROSS JOIN " + source + " AS src ON src.id=meta.event_id"
		}
		raw := "CAST(" + row + ".data AS TEXT)"
		fields := `(SELECT 'record' AS kind,'$.before.id' AS path UNION ALL SELECT 'record','$.after.id')`
		target, extra := "", ""
		if name == "zone" {
			fields = `(SELECT 'zone' AS kind,'$.before.id' AS path UNION ALL SELECT 'zone','$.after.id')`
			extra = ` UNION SELECT meta.event_id,'@deleted',meta.time,meta.revision FROM meta` + join + ` CROSS JOIN json_each(` + raw + `,'$.changes') AS change
 WHERE json_extract(change.value,'$.kind')='zone' AND json_extract(change.value,'$.before.id') IS NOT NULL AND json_extract(change.value,'$.after') IS NULL`
		}
		if name == "view" {
			fields = `(SELECT 'view' AS kind,'$.before.id' AS path UNION ALL SELECT 'view','$.after.id')`
			extra = ` UNION SELECT meta.event_id,'@deleted',meta.time,meta.revision FROM meta` + join + ` CROSS JOIN json_each(` + raw + `,'$.changes') AS change
 WHERE json_extract(change.value,'$.kind')='view' AND json_extract(change.value,'$.before.id') IS NOT NULL AND json_extract(change.value,'$.after') IS NULL`
		}
		if name == "policy" {
			fields = `(SELECT 'source_rule' AS kind,'$.before.id' AS path UNION ALL SELECT 'source_rule' AS kind,'$.after.id' AS path UNION ALL SELECT 'policy' AS kind,'$.before.id' AS path UNION ALL SELECT 'policy' AS kind,'$.after.id' AS path UNION ALL SELECT 'source_default' AS kind,'$.before.id' AS path UNION ALL SELECT 'source_default' AS kind,'$.after.id' AS path)`
			extra = ` UNION SELECT meta.event_id,'@deleted',meta.time,meta.revision FROM meta` + join + ` CROSS JOIN json_each(` + raw + `,'$.changes') AS change
 WHERE json_extract(change.value,'$.kind') IN ('source_rule','policy','source_default') AND json_extract(change.value,'$.before.id') IS NOT NULL AND json_extract(change.value,'$.after') IS NULL`
		}
		if name == "routing" {
			fields = `(SELECT 'group' AS kind,'$.before.id' AS path UNION ALL SELECT 'group','$.after.id'
 UNION ALL SELECT 'forward','$.before.id' UNION ALL SELECT 'forward','$.after.id'
 UNION ALL SELECT 'bootstrap_dns','$.kind')`
		}
		if name == "block" {
			fields = `(SELECT 'block' AS kind,'$.before.id' AS path UNION ALL SELECT 'block','$.after.id')`
		}
		if name == "common" {
			fields = `(SELECT 'common_record' AS kind,'$.before.id' AS path
                     UNION ALL SELECT 'common_record','$.after.id'
                     UNION ALL SELECT 'record','$.before.common_record_id'
                     UNION ALL SELECT 'record','$.after.common_record_id')`
			target = `,CASE WHEN json_extract(` + raw + `,'$.action')='common.merge'
                        THEN json_extract(` + raw + `,'$.common_target') END AS target`
			// 空 ID 是已保留业务版本的见证。按事件回查时检查版本连续性，再决定能否展示历史关联集。
			extra = ` UNION SELECT event_id,target,time,revision FROM meta WHERE coalesce(target,'')<>''
                    UNION SELECT event_id,'',time,revision FROM meta WHERE revision>0`
		}
		return `INSERT INTO ` + table + `(event_id,record_id,time,revision)
            WITH meta AS MATERIALIZED (
                SELECT ` + row + `.id AS event_id,coalesce(json_extract(` + raw + `,'$.time'),0) AS time,
                       coalesce(json_extract(` + raw + `,'$.revision'),0) AS revision` + target + from + `
            )
            SELECT DISTINCT meta.event_id,json_extract(change.value,side.path),meta.time,meta.revision
            FROM meta` + join + ` CROSS JOIN json_each(` + raw + `,'$.changes') AS change
            CROSS JOIN ` + fields + ` AS side
            WHERE json_extract(change.value,'$.kind')=side.kind
            AND coalesce(json_extract(change.value,side.path),'')<>''` + extra
	}
	for _, stmt := range []string{
		indexRows("src"),
		`CREATE INDEX ` + table + `_page ON ` + table + `(record_id,time DESC,revision DESC,event_id DESC)`,
		`CREATE TRIGGER ` + name + `_event_insert AFTER INSERT ON ` + source + ` BEGIN ` + indexRows("NEW") + `; END`,
		`CREATE TRIGGER ` + name + `_event_update AFTER UPDATE OF data ON ` + source + ` BEGIN
            DELETE FROM ` + table + ` WHERE event_id=OLD.id; ` + indexRows("NEW") + `; END`,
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

type historyView struct {
	db *sql.DB
	tx *sql.Tx
}

func (v *historyView) close() {
	_ = v.tx.Rollback()
	_ = v.db.Close()
}
func (s *Store) openHistory(ctx context.Context) (*historyView, error) {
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
	return &historyView{db, tx}, nil
}
func (s *Store) withHistory(ctx context.Context, fn func(*sql.Tx) error) error {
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
