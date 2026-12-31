// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"hmengine-dns/backend/internal/model"
)

func lockDirectory(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".backend.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	// 锁文件永久留在目录内，避免不同进程在旧、新 inode 上分别持有锁。
	if err = lockStorageFile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("数据目录已占用或不支持独占锁: %w", err)
	}
	return f, nil
}
func sqliteURI(path string) string {
	p := url.URL{Path: filepath.ToSlash(path)}
	return "file:" + p.EscapedPath()
}
func readStorage(file string, immutable bool) (*sql.DB, error) {
	uri := sqliteURI(file) + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(3000)"
	if immutable {
		uri += "&immutable=1"
	}
	db, err := sql.Open("sqlite", uri)
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}
func storedBinding(db *sql.DB, table string) (raw []byte, err error) {
	var has bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", table).Scan(&has); err != nil || !has {
		return
	}
	if table == "stable" {
		err = db.QueryRow("SELECT value FROM stable WHERE key=?", []byte("hmengine/identity/2")).Scan(&raw)
	} else {
		err = db.QueryRow("SELECT data FROM " + table + " WHERE id=1").Scan(&raw)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return
}
func matchIdentity(raw []byte, c Config) error {
	var id nodeBinding
	if json.Unmarshal(raw, &id) != nil || id.Name != c.Name || id.Cluster != c.ClusterID || id.Mode != c.Cluster.Mode || len(id.Instance) != 32 {
		return errors.New("节点名、集群或运行模式与数据库身份不符")
	}
	return nil
}

// 在打开可写连接前交叉核对各文件。审计独立故障只隔离管理操作。
func preflightStorage(c *Config) (bool, error) {
	var identity []byte
	legacy := false
	for _, name := range []string{"business", "raft", "audit"} {
		file := filepath.Join(c.DataDir, name+".db")
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			if name == "raft" && c.Cluster.Mode == "raft" && len(identity) > 0 {
				return false, errors.New("已绑定的 Raft 节点缺少日志库")
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if name == "business" && info.Size() == 0 {
			for _, rest := range []string{"audit.db", "raft.db", "business.db-wal", "business.db-journal", "snapshots", "recovery"} {
				if _, check := os.Lstat(filepath.Join(c.DataDir, rest)); !os.IsNotExist(check) {
					return false, errors.New("业务库为空且目录已有历史文件，请核对原始数据")
				}
			}
		}
		if !info.Mode().IsRegular() {
			if name == "audit" {
				c.Storage.AuditFault = "审计库不是本机普通文件"
				continue
			}
			return false, errors.New("数据库文件必须是本机普通文件")
		}
		err = func() error {
			db, e := readStorage(file, false)
			if e != nil {
				return e
			}
			defer db.Close()
			var app, v int
			if e = db.QueryRow("PRAGMA application_id").Scan(&app); e != nil {
				return e
			}
			if e = db.QueryRow("PRAGMA user_version").Scan(&v); e != nil {
				return e
			}
			expected := map[string]int{"business": 0x48444231, "raft": 0x48445231, "audit": 0x48444131}[name]
			if v > 1 || v < 0 || app != 0 && app != expected || v > 0 && app == 0 {
				return errors.New("数据库类型或版本不兼容")
			}
			table := "node_binding"
			if name == "raft" {
				table = "stable"
			}
			raw, e := storedBinding(db, table)
			if e != nil {
				return e
			}
			if len(raw) > 0 {
				if e = matchIdentity(raw, *c); e != nil {
					return e
				}
				if name == "business" {
					identity = raw
				} else if len(identity) > 0 && !bytes.Equal(raw, identity) {
					return errors.New("数据库来自另一节点实例")
				}
			} else if name == "raft" && len(identity) > 0 {
				return errors.New("已绑定的 Raft 日志库缺少身份")
			}
			if name == "business" {
				meta, e := storedBinding(db, "replica_meta")
				if e != nil {
					return e
				}
				if len(meta) > 0 {
					if c.Cluster.Mode != "pair" || len(c.Cluster.Peers) != 2 {
						return errors.New("主备数据不允许切换到其他模式")
					}
					ids := []string{c.Cluster.Peers[0].ID, c.Cluster.Peers[1].ID}
					slices.Sort(ids)
					var p pairMeta
					if json.Unmarshal(meta, &p) != nil || p.Identity != model.Hash([]string{c.ClusterID, ids[0], ids[1], c.Cluster.Primary}) {
						return errors.New("主备组身份与配置不匹配")
					}
				} else if c.Cluster.Mode == "pair" && len(identity) > 0 {
					return errors.New("主备节点缺少复制元数据")
				}
			}
			if v == 0 && name == "audit" {
				// 损坏的旧审计页不能阻止业务库独立迁移和内存解析。
				ctx, cancel := context.WithTimeout(context.Background(), c.Storage.Defaults().IntegrityCheckTimeout)
				defer cancel()
				if err := checkPages(ctx, db, false); err != nil {
					return err
				}
			}
			if v == 0 && info.Size() > 0 {
				legacy = true
			}
			return nil
		}()
		if err != nil {
			if name == "audit" {
				c.Storage.AuditFault = err.Error()
				continue
			}
			return false, fmt.Errorf("%s 预检失败: %w", name, err)
		}
	}
	return legacy, nil
}
func prepareDirectory(c *Config) (*os.File, error) {
	dir, e := filepath.Abs(c.DataDir)
	if e != nil {
		return nil, e
	}
	c.DataDir = dir
	f, e := lockDirectory(dir)
	if e != nil {
		return nil, e
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	if e = checkDirectory(*c); e != nil {
		return nil, e
	}
	legacy, e := preflightStorage(c)
	if e != nil {
		return nil, e
	}
	if legacy {
		ctx, cancel := context.WithTimeout(context.Background(), max(5*time.Minute, c.Storage.IntegrityCheckTimeout))
		defer cancel()
		if _, e = createStorageBackup(ctx, *c, "migration"); e != nil {
			return nil, fmt.Errorf("升级前备份失败，未开始迁移: %w", e)
		}
	}
	ok = true
	return f, nil
}
func (b *Backend) bindAudit() error {
	if b.Store.AuditUnavailable() {
		return nil
	}
	raw, e := json.Marshal(b.ha.identity)
	if e != nil {
		return e
	}
	tx, e := b.Store.Audi.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec("CREATE TABLE IF NOT EXISTS node_binding (id INTEGER PRIMARY KEY CHECK(id=1),data BLOB NOT NULL)"); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT INTO node_binding(id,data) VALUES(1,?) ON CONFLICT(id) DO NOTHING", raw); e != nil {
		return e
	}
	var actual []byte
	if e = tx.QueryRow("SELECT data FROM node_binding WHERE id=1").Scan(&actual); e != nil {
		return e
	}
	if !bytes.Equal(actual, raw) {
		return errors.New("审计库与业务库身份不符")
	}
	return tx.Commit()
}
