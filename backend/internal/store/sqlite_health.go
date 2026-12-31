// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"fmt"
	"time"
)

var ErrCommitUnknown = errors.New("业务提交结果未知，请按原操作标识核对")

// SQLite 扩展错误码低八位为主错误码。对外只报告分类，不输出路径、SQL 或用户内容。
func ClassifyStorageError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrCommitUnknown):
		return "commit_unknown"
	case errors.Is(err, ErrStorageMismatch):
		return "mismatch"
	}
	var code interface{ Code() int }
	if errors.As(err, &code) {
		switch code.Code() & 255 {
		case 5:
			return "busy"
		case 6:
			return "locked"
		case 8:
			return "readonly"
		case 10:
			return "io"
		case 11:
			return "corrupt"
		case 13:
			return "full"
		case 14:
			return "cantopen"
		case 19:
			return "constraint"
		case 26:
			return "notadb"
		}
	}
	return "other"
}

func (s *Store) StorageError() string {
	if msg := s.storageFault.Load(); msg != nil {
		return *msg
	}
	return ""
}

// 在写锁内调用。Raft 已提交而无法应用时禁止越过该位置，任何错误都按隔离处理。
func (s *Store) storageFailure(err error, committed bool) Result {
	kind := ClassifyStorageError(err)
	if !committed {
		switch kind {
		case "constraint":
			return Result{Error: "业务数据约束冲突，请核对配置和操作标识"}
		case "busy", "locked":
			return Result{Error: "业务存储繁忙，请稍后按原操作标识重试"}
		case "full", "readonly":
			s.storageFault.Store(&kind)
			return Result{Error: "业务存储只读或空间不足，暂停管理写入"}
		}
	}
	s.storageFault.Store(&kind)
	if s.Healthy.Swap(false) && s.onFailure != nil {
		s.onFailure()
	}
	if kind == "commit_unknown" {
		return Result{Error: ErrCommitUnknown.Error()}
	}
	return Result{Error: "业务存储异常: " + kind}
}

func (s *Store) checkManagement() error {
	if !s.Healthy.Load() || s.StorageError() != "" {
		return errors.New("业务存储异常，暂停管理写入")
	}
	if msg := s.ManagementFault.Load(); msg != nil {
		return errors.New(*msg)
	}
	return s.AuditPressure()
}

// 空间或只读故障解除后，先核对磁盘状态与已发布快照，再验证可持久化写入。
// 不能通过这个入口绕开损坏、回执缺失、未知提交或 Raft 隔离。
func (s *Store) RecheckStorage() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Healthy.Load() {
		return errors.New("业务存储已隔离，需恢复并重新启动")
	}
	if err := s.AuditOpenError(); err != nil {
		return err
	}
	fault := s.storageFault.Load()
	if fault == nil {
		return nil
	}
	if *fault != "full" && *fault != "readonly" {
		return fmt.Errorf("业务存储故障需重启核对: %s", *fault)
	}
	if _, err := s.readConfirmed(); err != nil {
		return err
	}
	if err := requireRow(s.DB.Exec("INSERT INTO storage_probe(id,at) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET at=excluded.at", time.Now().UnixNano())); err != nil {
		return err
	}
	s.storageFault.CompareAndSwap(fault, nil)
	return nil
}
