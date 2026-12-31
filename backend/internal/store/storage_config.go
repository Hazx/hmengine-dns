// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

type StorageConfig struct {
	ProgramVersion             string        `yaml:"-" json:"-"`
	AuditFault                 string        `yaml:"-" json:"-"`
	BusyTimeout                time.Duration `yaml:"busy_timeout"`
	MaxReaders                 int           `yaml:"max_readers"`
	CheckpointInterval         time.Duration `yaml:"checkpoint_interval"`
	WALWarningSize             string        `yaml:"wal_warning_size"`
	WALCriticalSize            string        `yaml:"wal_critical_size"`
	IntegrityCheckEnabled      *bool         `yaml:"integrity_check_enabled"`
	IntegrityCheckInterval     time.Duration `yaml:"integrity_check_interval"`
	IntegrityCheckTimeout      time.Duration `yaml:"integrity_check_timeout"`
	DiskWarningPercent         int           `yaml:"disk_warning_percent"`
	DiskCriticalPercent        int           `yaml:"disk_critical_percent"`
	MinFreeSpace               string        `yaml:"min_free_space"`
	FreePageWarningPercent     int           `yaml:"free_page_warning_percent"`
	AuditFlushInterval         time.Duration `yaml:"audit_flush_interval"`
	AuditBatchEntries          int           `yaml:"audit_batch_entries"`
	AuditBatchSize             string        `yaml:"audit_batch_size"`
	AuditPendingWarningEntries int           `yaml:"audit_pending_warning_entries"`
	AuditPendingMaxSize        string        `yaml:"audit_pending_max_size"`
	AuditBackfillBatchEntries  int           `yaml:"audit_backfill_batch_entries"`
	AuditBackfillInterval      time.Duration `yaml:"audit_backfill_interval"`
	AuditMaxSize               string        `yaml:"audit_max_size"`
	SnapshotWarningPercent     int           `yaml:"snapshot_warning_percent"`
}

func DefaultStorageConfig() StorageConfig { return StorageConfig{}.Defaults() }
func (c StorageConfig) Defaults() StorageConfig {
	enabled := true
	if c.BusyTimeout == 0 {
		c.BusyTimeout = 5 * time.Second
	}
	if c.MaxReaders == 0 {
		c.MaxReaders = 8
	}
	if c.CheckpointInterval == 0 {
		c.CheckpointInterval = 5 * time.Minute
	}
	if c.WALWarningSize == "" {
		c.WALWarningSize = "64MB"
	}
	if c.WALCriticalSize == "" {
		c.WALCriticalSize = "256MB"
	}
	if c.IntegrityCheckEnabled == nil {
		c.IntegrityCheckEnabled = &enabled
	}
	if c.IntegrityCheckInterval == 0 {
		c.IntegrityCheckInterval = 24 * time.Hour
	}
	if c.IntegrityCheckTimeout == 0 {
		c.IntegrityCheckTimeout = 5 * time.Minute
	}
	if c.DiskWarningPercent == 0 {
		c.DiskWarningPercent = 85
	}
	if c.DiskCriticalPercent == 0 {
		c.DiskCriticalPercent = 95
	}
	if c.MinFreeSpace == "" {
		c.MinFreeSpace = "1GB"
	}
	if c.FreePageWarningPercent == 0 {
		c.FreePageWarningPercent = 30
	}
	if c.AuditFlushInterval == 0 {
		c.AuditFlushInterval = 1 * time.Second
	}
	if c.AuditBatchEntries == 0 {
		c.AuditBatchEntries = 100
	}
	if c.AuditBatchSize == "" {
		c.AuditBatchSize = "8MB"
	}
	if c.AuditPendingWarningEntries == 0 {
		c.AuditPendingWarningEntries = 1000
	}
	if c.AuditPendingMaxSize == "" {
		c.AuditPendingMaxSize = "256MB"
	}
	if c.AuditBackfillBatchEntries == 0 {
		c.AuditBackfillBatchEntries = 100
	}
	if c.AuditBackfillInterval == 0 {
		c.AuditBackfillInterval = 2 * time.Second
	}
	if c.AuditMaxSize == "" {
		c.AuditMaxSize = "0MB"
	}
	if c.SnapshotWarningPercent == 0 {
		c.SnapshotWarningPercent = 75
	}
	return c
}

// StorageBytes 对不合法容量返回 -1，0MB 仅供明确支持关闭的参数使用。
func StorageBytes(v string) int64 {
	unit := int64(1 << 20)
	if strings.HasSuffix(v, "GB") {
		unit = 1 << 30
	} else if !strings.HasSuffix(v, "MB") {
		return -1
	}
	n, e := strconv.ParseUint(v[:len(v)-2], 10, 63)
	if e != nil || n > uint64((1<<63-1)/unit) {
		return -1
	}
	return int64(n) * unit
}

func (c StorageConfig) Validate() error {
	c = c.Defaults()
	if c.BusyTimeout < time.Millisecond || c.BusyTimeout > time.Minute || c.MaxReaders < 1 || c.MaxReaders > 64 || c.CheckpointInterval < time.Second || c.IntegrityCheckInterval < time.Minute || c.IntegrityCheckTimeout < time.Second || c.IntegrityCheckTimeout > time.Hour {
		return errors.New("storage 连接、检查或检查点参数无效")
	}
	if StorageBytes(c.WALWarningSize) <= 0 || StorageBytes(c.WALCriticalSize) <= StorageBytes(c.WALWarningSize) || StorageBytes(c.MinFreeSpace) < 0 || c.DiskWarningPercent < 1 || c.DiskWarningPercent >= c.DiskCriticalPercent || c.DiskCriticalPercent > 100 || c.FreePageWarningPercent < 1 || c.FreePageWarningPercent > 100 || c.SnapshotWarningPercent < 1 || c.SnapshotWarningPercent > 100 {
		return errors.New("storage 日志、磁盘或快照阈值无效，容量请用整数 MB 或 GB")
	}
	if c.AuditFlushInterval < 10*time.Millisecond || c.AuditBackfillInterval < 10*time.Millisecond || c.AuditBatchEntries < 1 || c.AuditBatchEntries > 1000 || c.AuditBackfillBatchEntries < 1 || c.AuditBackfillBatchEntries > 1000 || StorageBytes(c.AuditBatchSize) <= 0 || StorageBytes(c.AuditBatchSize) > 256<<20 || c.AuditPendingWarningEntries < 1 || StorageBytes(c.AuditPendingMaxSize) < StorageBytes(c.AuditBatchSize) || StorageBytes(c.AuditMaxSize) < 0 {
		return errors.New("storage 审计批次、积压或保留参数无效")
	}
	return nil
}
