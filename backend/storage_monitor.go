// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/backend/internal/store"
)

type storageFields = map[string]any
type storageRuntime struct {
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	busy        sync.Mutex
	report      atomic.Pointer[storageFields]
	checkpoints map[string]storageFields
	issues      map[string]string
	history     []storageFields
	tables      map[string][]storageFields
	receipts    storageFields
	preview     map[string]storageTicket
	sqlite      string
}

func storageSize(path string) int64 {
	if info, e := os.Stat(path); e == nil {
		return info.Size()
	}
	return 0
}
func (b *Backend) storageDB(key string) (writer, reader *sql.DB) {
	switch key {
	case "business":
		return b.Store.DB, b.Store.ReadDB
	case "audit":
		return b.Store.Audi, b.Store.ReadAudit
	case "raft":
		if b.raftDB != nil {
			return b.raftDB.DB, b.raftDB.DB
		}
	}
	return nil, nil
}
func (b *Backend) storageSummary() storageFields {
	s := b.storage.report.Load()
	if s == nil {
		return storageFields{"schema": 1}
	}
	return storageFields{"schema": 1, "at": (*s)["at"], "sqlite_version": (*s)["sqlite_version"], "alerts": (*s)["alerts"]}
}
func (b *Backend) startStorage() {
	r := &b.storage
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.checkpoints = map[string]storageFields{}
	r.issues = map[string]string{}
	r.tables = map[string][]storageFields{}
	r.preview = map[string]storageTicket{}
	_ = b.Store.ReadDB.QueryRow("SELECT sqlite_version()").Scan(&r.sqlite)
	b.sampleStorage(r.ctx, false)
	b.workers.Add(1)
	go func() {
		defer b.workers.Done()
		cfg := b.Config.Storage
		sample := time.NewTicker(15 * time.Second)
		defer sample.Stop()
		checkpoint := time.NewTicker(cfg.CheckpointInterval)
		defer checkpoint.Stop()
		checks := time.NewTicker(cfg.IntegrityCheckInterval)
		defer checks.Stop()
		inspect := func() {
			if !r.busy.TryLock() {
				return
			}
			defer r.busy.Unlock()
			for _, name := range []string{"business", "audit", "raft"} {
				if db, _ := b.storageDB(name); db == nil || r.ctx.Err() != nil {
					continue
				}
				ctx, cancel := context.WithTimeout(r.ctx, cfg.IntegrityCheckTimeout)
				if *cfg.IntegrityCheckEnabled {
					_ = b.inspectStorage(ctx, name, false)
				}
				b.measureTables(ctx, name)
				cancel()
			}
			b.sampleStorage(r.ctx, true)
		}
		inspect()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-sample.C:
				if r.busy.TryLock() {
					b.sampleStorage(r.ctx, false)
					r.busy.Unlock()
				}
			case <-checkpoint.C:
				if r.busy.TryLock() {
					b.checkpointStorage(r.ctx)
					b.sampleStorage(r.ctx, true)
					r.busy.Unlock()
				}
			case <-checks.C:
				inspect()
			}
		}
	}()
}
func (b *Backend) stopStorage() {
	r := &b.storage
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	r.busy.Lock()
	r.busy.Unlock()
}

