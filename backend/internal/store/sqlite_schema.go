// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
)

// 每个文件独立提交结构、数据、版本及迁移依据。升级途中退出时只重试旧版本。
const (
	businessID    = 0x48444231
	auditID       = 0x48444131
	raftID        = 0x48445231
	schemaVersion = 1
)

const businessDDL = `CREATE TABLE IF NOT EXISTS operation_actor(id TEXT PRIMARY KEY,actor TEXT NOT NULL,request_hash TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS recovery_conflicts(id TEXT NOT NULL,revision INTEGER NOT NULL,source TEXT NOT NULL,operation_hash TEXT NOT NULL,local_hash TEXT NOT NULL,remote_hash TEXT NOT NULL,local_data BLOB NOT NULL,remote_data BLOB NOT NULL,at INTEGER NOT NULL,selected INTEGER NOT NULL,PRIMARY KEY(id,revision,operation_hash,local_hash,remote_hash));
CREATE INDEX IF NOT EXISTS recovery_conflicts_selected ON recovery_conflicts(id,selected);
CREATE TABLE IF NOT EXISTS applied_state(id INTEGER PRIMARY KEY CHECK(id=1),data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS state(id INTEGER PRIMARY KEY CHECK(id=1),data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS operations(id TEXT PRIMARY KEY,hash TEXT NOT NULL,revision INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS operation_history ON operations(revision,id);
CREATE TABLE IF NOT EXISTS outbox(id TEXT PRIMARY KEY,data BLOB NOT NULL);
CREATE TABLE business_head(id INTEGER PRIMARY KEY CHECK(id=1),revision INTEGER NOT NULL,dns_revision INTEGER NOT NULL,digest TEXT NOT NULL);
CREATE TABLE storage_probe(id INTEGER PRIMARY KEY CHECK(id=1),at INTEGER NOT NULL);
INSERT INTO business_head VALUES(1,0,0,'');`

const auditDDL = `CREATE TABLE IF NOT EXISTS events(id TEXT PRIMARY KEY,time INTEGER NOT NULL,data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS events_time ON events(time);`
const raftDDL = `CREATE TABLE IF NOT EXISTS logs(idx INTEGER PRIMARY KEY,data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS stable(key BLOB PRIMARY KEY,value BLOB NOT NULL);`

func schemaDDL(app int) (name, ddl string) {
	switch app {
	case auditID:
		return "audit-events-v1", auditDDL
	case raftID:
		return "raft-log-v1", raftDDL
	}
	var result strings.Builder
	result.WriteString(businessDDL)
	for _, t := range objectTables {
		result.WriteString("CREATE TABLE IF NOT EXISTS " + t.name + "(position INTEGER PRIMARY KEY,id TEXT UNIQUE NOT NULL,data BLOB NOT NULL);")
		// 非正常路径直接修改任何对象都会使原摘要失效。正常写入先 CAS 取得该事务的写入资格，
		// 再改动各表，最后写入完整摘要，读事务始终看到同一版本。
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			result.WriteString("CREATE TRIGGER guard_" + t.name + "_" + op + " AFTER " + op + " ON " + t.name + " WHEN (SELECT digest FROM business_head WHERE id=1)<>'' BEGIN UPDATE business_head SET digest='' WHERE id=1; END;")
		}
	}
	result.WriteString("CREATE TRIGGER guard_state AFTER UPDATE ON state WHEN (SELECT digest FROM business_head WHERE id=1)<>'' BEGIN UPDATE business_head SET digest='' WHERE id=1; END;")
	return "business-objects-v1", result.String()
}

// 只接受未标注版本的已知旧结构或本程序支持的结构。缺表不应按空库补建。
func inspectSchema(tx *sql.Tx, app int) (bool, error) {
	var version, id int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return false, err
	}
	if err := tx.QueryRow("PRAGMA application_id").Scan(&id); err != nil {
		return false, err
	}
	if version == 0 && id == 0 {
		return true, nil
	}
	if id != app || version != schemaVersion {
		return false, fmt.Errorf("SQLite 文件类型或结构版本不兼容 (application_id=%d, user_version=%d)", id, version)
	}
	name, ddl := schemaDDL(app)
	var match bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=? AND name=? AND checksum=? AND finished_at>=started_at)", version, name, model.Hash(ddl)).Scan(&match); err != nil {
		return false, err
	}
	if !match {
		return false, errors.New("SQLite 结构迁移依据不匹配")
	}
	return false, nil
}

