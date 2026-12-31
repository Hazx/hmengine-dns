// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"

	"hmengine-dns/backend/internal/model"
)

type storageState struct {
	Storage           StorageConfig
	ReadDB, ReadAudit *sql.DB
	ManagementFault   atomic.Pointer[string]
	auditOpenError    atomic.Pointer[error]
	storageFault      atomic.Pointer[string]
}

func Open(dir string) (*Store, error) { return OpenWithConfig(dir, DefaultStorageConfig()) }

func OpenWithConfig(dir string, cfg StorageConfig) (*Store, error) {
	cfg = cfg.Defaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "business.db")
	db, err := sqlitePool(path, cfg, false, true)
	if err != nil {
		return nil, err
	}
	s := &Store{DB: db, historyDir: dir, MaxPending: 10000, MaxEvents: 100000}
	s.Storage = cfg
	s.notifications = make(chan struct{}, 1)
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	var hadState bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='state')").Scan(&hadState); err != nil {
		return nil, err
	}
	// 首次部署先建立审计库，避免业务提交后意外中断，再启动时误判为审计库丢失。
	if !hadState {
		var legacyOutbox, unknown bool
		err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='outbox'),EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name NOT IN ('outbox','history_repair') AND name NOT GLOB '*_events')").Scan(&legacyOutbox, &unknown)
		if err != nil {
			return nil, err
		}
		if unknown {
			return nil, errors.New("缺少主状态且目录已有其他数据，拒绝重新初始化")
		}
		s.openAudit(true)
		if !legacyOutbox {
			// 初次启动中断可留下没有数据的审计库。已有审计或节点身份说明业务库丢失。
			if err = s.AuditOpenError(); err != nil {
				return nil, err
			}
			var prior bool
			if err = s.ReadAudit.QueryRow("SELECT EXISTS(SELECT 1 FROM events) OR EXISTS(SELECT 1 FROM sqlite_master WHERE name='node_binding')").Scan(&prior); err != nil {
				return nil, err
			}
			if prior {
				return nil, errors.New("审计历史对应的业务库缺失，拒绝重新初始化")
			}
		}
	}
	st, err := s.initializeBusiness(hadState)
	if err != nil {
		return nil, err
	}
	if s.ReadDB, err = sqlitePool(path, cfg, true, false); err != nil {
		return nil, err
	}
	if err = s.initAuditQueue(); err != nil {
		return nil, err
	}
	if hadState {
		s.openAudit(false)
	}
	s.publishState(st)
	s.Healthy.Store(true)
	ok = true
	return s, nil
}

func (s *Store) openAudit(allowCreate bool) {
	path := filepath.Join(s.historyDir, "audit.db")
	var err error
	if s.Storage.AuditFault != "" {
		err = errors.New(s.Storage.AuditFault)
	} else if !allowCreate {
		// 对已运行节点，打开前先排除缺失或已截断文件，避免 WAL 初始化写出新库头。
		if fi, e := os.Lstat(path); e != nil {
			err = e
		} else if !fi.Mode().IsRegular() || fi.Size() < 100 {
			err = errors.New("审计库文件异常")
		}
	}
	if err == nil {
		s.Audi, err = sqlitePool(path, s.Storage, false, allowCreate)
	}
	if err == nil {
		err = initializeAux(s.Audi, auditID, s.Storage, allowCreate)
	}
	if err == nil {
		s.ReadAudit, err = sqlitePool(path, s.Storage, true, false)
	}
	if err == nil {
		err = s.initCatalog()
	}
	s.IsolateAudit(err)
}

// IsolateAudit 只在启动时使用，先完成库身份核对，再启动管理与审计服务。
func (s *Store) IsolateAudit(err error) {
	if err == nil || s.AuditUnavailable() {
		return
	}
	// 不用空库代替旧审计库。关闭的句柄使兼容接口一律返回错误，禁止误报空历史或已归档。
	failure := fmt.Errorf("审计库不可用，保留业务库待转存事件: %w", err)
	s.auditOpenError.Store(&failure)
	msg := "审计库不可用，保留业务库待转存事件 (" + ClassifyStorageError(err) + ")"
	s.AuditError.Store(&msg)
	if s.Audi == nil {
		s.Audi = sql.OpenDB(dbConnector{&sqliteConnector{path: filepath.Join(s.historyDir, "audit.db")}})
	}
	s.Audi.Close()
	if s.ReadAudit != nil {
		s.ReadAudit.Close()
	} else {
		s.ReadAudit = s.Audi
	}
}

func (s *Store) AuditOpenError() error {
	if err := s.auditOpenError.Load(); err != nil {
		return *err
	}
	return nil
}
func (s *Store) AuditUnavailable() bool { return s.auditOpenError.Load() != nil }

func OpenRaft(path string) (*RaftDB, error) { return OpenRaftWithConfig(path, DefaultStorageConfig()) }
func OpenRaftWithConfig(path string, cfg StorageConfig) (*RaftDB, error) {
	cfg = cfg.Defaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	db, err := sqlitePool(path, cfg, false, true)
	if err != nil {
		return nil, err
	}
	if err = initializeAux(db, raftID, cfg, true); err != nil {
		db.Close()
		return nil, err
	}
	return &RaftDB{DB: db}, nil
}

func (s *Store) Reload() error { return s.ReloadValidated(nil) }

func (s *Store) readConfirmed() (*model.State, error) {
	tx, err := s.ReadDB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	legacy, err := inspectSchema(tx, businessID)
	if err != nil {
		return nil, err
	}
	if legacy {
		return nil, ErrStorageMismatch
	}
	st, err := readState(tx)
	if err != nil {
		return nil, err
	}
	if model.Hash(*st) != s.Digest(s.State.Load()) {
		return nil, ErrStorageMismatch
	}
	applied, h, err := readApplied(tx, st)
	if err != nil {
		return nil, err
	}
	if applied != s.Applied() || h != s.ReceiptDigest() {
		return nil, ErrStorageMismatch
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return st, nil
}

// 重载仅切换到可证明与本地提交位置一致且能构建解析索引的状态。
func (s *Store) ReloadValidated(validate func(model.State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.readConfirmed()
	if err != nil {
		s.storageFailure(err, false)
		return err
	}
	if validate != nil {
		if err = validate(*st); err != nil {
			return err
		}
	}
	s.publishState(st)
	return nil
}
