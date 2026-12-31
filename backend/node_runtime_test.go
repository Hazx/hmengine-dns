// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
	"sync"
	"testing"
	"time"
)

func TestNodeMaintenanceRestartAndExpiry(t *testing.T) {
	cfg := baseConfig(t, "one")
	b, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cmd := nodeCommand{ID: "m", Actor: "admin", Action: "maintenance", Reason: "计划维护", Auto: true, Until: time.Now().Add(time.Hour).Unix(), Expected: b.controlState()}
	if e := b.runControl(cmd); e != nil {
		t.Fatal(e)
	}
	if b.runControl(cmd) == nil {
		t.Fatal("未拒绝过期预览")
	}
	b.Close()
	b, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if !b.paused.Load() || b.maintenance.Load().Reason != "计划维护" {
		t.Fatal("维护状态未恢复")
	}
	b.controlMu.Lock()
	m := *b.maintenance.Load()
	m.Until = time.Now().Unix() - 1
	err = b.setMaintenance(&m)
	b.controlMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	b.checkMaintenance()
	if b.paused.Load() || b.maintenance.Load() != nil {
		t.Fatal("未自动恢复")
	}
	receipt, e := b.Store.GetEvent("auto-" + model.Hash("m"))
	if e != nil || receipt == nil || receipt.Result != "success" {
		t.Fatal(receipt, e)
	}
}
func TestNodeOrderedReloadAndDigest(t *testing.T) {
	b, e := Open(baseConfig(t, "one"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for range 10 {
			if err := b.runControl(nodeCommand{Action: "refresh"}); err != nil {
				t.Error(err)
			}
		}
	}()
	for i := range 5 {
		current := b.Store.State.Load()
		s := *current
		s.Records = []model.Record{{ID: "a", Name: "a.example.", Type: "A", Value: "192.0.2.1", TTL: uint32(i + 1)}}
		code, out := b.commitCommand(t.Context(), store.Command{Expected: current.Revision, Actor: "admin", ID: string(rune('a' + i)), State: s})
		if code != 200 {
			t.Fatal(code, out)
		}
	}
	wait.Wait()
	st := b.Store.State.Load()
	if b.Store.Digest(st) != model.Hash(*st) || b.Engine.State().Revision != st.Revision || b.Engine.NodeSnapshot()["records"] != 1 {
		t.Fatal("重载或摘要错误")
	}
}