func checkPages(ctx context.Context, db *sql.DB, deep bool) error {
	check := "PRAGMA quick_check(1)"
	if deep {
		check = "PRAGMA integrity_check(10)"
	}
	var value string
	if err := db.QueryRowContext(ctx, check).Scan(&value); err != nil {
		return err
	}
	if value != "ok" {
		return errors.New("SQLite 页或索引一致性异常")
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("存在失效的外键引用")
	}
	return rows.Err()
}
func (b *Backend) inspectStorage(ctx context.Context, name string, deep bool) error {
	r := &b.storage
	start := time.Now()
	kind := "inspect"
	if deep {
		kind = "deep"
	}
	_, reader := b.storageDB(name)
	if reader == nil {
		return errors.New("数据库未启用")
	}
	// 维护读操作使用独立的只读连接，不能占用 Raft 的日志写入连接。
	db, e := readStorage(filepath.Join(b.Config.DataDir, name+".db"), false)
	if e == nil {
		defer db.Close()
		if name == "audit" && b.Store.AuditUnavailable() {
			e = b.Store.AuditOpenError()
		} else {
			e = checkPages(ctx, db, deep)
		}
	}
	if e == nil {
		table := "node_binding"
		if name == "raft" {
			table = "stable"
		}
		var raw []byte
		raw, e = storedBinding(db, table)
		if e == nil {
			e = matchIdentity(raw, b.Config)
		}
		if e == nil {
			var id nodeBinding
			if json.Unmarshal(raw, &id) != nil || id.Instance != b.ha.identity.Instance {
				e = errors.New("本机身份不匹配")
			}
		}
	}
	if e == nil && name != "business" {
		e = store.VerifyDatabase(ctx, db, name)
	}
	if e == nil && name == "business" {
		if e = b.Store.VerifyReceipts(ctx); e == nil && deep {
			e = b.Store.ValidateDisk(ctx)
		}
	}
	if e == nil && name == "audit" && deep {
		var mismatch bool
		e = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events e LEFT JOIN audit_catalog a USING(id) WHERE a.id IS NULL OR NOT json_valid(CAST(e.data AS TEXT)) OR json_extract(CAST(e.data AS TEXT),'$.id') IS NOT e.id)`).Scan(&mismatch)
		if e == nil && mismatch {
			e = errors.New("审计原文或索引不一致")
		}
	}
	msg := "检查通过"
	if e != nil {
		msg = "数据库检查失败，请核对文件、身份与数据一致性（" + store.ClassifyStorageError(e) + "）"
		r.issues[name] = msg
	} else {
		delete(r.issues, name)
	}
	r.history = append([]storageFields{{"at": time.Now().Unix(), "database": name, "kind": kind, "ok": e == nil, "message": msg, "duration_ms": time.Since(start).Milliseconds()}}, r.history...)
	r.history = r.history[:min(len(r.history), 30)]
	return e
}
func (b *Backend) measureTables(ctx context.Context, name string) {
	if name == "audit" && b.Store.AuditUnavailable() {
		return
	}
	db, e := readStorage(filepath.Join(b.Config.DataDir, name+".db"), false)
	if e != nil {
		return
	}
	defer db.Close()
	// dbstat 聚合页信息，不读取记录值或审计原文。行数取表叶页的单元数。
	rows, e := db.QueryContext(ctx, `SELECT d.name,sum(CASE WHEN d.pagetype='leaf' THEN d.ncell ELSE 0 END),sum(d.pgsize) FROM dbstat d JOIN sqlite_schema s ON s.name=d.name AND s.type='table' WHERE d.name NOT LIKE 'sqlite_%' GROUP BY d.name ORDER BY sum(d.pgsize) DESC`)
	if e != nil {
		return
	}
	defer rows.Close()
	stats := []storageFields{}
	for rows.Next() {
		var t string
		var n, size int64
		if rows.Scan(&t, &n, &size) != nil {
			return
		}
		stats = append(stats, storageFields{"name": t, "rows": n, "bytes": size})
	}
	if rows.Err() == nil {
		b.storage.tables[name] = stats
	}
}
func (b *Backend) checkpointStorage(ctx context.Context) {
	for _, name := range []string{"business", "audit", "raft"} {
		db, _ := b.storageDB(name)
		if db == nil || name == "audit" && b.Store.AuditUnavailable() {
			continue
		}
		var busy, log, done int64
		start := time.Now()
		sub, cancel := context.WithTimeout(ctx, b.Config.Storage.BusyTimeout)
		err := db.QueryRowContext(sub, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &log, &done)
		cancel()
		held := err != nil || busy != 0 || log > done
		b.storage.checkpoints[name] = storageFields{"checkpoint_at": start.Unix(), "checkpoint_ms": time.Since(start).Milliseconds(), "wal_pages": log, "checkpointed_pages": done, "checkpoint_busy": held}
	}
}
func storagePragmas(ctx context.Context, db *sql.DB, data storageFields) (int64, error) {
	var page, n, free int64
	var fk bool
	var v, syncMode, av int
	var journal string
	e := db.QueryRowContext(ctx, `SELECT user_version,journal_mode,synchronous,page_size,page_count,freelist_count,auto_vacuum,foreign_keys FROM pragma_user_version(),pragma_journal_mode(),pragma_synchronous(),pragma_page_size(),pragma_page_count(),pragma_freelist_count(),pragma_auto_vacuum(),pragma_foreign_keys()`).Scan(&v, &journal, &syncMode, &page, &n, &free, &av, &fk)
	if e != nil {
		return 0, e
	}
	data["schema_version"] = v
	data["journal_mode"] = strings.ToUpper(journal)
	data["synchronous"] = map[int]string{0: "OFF", 1: "NORMAL", 2: "FULL", 3: "EXTRA"}[syncMode]
	data["auto_vacuum"] = av
	data["foreign_keys"] = fk
	data["free_bytes"] = free * page
	data["used_bytes"] = (n - free) * page
	data["free_percent"] = float64(100*free) / float64(max(1, n))
	return free * page, nil
}
func (b *Backend) sampleStorage(parent context.Context, measure bool) {
	r := &b.storage
	if parent.Err() != nil {
		return
	}
	cfg := b.Config.Storage
	ctx, cancel := context.WithTimeout(parent, max(cfg.BusyTimeout, 5*time.Second))
	defer cancel()
	now := time.Now().Unix()
	alerts := []storageFields{}
	fault := ""
	add := func(name, code, msg string, critical bool) {
		level := "warning"
		if critical {
			level = "critical"
		}
		alerts = append(alerts, storageFields{"database": name, "code": "storage_" + code, "severity": level, "message": msg})
	}
	data := storageFields{"schema": 1, "at": now, "sqlite_version": r.sqlite, "inspections": slices.Clone(r.history)}
	if total, free, e := haDiskCapacity(b.Config.DataDir); e == nil && total > 0 {
		used := 100 * (1 - float64(free)/float64(total))
		data["disk"] = storageFields{"total": total, "free": free, "used_percent": used}
		critical := used >= float64(cfg.DiskCriticalPercent) || free < uint64(store.StorageBytes(cfg.MinFreeSpace))
		if critical {
			fault = "磁盘空间不足，暂停管理写入"
		}
		if critical || used >= float64(cfg.DiskWarningPercent) {
			add("all", "disk", fmt.Sprintf("磁盘已用 %.1f%%，可用 %d MB", used, free>>20), critical)
		}
	} else {
		add("all", "disk", "无法取得磁盘容量", false)
	}
	databases := []storageFields{}
	migrations := []storageFields{}
	for _, name := range []string{"business", "audit", "raft"} {
		w, db := b.storageDB(name)
		entry := storageFields{"name": name, "enabled": db != nil, "healthy": false}
		databases = append(databases, entry)
		if db == nil {
			continue
		}
		file := filepath.Join(b.Config.DataDir, name+".db")
		wal := storageSize(file + "-wal")
		entry["bytes"], entry["wal_bytes"], entry["shm_bytes"] = storageSize(file), wal, storageSize(file+"-shm")
		entry["tables"] = r.tables[name]
		maps.Copy(entry, r.checkpoints[name])
		blocked := entry["checkpoint_busy"] == true
		if blocked {
			add(name, "checkpoint", "检查点未完全推进，请检查长读事务", false)
		}
		if wal >= store.StorageBytes(cfg.WALWarningSize) && (blocked || entry["checkpoint_at"] == nil) {
			add(name, "wal", fmt.Sprintf("WAL 文件占用 %d MB，检查回写进度", wal>>20), wal >= store.StorageBytes(cfg.WALCriticalSize))
		}
		stats := w.Stats()
		if db != w {
			read := db.Stats()
			stats.WaitCount += read.WaitCount
			stats.WaitDuration += read.WaitDuration
		}
		entry["wait_count"], entry["wait_ms"] = stats.WaitCount, stats.WaitDuration.Milliseconds()
		var elapsed int64
		switch name {
		case "business":
			elapsed = b.Store.LastWriteMS()
		case "audit":
			elapsed = b.Store.LastArchiveMS()
		case "raft":
			elapsed = b.raftDB.LastWriteMS()
		}
		if name != "raft" {
			entry["slow_reads"] = b.Store.SlowHistory()
		}
		entry["write_ms"] = elapsed
		if elapsed > 1000 {
			add(name, "slow", "最近一次写入超过 1 秒", false)
		}
		if msg := r.issues[name]; msg != "" {
			add(name, "integrity", msg, true)
			fault = "数据库巡检异常，暂停管理写入"
			entry["reason"] = msg
		}
		if name == "audit" && b.Store.AuditUnavailable() {
			fault = "审计库不可用，暂停管理写入"
			add(name, "unavailable", fault, true)
			entry["reason"] = fault
			continue
		}
		if name == "business" && (!b.Store.Healthy.Load() || b.Store.StorageError() != "") {
			msg := "业务存储异常 " + b.Store.StorageError()
			entry["reason"] = msg
			add(name, "unavailable", msg, true)
		}
		free, err := storagePragmas(ctx, db, entry)
		if err != nil {
			add(name, "unavailable", "无法读取数据库状态", false)
			entry["reason"] = "无法读取数据库状态"
			continue
		}
		entry["healthy"] = entry["reason"] == nil
		if free >= 8<<20 && entry["free_percent"].(float64) >= float64(cfg.FreePageWarningPercent) {
			add(name, "free_pages", "库内可复用空闲页较多", false)
		}
		var version int
		var action, checksum, program string
		var at int64
		if e := db.QueryRowContext(ctx, "SELECT version,name,checksum,program_version,finished_at FROM schema_migrations ORDER BY version DESC LIMIT 1").Scan(&version, &action, &checksum, &program, &at); e == nil {
			migrations = append(migrations, storageFields{"database": name, "version": version, "name": action, "checksum": checksum, "program_version": program, "at": at})
		}
	}
	data["databases"], data["migrations"] = databases, migrations
	if fault == "" {
		b.Store.ManagementFault.Store(nil)
		if b.Store.StorageError() == "full" || b.Store.StorageError() == "readonly" {
			_ = b.Store.RecheckStorage()
		}
	} else {
		b.Store.ManagementFault.Store(&fault)
	}
	if q, e := b.Store.QueueStatus(ctx); e == nil {
		data["queue"] = q
		if n := q["isolated"].(int); n > 0 {
			add("audit", "audit_isolated", fmt.Sprintf("%d 条审计转存异常，原文已保留", n), true)
		}
		live, size := q["live"].(int), q["bytes"].(int64)
		cap := store.StorageBytes(cfg.AuditPendingMaxSize)
		if live >= min(cfg.AuditPendingWarningEntries, b.Store.MaxPending) || size >= cap-cap/5 {
			add("audit", "audit_pending", "待转存审计达到预警线", live >= b.Store.MaxPending || size >= cap)
		}
		if q["backfill"].(int) > 0 && b.Store.AuditError.Load() != nil {
			add("audit", "audit_backfill", "历史审计回填异常", false)
		}
	} else {
		add("audit", "audit_pending", "无法核对审计积压", true)
	}
	if b.Store.AuditError.Load() != nil && !b.Store.AuditUnavailable() || b.Store.CleanupError.Load() != nil {
		add("audit", "unavailable", "审计归档或清理异常", true)
	}
	if measure && !b.Store.AuditUnavailable() {
		stats, e := b.Store.ReceiptStats(ctx)
		if e == nil {
			r.receipts = stats
			delete(r.issues, "receipts")
		} else {
			r.issues["receipts"] = "无法完成回执与快照估算"
		}
	}
	if r.receipts != nil {
		data["receipts"] = r.receipts
		estimate := r.receipts["snapshot_estimate"].(int64)
		if estimate*100 >= int64(cfg.SnapshotWarningPercent)*(256<<20) {
			add("business", "snapshot", "预计高可用快照接近 256 MB 上限", estimate >= 256<<20)
		}
	}
	if msg := r.issues["receipts"]; msg != "" {
		add("business", "receipts", msg, false)
	}
	if msg := r.issues["backup"]; msg != "" {
		add("all", "backup", msg, true)
	}
	data["backups"] = storageArchives(b.Config.DataDir)
	data["alerts"] = alerts
	if parent.Err() == nil {
		r.report.Store(&data)
	}
}
func storageArchives(dir string) []storageArchive {
	base := archiveBase(dir)
	files, _ := os.ReadDir(base)
	out := []storageArchive{}
	for _, file := range files {
		if !file.IsDir() || strings.HasPrefix(file.Name(), ".") {
			continue
		}
		item, e := readManifest(filepath.Join(base, file.Name()))
		if e != nil || item.ID != file.Name() {
			item = storageArchive{ID: file.Name()}
		}
		item.Files = nil
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b storageArchive) int { return int(b.At - a.At) })
	return out[:min(len(out), 30)]
}
