// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
)

// 直接构造旧版全量业务库，不在已标记新结构的库上模拟旧版。
func legacyStoreFiles(t *testing.T, dir string, st model.State) {
	t.Helper()
	db, err := OpenDB(filepath.Join(dir, "business.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE state(id INTEGER PRIMARY KEY,data BLOB NOT NULL);INSERT INTO state(id,data) VALUES(1,?)", raw); err != nil {
		t.Fatal(err)
	}
	audit, err := OpenDB(filepath.Join(dir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	if _, err = audit.Exec("CREATE TABLE events(id TEXT PRIMARY KEY,time INTEGER NOT NULL,data BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteConnectionPolicyRotation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "空 格 #1%")
	cfg := DefaultStorageConfig()
	cfg.BusyTimeout = 45 * time.Millisecond
	cfg.MaxReaders = 2
	s, err := OpenWithConfig(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rd, err := OpenRaftWithConfig(filepath.Join(dir, "raft.db"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.DB.Close()
	for _, db := range []*sql.DB{s.DB, s.Audi, s.ReadDB, s.ReadAudit, rd.DB} {
		read := db == s.ReadDB || db == s.ReadAudit
		db.SetMaxIdleConns(0)
		for i := 0; i < 2; i++ {
			var auto int
			if err = db.QueryRow("PRAGMA auto_vacuum").Scan(&auto); err != nil || auto != 2 {
				t.Fatal("新建库应支持增量回收", auto, err)
			}
			var mode string
			var sync, busy, foreign, only int
			if err = db.QueryRow("SELECT journal_mode,synchronous,busy_timeout.timeout,foreign_keys,query_only FROM pragma_journal_mode,pragma_synchronous,pragma_busy_timeout AS busy_timeout,pragma_foreign_keys,pragma_query_only").Scan(&mode, &sync, &busy, &foreign, &only); err != nil {
				t.Fatal(err)
			}
			if mode != "wal" || sync != 2 || busy != 45 || foreign != 1 || (only == 1) != read {
				t.Fatal("连接池重开后配置失效", mode, sync, busy, foreign, only)
			}
		}
		if read {
			if db.Stats().MaxOpenConnections != 2 {
				t.Fatal(db.Stats())
			}
			if _, err = db.Exec("CREATE TABLE illegal(id INTEGER)"); ClassifyStorageError(err) != "readonly" {
				t.Fatal("只读连接允许写入", err)
			}
		}
	}
}

func TestSQLiteMigrateRollbackAndVerify(t *testing.T) {
	dir := t.TempDir()
	st := model.Default()
	st.Revision, st.DNSRevision = 7, 6
	st.Records = []model.Record{{ID: "a", Name: "test.example.", Type: "A", Value: "192.0.2.1", TTL: 60}}
	st.Views = []model.View{}
	if err := model.Normalize(&st); err != nil {
		t.Fatal(err)
	}
	legacyStoreFiles(t, dir, st)
	path := filepath.Join(dir, "business.db")
	old, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.Exec("CREATE TRIGGER abort_upgrade BEFORE UPDATE ON state BEGIN SELECT RAISE(ABORT,'cancel'); END"); err != nil {
		t.Fatal(err)
	}
	if broken, err := Open(dir); err == nil {
		broken.Close()
		t.Fatal("未拒绝被中断的迁移")
	}
	var count, version int
	var raw []byte
	if err = old.QueryRow("SELECT user_version,(SELECT count(*) FROM sqlite_master WHERE name IN ('dns_records','schema_migrations','business_head')),(SELECT data FROM state WHERE id=1) FROM pragma_user_version").Scan(&version, &count, &raw); err != nil {
		t.Fatal(err)
	}
	if count != 0 || version != 0 || digest(raw) != model.Hash(st) {
		t.Fatal("迁移失败未完整回滚")
	}
	if _, err = old.Exec("DROP TRIGGER abort_upgrade"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	for i := 0; i < 2; i++ {
		s := openRecordStore(t, dir)
		if s.Digest(s.State.Load()) != model.Hash(st) {
			t.Fatal("升级改变业务摘要")
		}
		if err = s.ReadDB.QueryRow("SELECT count(*) FROM schema_migrations WHERE version=1").Scan(&count); err != nil || count != 1 {
			t.Fatal(count, err)
		}
		if i == 1 {
			if _, err = s.DB.Exec("UPDATE schema_migrations SET checksum=''"); err != nil {
				t.Fatal(err)
			}
		}
		s.Close()
	}
	if bad, err := Open(dir); err == nil {
		bad.Close()
		t.Fatal("未拒绝迁移记录篡改")
	}
}

func TestSQLiteAuditFaultKeepsBusinessAndOutbox(t *testing.T) {
	for _, fault := range []string{"missing", "truncated", "corrupt", "schema", "identity"} {
		t.Run(fault, func(t *testing.T) {
			dir := t.TempDir()
			s := openRecordStore(t, dir)
			if got := s.ApplyCommand(sampleChange(s, 1)); got.Error != "" {
				t.Fatal(got)
			}
			before := s.Digest(s.State.Load())
			s.Close()
			audit := filepath.Join(dir, "audit.db")
			if err := os.Rename(audit, audit+".saved"); err != nil {
				t.Fatal(err)
			}
			cfg := DefaultStorageConfig()
			switch fault {
			case "corrupt", "truncated":
				data := []byte("invalid SQLite file")
				if fault == "truncated" {
					data = nil
				}
				if err := os.WriteFile(audit, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "schema":
				other, err := OpenDB(audit)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = other.Exec("PRAGMA user_version=2"); err != nil {
					t.Fatal(err)
				}
				other.Close()
			case "identity":
				cfg.AuditFault = "身份冲突"
			}
			original, _ := os.ReadFile(audit)
			s, err := OpenWithConfig(dir, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !s.AuditUnavailable() || s.AuditError.Load() == nil || !s.Healthy.Load() || s.Digest(s.State.Load()) != before {
				t.Fatal("审计隔离失败")
			}
			next := sampleChange(s, 2)
			if result := s.ApplyCommand(next); result.Error == "" {
				t.Fatal("审计不可用时仍允许管理写入")
			}
			if err = s.Drain(); err == nil {
				t.Fatal("故障库报告了转存成功")
			}
			if n, err := s.Pending(); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			s.Close()
			actual, err := os.ReadFile(audit)
			if (fault == "missing" || fault == "identity") && !os.IsNotExist(err) || !bytes.Equal(original, actual) {
				t.Fatal("原故障文件被替换", err, len(actual))
			}
			if err == nil {
				if err = os.Rename(audit, audit+".broken"); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.Rename(audit+".saved", audit); err != nil {
				t.Fatal(err)
			}
			s = openRecordStore(t, dir)
			if err = s.Drain(); err != nil {
				t.Fatal(err)
			}
			events, err := s.Events(5, 0)
			if err != nil || len(events) != 1 || events[0].ID != "op-1" {
				t.Fatal(err, events)
			}
		})
	}
}

func TestSQLiteWriteExpiryAndVerifiedReload(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultStorageConfig()
	cfg.BusyTimeout = 25 * time.Millisecond
	s, err := OpenWithConfig(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := OpenDB(filepath.Join(dir, "business.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	c := sampleChange(s, 1)
	if result := s.ApplyCommand(c); result.Error == "" || !s.Healthy.Load() || s.StorageError() != "" {
		t.Fatal("锁等待影响有效业务数据", result)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if result := s.ApplyCommand(c); result.Error != "" || result.Revision != 1 {
		t.Fatal(result)
	}
	current := s.State.Load()
	bad := errors.New("模拟索引构建失败")
	if err = s.ReloadValidated(func(model.State) error { return bad }); !errors.Is(err, bad) || s.State.Load() != current || !s.Healthy.Load() {
		t.Fatal("索引校验失败后不应发布", err)
	}
	if _, err = other.Exec("UPDATE dns_records SET id='other'"); err != nil {
		t.Fatal(err)
	}
	if err = s.Reload(); err == nil || s.State.Load() != current || s.Healthy.Load() {
		t.Fatal("未经核实的重载", err)
	}
}

func TestSQLiteVersionCASAndAffectedRows(t *testing.T) {
	for _, sqlText := range []string{
		"UPDATE business_head SET revision=999",
		"UPDATE business_head SET dns_revision=999",
		"UPDATE business_head SET digest='invalid'",
		"CREATE TRIGGER ignore_insert BEFORE INSERT ON dns_records BEGIN SELECT RAISE(IGNORE);END",
		"CREATE TRIGGER ignore_update BEFORE UPDATE ON state BEGIN SELECT RAISE(IGNORE);END",
	} {
		s := openRecordStore(t, t.TempDir())
		if _, err := s.DB.Exec(sqlText); err != nil {
			t.Fatal(err)
		}
		if result := s.ApplyCommand(sampleChange(s, 1)); result.Error == "" || s.State.Load().Revision != 0 || s.Healthy.Load() {
			t.Fatal(sqlText, result)
		}
		var n int
		if err := s.DB.QueryRow("SELECT (SELECT count(*) FROM dns_records)+(SELECT count(*) FROM outbox)+(SELECT count(*) FROM operations)").Scan(&n); err != nil || n != 0 {
			t.Fatal(err, n)
		}
		s.Close()
	}
}

func TestSQLiteBackupCapacityMeasurement(t *testing.T) {
	for _, bootstrap := range []model.BootstrapList{nil, model.DefaultBootstrap()} {
		st := model.Default()
		st.BootstrapDNS = bootstrap
		st.Records = []model.Record{{ID: "record", Name: "app.example.", Type: "A", Value: "192.0.2.10", Remark: "<&>\r\n"}}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		backup := st
		backup.BootstrapDNS = backup.EffectiveBootstrap()
		encoded, err := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: backup, SHA256: model.Hash(backup)})
		if err != nil || backupWireSize(st, len(raw)) != len(encoded)+1 {
			t.Fatal("备份容量预检与实际大小不一致", err)
		}
	}
}

func TestSQLiteLegacyRowIDs(t *testing.T) {
	dir := t.TempDir()
	legacyStoreFiles(t, dir, model.Default())
	old, err := OpenDB(filepath.Join(dir, "business.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	b := model.Block{ID: "block-a", Name: "deny.example."}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec("CREATE TABLE domain_blocks(position INTEGER PRIMARY KEY,id TEXT UNIQUE NOT NULL,data BLOB NOT NULL);INSERT INTO domain_blocks(id,data) VALUES('other',?)", raw); err != nil {
		t.Fatal(err)
	}
	if broken, err := Open(dir); err == nil {
		broken.Close()
		t.Fatal("未拒绝旧表中不一致的行标识")
	}
	if _, err = old.Exec("UPDATE domain_blocks SET id=?", b.ID); err != nil {
		t.Fatal(err)
	}
	old.Close()
	s := openRecordStore(t, dir)
	if st := s.State.Load(); len(st.Blocks) != 1 || st.Blocks[0].ID != b.ID {
		t.Fatal("存量屏蔽对象未保留")
	}
}

func TestSQLiteSameIDChangesOnlyAffectedRow(t *testing.T) {
	s := openRecordStore(t, t.TempDir())
	for i := 1; i <= 4; i++ {
		if got := s.ApplyCommand(sampleChange(s, i)); got.Error != "" {
			t.Fatal(got)
		}
	}
	if _, err := s.DB.Exec("CREATE TABLE changed(id TEXT);CREATE TRIGGER changed_record AFTER UPDATE ON dns_records BEGIN INSERT INTO changed VALUES(NEW.id); END"); err != nil {
		t.Fatal(err)
	}
	st := *s.State.Load()
	st.Records = append([]model.Record(nil), st.Records...)
	st.Records[2].Remark = "metadata"
	if got := s.ApplyCommand(Command{ID: "edit", Actor: "admin", Expected: st.Revision, State: st}); got.Error != "" {
		t.Fatal(got)
	}
	var n int
	var id string
	if err := s.DB.QueryRow("SELECT count(*),min(id) FROM changed").Scan(&n, &id); err != nil || n != 1 || id != st.Records[2].ID {
		t.Fatal(err, n, id)
	}
	if err := s.Reload(); err != nil || s.State.Load().Records[2].Remark != "metadata" {
		t.Fatal(err)
	}
}
