// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestRecoveryBatchAtomic(t *testing.T) {
	original := recycleFixture(t)
	ids := []string{"app", "db"}
	gone, _ := recyclePlan(t, original, recordRequest{Action: "delete", IDs: ids, Actor: "alice"}, recycleNow)
	before := model.Hash(gone)
	for _, bad := range [][]string{{"app", "db", "app"}, {"app", "missing"}, {""}, nil} {
		if _, _, err := recordPlan(gone, recordRequest{Action: "recover", IDs: bad}, recycleNow+10); err == nil || model.Hash(gone) != before {
			t.Fatal("部分恢复或修改了原快照", bad)
		}
	}
	restored, p := recyclePlan(t, gone, recordRequest{Action: "recover", IDs: ids}, recycleNow+10)
	if p.Changed != 2 || len(restored.RecycleBin) != 0 || !slices.Equal(original.Records, restored.Records) {
		t.Fatal("原状态或关联丢失", restored.Records)
	}
	gone.CommonRecords[0].Disabled = true
	if _, _, err := recordPlan(gone, recordRequest{Action: "recover", IDs: ids}, recycleNow+10); err == nil {
		t.Fatal("未显式确认关联")
	}
	common := model.Default()
	common.CommonRecords = []model.CommonRecord{{ID: "a", Type: "A", Value: "192.0.2.1", Name: "甲"}, {ID: "b", Type: "A", Value: "192.0.2.2", Name: "乙", Disabled: true}}
	q := commonRequest{Action: "delete", IDs: []string{"a", "b"}}
	deleted, _ := commonBinPlan(t, common, q, recycleNow)
	q.Action = "recycle_restore"
	result, preview := commonBinPlan(t, deleted, q, recycleNow+12)
	if len(result.CommonRecycleBin) != 0 || len(result.CommonRecords) != 2 || !result.CommonRecords[1].Disabled || !preview.Hold {
		t.Fatal(preview)
	}
	q.IDs = []string{"a", "unknown"}
	if _, _, err := commonPlan(deleted, q, recycleNow+20); err == nil || len(deleted.CommonRecycleBin) != 2 {
		t.Fatal("错误 ID 必须阻止整批提交")
	}
}

func TestRecoveryExpiryAndCleanup(t *testing.T) {
	now := recycleNow
	s := model.Default()
	for _, age := range []int64{3, 12, 15} {
		id := fmt.Sprint(age)
		deleted := now - age*daySeconds
		s.RecycleBin = append(s.RecycleBin, model.DeletedRecord{Record: model.Record{ID: id}, DeletedAt: deleted})
		s.CommonRecycleBin = append(s.CommonRecycleBin, model.DeletedCommonRecord{Record: model.CommonRecord{ID: id}, DeletedAt: deleted})
		s.BlockRecycleBin = append(s.BlockRecycleBin, model.DeletedBlock{Rule: model.Block{ID: id, Name: id + ".example.test.", ExpiresAt: now - 1}, DeletedAt: deleted})
	}
	var a recordPreview
	var b commonPreview
	var c blockPreview
	x, y, z := s, s, s
	x.RecycleBin = slices.Clone(s.RecycleBin)
	z.BlockRecycleBin = slices.Clone(s.BlockRecycleBin)
	if e := setRetention(&x, recordRequest{Action: "retention", RetentionDays: 10}, &a, now); e != nil {
		t.Fatal(e)
	}
	if e := commonRecyclePlan(s, &y, commonRequest{Action: "recycle_retention", RetentionDays: 10}, &b, now); e != nil {
		t.Fatal(e)
	}
	if e := blockRecyclePlan(&z, blockCommand{Action: "retention", RetentionDays: 10}, nil, now, &c); e != nil {
		t.Fatal(e)
	}
	for _, p := range []*cleanupSummary{a.Cleanup, b.Cleanup, c.Cleanup} {
		if p.Count != 2 || len(p.Examples) != 2 || p.Days != 30 {
			t.Fatal(p)
		}
	}
	if len(x.RecycleBin) != 1 || len(y.CommonRecycleBin) != 1 || len(z.BlockRecycleBin) != 1 || !c.HighRisk || !b.Hold {
		t.Fatal("永久清理范围或标记错误")
	}
	for _, expiry := range []int64{0, now - 1, now + 72} {
		z := s
		z.BlockRecycleBin = slices.Clone(s.BlockRecycleBin)
		err := blockRecyclePlan(&z, blockCommand{Action: "undelete", RestoreExpiry: &expiry}, map[string]bool{"3": true}, now, &c)
		if expiry == now-1 {
			if err == nil {
				t.Fatal("允许设置过去的时间")
			}
			continue
		}
		if err != nil || z.Blocks[0].ExpiresAt != expiry {
			t.Fatal(err)
		}
	}
}

func TestDeletedRoutingPair(t *testing.T) {
	f := newPairFixture(t)
	state := func() *model.State { return f.b[0].Store.State.Load() }
	apply := func(q routingRequest) {
		t.Helper()
		q.Actor = "admin"
		q.Expected = state().Revision
		var p struct{ Token string }
		if f.request(t, 0, "/api/routing/preview", q, &p) != 200 || p.Token == "" {
			t.Fatal(q.ID)
		}
		q.Token = p.Token
		if f.request(t, 0, "/api/routing/apply", q, nil) != 200 {
			t.Fatal(q.ID)
		}
	}
	cfg := draftRouting(*state())
	for i := 0; i < 27; i++ {
		cfg.Forwards = append(cfg.Forwards, model.Forward{Group: "default", Suffix: fmt.Sprintf("a%d.example.test", i)})
	}
	apply(routingRequest{ID: "add", Config: cfg})
	cfg = draftRouting(*state())
	cfg.Forwards = []model.Forward{}
	apply(routingRequest{ID: "del", Config: cfg})
	list := func(page int, mode string) []store.Deletion {
		var p struct {
			Items []store.Deletion
			More  bool
		}
		if f.request(t, 0, "/api/routing/query", routingRequest{Mode: mode, Page: page, Kind: "forward", Expected: state().Revision}, &p) != 200 {
			t.Fatal("query")
		}
		return p.Items
	}
	rows := list(1, "deleted")
	if len(rows) != 25 || len(list(2, "deleted")) != 2 {
		t.Fatal("分页遗漏", len(rows))
	}
	q := routingRequest{ID: "revive", Kind: "forward", Event: rows[0].Event, Target: rows[0].ID}
	apply(q)
	if state().Forwards[0].ID != q.Target || len(list(2, "deleted")) != 1 || len(list(1, "restored")) != 1 {
		t.Fatal("恢复后仍列入待恢复")
	}
	q.ID = "repeat"
	q.Actor = "admin"
	q.Expected = state().Revision
	if f.request(t, 0, "/api/routing/preview", q, nil) == 200 {
		t.Fatal("禁止覆盖当前对象")
	}
	eventually(t, 5*time.Second, func() bool { return model.Hash(*state()) == model.Hash(*f.b[1].Store.State.Load()) })
}
