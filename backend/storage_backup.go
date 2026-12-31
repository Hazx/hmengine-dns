// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hmengine-dns/backend/internal/store"
	"modernc.org/sqlite"
)

type storageArchive struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	At       int64             `json:"at"`
	Bytes    int64             `json:"bytes"`
	Verified bool              `json:"verified"`
	Version  string            `json:"program_version"`
	Node     string            `json:"node"`
	Cluster  string            `json:"cluster"`
	Mode     string            `json:"mode"`
	Revision uint64            `json:"revision"`
	Files    map[string]string `json:"files,omitempty"`
}

func archiveBase(dir string) string { return filepath.Join(dir, "storage-backups") }
func hashFile(path string) (string, int64, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", 0, e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, e
}
func saveFile(name string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	f, e := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	_, e = io.Copy(f, r)
	if e == nil {
		e = f.Sync()
	}
	return errors.Join(e, f.Close())
}
func archiveCopy(from, to string) error {
	fi, e := os.Lstat(from)
	if e != nil {
		return e
	}
	if !fi.Mode().IsRegular() {
		return errors.New("仅允许普通备份文件")
	}
	f, e := os.Open(from)
	if e != nil {
		return e
	}
	defer f.Close()
	return saveFile(to, f)
}
func archivePathAllowed(p string) bool {
	if !fs.ValidPath(p) || strings.ContainsAny(p, "\\:") {
		return false
	}
	return p == "business.db" || p == "audit.db" || p == "raft.db" || p == "maintenance.json" || p == "conflicts.jsonl" || strings.HasPrefix(p, "snapshots/") || strings.HasPrefix(p, "recovery/")
}
func newArchive(c Config, kind string) (storageArchive, string, error) {
	base := archiveBase(c.DataDir)
	if e := os.MkdirAll(base, 0700); e != nil {
		return storageArchive{}, "", e
	}
	fi, e := os.Lstat(base)
	if e != nil || !fi.IsDir() {
		return storageArchive{}, "", errors.New("备份目录无效")
	}
	now := time.Now()
	tmp, e := os.MkdirTemp(base, ".writing-"+kind+"-"+now.Format("20060102-150405")+"-")
	if e != nil {
		return storageArchive{}, "", e
	}
	return storageArchive{ID: strings.TrimPrefix(filepath.Base(tmp), ".writing-"), Kind: kind, At: now.Unix(), Version: Version, Node: c.Name, Cluster: c.ClusterID, Mode: c.Cluster.Mode, Files: map[string]string{}}, tmp, nil
}
func (m *storageArchive) commit(ctx context.Context, tmp string) error {
	e := filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		k, err := filepath.Rel(tmp, path)
		if err != nil {
			return err
		}
		k = filepath.ToSlash(k)
		if !archivePathAllowed(k) || !d.Type().IsRegular() {
			return errors.New("备份文件名无效")
		}
		sum, n, err := hashFile(path)
		if err != nil {
			return err
		}
		m.Files[k] = sum
		m.Bytes += n
		return nil
	})
	if e != nil {
		return e
	}
	m.Verified = true
	raw, e := json.MarshalIndent(m, "", "  ")
	if e != nil {
		return e
	}
	if e = saveFile(filepath.Join(tmp, "manifest.json"), strings.NewReader(string(raw))); e != nil {
		return e
	}
	if _, e = verifyStorage(ctx, tmp); e != nil {
		return e
	}
	if e = syncStorageDir(tmp); e != nil {
		return e
	}
	root := filepath.Dir(tmp)
	if e = os.Rename(tmp, filepath.Join(root, m.ID)); e != nil {
		return e
	}
	return syncStorageDir(root)
}
func readManifest(dir string) (m storageArchive, e error) {
	f, err := os.Open(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return m, err
	}
	defer f.Close()
	if e = json.NewDecoder(io.LimitReader(f, 8<<20)).Decode(&m); e != nil {
		return
	}
	if !m.Verified || len(m.Files) == 0 || m.ID == "" || m.Version == "" || m.Node == "" || m.Cluster == "" {
		e = errors.New("备份清单不完整")
	}
	return
}
func verifyStorage(ctx context.Context, dir string) (storageArchive, error) {
	dir = filepath.Clean(dir)
	m, e := readManifest(dir)
	if e != nil {
		return m, e
	}
	var size int64
	var instance string
	for rel, want := range m.Files {
		if e = ctx.Err(); e != nil {
			return m, e
		}
		if !archivePathAllowed(rel) {
			return m, errors.New("清单内存在非法路径")
		}
		name := filepath.Join(dir, filepath.FromSlash(rel))
		for p := name; p != dir; p = filepath.Dir(p) {
			if p == filepath.Dir(p) {
				return m, errors.New("目录无效")
			}
			fi, err := os.Lstat(p)
			if err != nil || fi.Mode()&os.ModeSymlink != 0 || p == name && !fi.Mode().IsRegular() {
				return m, errors.New("备份文件缺失或为链接")
			}
		}
		sum, n, err := hashFile(name)
		if err != nil || sum != want {
			return m, fmt.Errorf("文件 %s 校验失败", rel)
		}
		size += n
		if strings.HasSuffix(rel, ".db") {
			db, err := readStorage(name, true)
			if err != nil {
				return m, err
			}
			err = checkPages(ctx, db, false)
			if err == nil && m.Kind != "migration" {
				var raw []byte
				table := "node_binding"
				if rel == "raft.db" {
					table = "stable"
				}
				raw, err = storedBinding(db, table)
				if err == nil {
					err = matchIdentity(raw, Config{Name: m.Node, ClusterID: m.Cluster, Cluster: ClusterConfig{Mode: m.Mode}})
					if err == nil {
						var id nodeBinding
						if json.Unmarshal(raw, &id) != nil || instance != "" && instance != id.Instance {
							err = errors.New("备份包含不同实例的数据")
						} else {
							instance = id.Instance
							err = store.VerifyDatabase(ctx, db, strings.TrimSuffix(rel, ".db"))
						}
					}
					if err == nil && rel == "business.db" {
						var rev uint64
						err = db.QueryRowContext(ctx, "SELECT revision FROM business_head WHERE id=1").Scan(&rev)
						if err == nil && rev != m.Revision {
							err = errors.New("业务库版本与备份清单不符")
						}
					}
				}
			}
			db.Close()
			if err != nil {
				return m, fmt.Errorf("备份 %s 不完整: %w", rel, err)
			}
		}
	}
	if size != m.Bytes {
		return m, errors.New("清单大小不符")
	}
	if m.Kind == "all" && (m.Files["business.db"] == "" || m.Files["audit.db"] == "" || m.Mode == "raft" && m.Files["raft.db"] == "") {
		return m, errors.New("节点备份缺少所需数据库")
	}
	return m, nil
}