func migrateSQLite(tx *sql.Tx, app int, cfg StorageConfig, convert func() error) error {
	name, ddl := schemaDDL(app)
	start := time.Now().Unix()
	if _, err := tx.Exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,program_version TEXT NOT NULL,started_at INTEGER NOT NULL,finished_at INTEGER NOT NULL,checksum TEXT NOT NULL);" + ddl); err != nil {
		return err
	}
	if convert != nil {
		if err := convert(); err != nil {
			return err
		}
	}
	if err := requireRow(tx.Exec("INSERT INTO schema_migrations VALUES(?,?,?,?,?,?)", schemaVersion, name, cfg.ProgramVersion, start, max(start, time.Now().Unix()), model.Hash(ddl))); err != nil {
		return err
	}
	_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d;PRAGMA application_id=%d", schemaVersion, app))
	return err
}

func initializeAux(db *sql.DB, app int, cfg StorageConfig, allowEmpty bool) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	legacy, err := inspectSchema(tx, app)
	if err != nil {
		return err
	}
	var tables, events, raft int
	if err = tx.QueryRow("SELECT count(*),count(*) FILTER(WHERE name='events'),count(*) FILTER(WHERE name IN ('logs','stable')) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables, &events, &raft); err != nil {
		return err
	}
	ok := events == 1 && raft == 0
	query := "SELECT id,time,data FROM events LIMIT 0"
	if app == raftID {
		ok = events == 0 && raft == 2
		query = "SELECT idx,data,key,value FROM logs CROSS JOIN stable LIMIT 0"
	}
	if (!allowEmpty || tables != 0 || !legacy) && !ok {
		return errors.New("数据库必要表缺失或与当前用途不符")
	}
	if legacy {
		if err = migrateSQLite(tx, app, cfg, nil); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(query); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateObjects(tx *sql.Tx, hadState bool) error {
	var raw []byte
	if hadState {
		if err := tx.QueryRow("SELECT data FROM state WHERE id=1").Scan(&raw); err != nil {
			return fmt.Errorf("已有业务历史但主状态缺失，请核对完整备份: %w", err)
		}
	} else {
		var orphan bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM operations) OR EXISTS(SELECT 1 FROM domain_blocks) OR EXISTS(SELECT 1 FROM common_records) OR EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name IN ('node_binding','replica_meta','replica_log','events','stable','logs'))").Scan(&orphan); err != nil {
			return err
		}
		if orphan {
			return errors.New("已有业务历史但主状态缺失，请核对完整备份")
		}
		raw, _ = json.Marshal(model.Default())
		if err := requireRow(tx.Exec("INSERT INTO state(id,data) VALUES(1,?)", raw)); err != nil {
			return err
		}
	}
	var st model.State
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	// 既支持早期内嵌列表，也支持后续已独立保存的两张对象表。
	var prior model.State
	for _, t := range objectTables {
		if t.name != "domain_blocks" && t.name != "common_records" {
			continue
		}
		if err := t.read(tx, &prior); err != nil {
			return err
		}
	}
	if len(prior.Blocks) > 0 {
		if len(st.Blocks) != 0 {
			return ErrStorageMismatch
		}
		st.Blocks = slices.Clone(prior.Blocks)
	}
	if len(prior.CommonRecords) > 0 {
		if len(st.CommonRecords) != 0 {
			return ErrStorageMismatch
		}
		st.CommonRecords = slices.Clone(prior.CommonRecords)
	}
	model.MigrateLegacyRemarks(&st)
	if err := model.Normalize(&st); err != nil {
		return err
	}
	// 两张旧对象表本来即已按序保存，其余从旧版业务大对象迁出。
	if err := persistVersion(tx, st, &prior, "", model.Hash(st)); err != nil {
		return err
	}
	return ensureReceiptSeal(tx)
}

func readApplied(tx *sql.Tx, st *model.State) (AppliedState, string, error) {
	var v AppliedState
	var raw []byte
	err := tx.QueryRow("SELECT data FROM applied_state WHERE id=1").Scan(&raw)
	if err == nil {
		if err = json.Unmarshal(raw, &v); err != nil {
			return v, "", err
		}
		if v.Revision != st.Revision || v.Digest != model.Hash(*st) {
			return v, "", errors.New("Raft 已应用位置与业务数据不匹配")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return v, "", err
	}
	h, err := readReceiptSeal(tx, st.Revision)
	if err != nil {
		return v, "", err
	}
	if v.ReceiptHash != "" && v.ReceiptHash != h {
		return v, "", errors.New("本地 Raft 操作回执与持久化记录不匹配")
	}
	return v, h, nil
}

func (s *Store) initializeBusiness(hadState bool) (*model.State, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	legacy, err := inspectSchema(tx, businessID)
	if err != nil {
		return nil, err
	}
	if legacy {
		if err = migrateSQLite(tx, businessID, s.Storage, func() error { return migrateObjects(tx, hadState) }); err != nil {
			return nil, err
		}
	}
	st, err := readState(tx)
	if err != nil {
		return nil, err
	}
	pos, h, err := readApplied(tx, st)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if pos.Digest != "" {
		s.applied.Store(&pos)
	}
	s.receipts.Store(&h)
	return st, nil
}
