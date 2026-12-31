// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"

	"modernc.org/sqlite"
)

// 连接属性必须在每次物理建连时设置和核对，包括连接池淘汰后的重连。
// 仅首次初始化允许创建新库；后续文件丢失时拒绝创建同名空库。
type sqliteConnector struct {
	sqlite.Driver
	path     string
	busy     int64
	readOnly bool
	create   atomic.Bool
}

type dbConnector struct{ *sqliteConnector }

func (d dbConnector) Driver() driver.Driver { return &d.sqliteConnector.Driver }

func (c *sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	params := url.Values{}
	params.Add("_pragma", "busy_timeout("+strconv.FormatInt(c.busy, 10)+")")
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", "synchronous(FULL)")
	if c.readOnly {
		params.Set("mode", "ro")
		params.Add("_pragma", "query_only(1)")
	} else {
		if c.create.Swap(false) {
			if info, e := os.Stat(c.path); os.IsNotExist(e) || e == nil && info.Size() == 0 {
				params.Add("_pragma", "auto_vacuum(INCREMENTAL)")
			}
			params.Set("mode", "rwc")
		} else {
			params.Set("mode", "rw")
		}
		params.Set("_txlock", "immediate")
		params.Add("_pragma", "journal_mode(WAL)")
	}
	path := url.URL{Path: filepath.ToSlash(c.path)}
	conn, err := c.Open("file:" + path.EscapedPath() + "?" + params.Encode())
	if err != nil {
		return nil, err
	}
	reader, ok := conn.(driver.QueryerContext)
	if !ok {
		conn.Close()
		return nil, errors.New("SQLite 驱动无法校验连接属性")
	}
	var mode int64
	if c.readOnly {
		mode = 1
	}
	for _, attr := range []struct {
		key   string
		value driver.Value
	}{
		{"journal_mode", "wal"}, {"synchronous", int64(2)}, {"foreign_keys", int64(1)}, {"busy_timeout", c.busy}, {"query_only", mode},
	} {
		rows, e := reader.QueryContext(ctx, "PRAGMA "+attr.key, nil)
		if e != nil {
			conn.Close()
			return nil, e
		}
		values := [1]driver.Value{}
		e = rows.Next(values[:])
		closeErr := rows.Close()
		if e != nil || closeErr != nil || values[0] != attr.value {
			conn.Close()
			return nil, fmt.Errorf("SQLite 连接校验失败 %s=%v，预期 %v: %v", attr.key, values[0], attr.value, errors.Join(e, closeErr))
		}
	}
	return conn, nil
}

func sqlitePool(path string, cfg StorageConfig, readOnly, create bool) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if create {
		if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
			return nil, err
		}
	}
	conn := &sqliteConnector{path: abs, busy: cfg.BusyTimeout.Milliseconds(), readOnly: readOnly}
	conn.create.Store(create)
	db := sql.OpenDB(dbConnector{conn})
	n := 1
	if readOnly {
		n = max(1, cfg.MaxReaders)
	}
	db.SetMaxOpenConns(n)
	db.SetMaxIdleConns(n)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func OpenDB(path string) (*sql.DB, error) {
	return sqlitePool(path, DefaultStorageConfig(), false, true)
}
