// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"hmengine-dns/backend/internal/model"
	"testing"
)

func TestReceiptSealAndActorGuard(t *testing.T) {
	s := openRecordStore(t, t.TempDir())
	ctx := t.Context()
	cmd := sampleChange(s, 1)
	if r := s.ApplyCommand(cmd); r.Error != "" {
		t.Fatal(r.Error)
	}
	if err := s.VerifyReceipts(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, e := s.CheckReceipt(ctx, cmd.ID, cmd.Actor, cmd.RequestHash); e != nil || !ok {
		t.Fatal(ok, e)
	}
	if _, ok, e := s.CheckReceipt(ctx, cmd.ID, cmd.Actor, model.Hash("wrong")); !errors.Is(e, ErrReceiptConflict) || ok {
		t.Fatal(ok, e)
	}
	if _, ok, e := s.CheckReceipt(ctx, "absent", cmd.Actor, ""); e != nil || ok {
		t.Fatal(ok, e)
	}
	snap, e := s.ExportReplica()
	if e != nil {
		t.Fatal(e)
	}
	if e = s.CheckPrefix(snap, 1); e != nil {
		t.Fatal(e)
	}
	snap.Operations[0].Actor = "other"
	if e = s.CheckPrefix(snap, 1); e == nil {
		t.Fatal("共同历史中的操作者变化未被识别")
	}
	if _, e = s.DB.Exec("UPDATE operation_actor SET actor='changed' WHERE id=?", cmd.ID); e != nil {
		t.Fatal(e)
	}
	if e = s.VerifyReceipts(ctx); e == nil {
		t.Fatal("篡改回执身份例行复核通过")
	}
	if _, ok, e := s.CheckReceipt(ctx, cmd.ID, "changed", cmd.RequestHash); e == nil || ok {
		t.Fatal("异常历史仍返回成功", ok, e)
	}
}
func TestStorageParameterBounds(t *testing.T) {
	c := DefaultStorageConfig()
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	if StorageBytes("1GB") != 1024*StorageBytes("1MB") || StorageBytes("1GBB") >= 0 || StorageBytes("1024MiB") >= 0 {
		t.Fatal("容量格式")
	}
	c.AuditPendingMaxSize = "1MB"
	if c.Validate() == nil {
		t.Fatal("队列容量小于单批")
	}
	c = DefaultStorageConfig()
	c.WALCriticalSize = c.WALWarningSize
	if c.Validate() == nil {
		t.Fatal("预警与严重阈值相同")
	}
}