type backupSource interface {
	NewBackup(string) (*sqlite.Backup, error)
}

// 先固定业务快照，再固定审计快照，覆盖审计转存提交和回收之间的窗口。
func pinStorage(ctx context.Context, file string) (*sql.Conn, func(), error) {
	db, e := readStorage(file, false)
	if e != nil {
		return nil, nil, e
	}
	conn, e := db.Conn(ctx)
	if e != nil {
		db.Close()
		return nil, nil, e
	}
	closeFn := func() { conn.ExecContext(context.Background(), "ROLLBACK"); conn.Close(); db.Close() }
	if _, e = conn.ExecContext(ctx, "BEGIN"); e == nil {
		var n int
		e = conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&n)
	}
	if e != nil {
		closeFn()
		return nil, nil, e
	}
	return conn, closeFn, nil
}
func copySQLite(ctx context.Context, c *sql.Conn, to string) error {
	err := c.Raw(func(driver any) (ret error) {
		src, ok := driver.(backupSource)
		if !ok {
			return errors.New("驱动未提供备份接口")
		}
		copy, err := src.NewBackup(sqliteURI(to))
		if err != nil {
			return err
		}
		defer func() { ret = errors.Join(ret, copy.Finish()) }()
		for {
			if err = ctx.Err(); err != nil {
				return err
			}
			more, err := copy.Step(256)
			if err != nil || !more {
				return err
			}
			time.Sleep(time.Millisecond)
		}
	})
	if err != nil {
		return err
	}
	return os.Chmod(to, 0600)
}
func createStorageBackup(ctx context.Context, c Config, kind string) (storageArchive, error) {
	m, tmp, err := newArchive(c, kind)
	if err != nil {
		return m, err
	}
	defer os.RemoveAll(tmp)
	parts := []string{kind}
	full := kind == "all" || kind == "migration"
	if full {
		parts = []string{"business", "audit"}
		if c.Cluster.Mode == "raft" {
			parts = append(parts, "raft")
		}
	}
	conns := map[string]*sql.Conn{}
	var need int64
	for _, k := range parts {
		file := filepath.Join(c.DataDir, k+".db")
		info, e := os.Stat(file)
		if kind == "migration" && (os.IsNotExist(e) || k == "audit" && c.Storage.AuditFault != "") {
			continue
		}
		if e != nil {
			return m, e
		}
		conn, release, e := pinStorage(ctx, file)
		if e != nil {
			return m, e
		}
		defer release()
		conns[k] = conn
		need += info.Size() + storageSize(file+"-wal")
		if k == "business" && kind != "migration" {
			if e = conn.QueryRowContext(ctx, "SELECT revision FROM business_head WHERE id=1").Scan(&m.Revision); e != nil {
				return m, e
			}
		}
	}
	reserve := uint64(store.StorageBytes(c.Storage.MinFreeSpace))
	if _, free, e := haDiskCapacity(c.DataDir); e == nil && (free < reserve || free-reserve < uint64(need)) {
		return m, errors.New("可用空间不足以保存备份并保留安全余量")
	}
	if full {
		for _, part := range []string{"snapshots", "recovery", "maintenance.json"} {
			path := filepath.Join(c.DataDir, part)
			if _, e := os.Lstat(path); os.IsNotExist(e) {
				continue
			}
			e := filepath.WalkDir(path, func(p string, d fs.DirEntry, e error) error {
				if e != nil {
					return e
				}
				if strings.HasSuffix(d.Name(), ".tmp") {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if d.IsDir() {
					return nil
				}
				if e = ctx.Err(); e != nil {
					return e
				}
				rel, e := filepath.Rel(c.DataDir, p)
				if e != nil {
					return e
				}
				info, e := d.Info()
				if e != nil {
					return e
				}
				if _, free, e := haDiskCapacity(c.DataDir); e == nil && (free < reserve || free-reserve < uint64(need)+uint64(info.Size())) {
					return errors.New("备份快照空间不足")
				}
				return archiveCopy(p, filepath.Join(tmp, rel))
			})
			if e != nil {
				return m, e
			}
		}
	}
	for _, k := range parts {
		if conn := conns[k]; conn != nil {
			if err = copySQLite(ctx, conn, filepath.Join(tmp, k+".db")); err != nil {
				return m, err
			}
		}
	}
	if full && c.Cluster.Mode == "raft" && kind != "migration" {
		db, e := readStorage(filepath.Join(tmp, "raft.db"), true)
		if e != nil {
			return m, e
		}
		var maxLog uint64
		e = db.QueryRowContext(ctx, "SELECT coalesce(max(idx),0) FROM logs").Scan(&maxLog)
		db.Close()
		if e != nil {
			return m, e
		}
		snapshots, _ := filepath.Glob(filepath.Join(tmp, "snapshots", "*", "meta.json"))
		for _, p := range snapshots {
			raw, e := os.ReadFile(p)
			var meta struct{ Index uint64 }
			if e != nil || json.Unmarshal(raw, &meta) != nil || meta.Index > maxLog && maxLog > 0 {
				return m, errors.New("Raft 快照在备份期间发生变化，请重新创建备份")
			}
		}
	}
	err = m.commit(ctx, tmp)
	return m, err
}

func offlineStorage(c Config, op, source, target string) error {
	if c.DataDir == "" || c.Name == "" || c.ClusterID == "" {
		return errors.New("需要明确配置的本机节点身份和目录")
	}
	if e := normalizeMode(&c); e != nil {
		return e
	}
	var err error
	c.DataDir, err = filepath.Abs(c.DataDir)
	if err != nil {
		return err
	}
	c.Storage = c.Storage.Defaults()
	if err = c.Storage.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	if op == "backup" {
		lock, e := lockDirectory(c.DataDir)
		if e != nil {
			return e
		}
		defer lock.Close()
		if _, e = preflightStorage(&c); e != nil {
			return e
		}
		if c.Storage.AuditFault != "" {
			return errors.New("请先核对审计库身份与完整性")
		}
		m, e := createStorageBackup(ctx, c, "all")
		if e == nil {
			fmt.Println(m.ID)
		}
		return e
	}
	if source == "" || op != "restore" && op != "verify" {
		return errors.New("需指定 -storage backup、verify 或 restore 及对应参数")
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return err
	}
	m, e := verifyStorage(ctx, source)
	if e != nil {
		return e
	}
	if op == "verify" {
		fmt.Printf("校验通过 %s · %d bytes\n", m.ID, m.Bytes)
		return nil
	}
	if target == "" || m.Kind != "all" && m.Kind != "migration" || m.Node != c.Name || m.Cluster != c.ClusterID || m.Mode != c.Cluster.Mode {
		return errors.New("仅可将匹配本机身份的完整节点备份恢复到新目录")
	}
	if m.Files["business.db"] == "" || m.Files["audit.db"] == "" || m.Mode == "raft" && m.Files["raft.db"] == "" {
		return errors.New("备份缺库，拒绝覆盖和自动补库")
	}
	lock, e := lockDirectory(c.DataDir)
	if e != nil {
		return e
	}
	defer lock.Close()
	target, e = filepath.Abs(target)
	if e != nil {
		return e
	}
	if _, e = os.Lstat(target); !os.IsNotExist(e) {
		return errors.New("目标目录必须不存在")
	}
	tmp, e := os.MkdirTemp(filepath.Dir(target), ".restoring-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	for k, hash := range m.Files {
		file := filepath.Join(tmp, k)
		if e = archiveCopy(filepath.Join(source, k), file); e != nil {
			return e
		}
		if actual, _, e := hashFile(file); e != nil || actual != hash {
			return errors.New("恢复副本摘要不符")
		}
	}
	c.DataDir = tmp
	if _, e = preflightStorage(&c); e != nil {
		return e
	}
	if c.Storage.AuditFault != "" {
		return errors.New("归档的数据库身份不一致")
	}
	if e = syncStorageDir(tmp); e != nil {
		return e
	}
	if e = os.Rename(tmp, target); e != nil {
		return e
	}
	fmt.Println("恢复副本已就绪，请核对成员身份和提交历史后再切换数据目录")
	return syncStorageDir(filepath.Dir(target))
}
