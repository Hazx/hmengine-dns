// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"io"

	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestPairProtectReplicationLag(t *testing.T) {
	f := configuredPair(t, func(c *Config) {
		c.Cluster.WarningEntries = 1
		c.Cluster.MaxPending = 2
		c.Cluster.FailureTimeout = time.Second
	})
	f.stopSync.Store(true)
	f.write(t, "lag-first")
	f.write(t, "lag-limit")
	x := f.b[0].haStatus().(pairStatus)
	if !x.Warning || !x.Protected || !x.ReadOnly || !x.Connected || x.Pending != 2 || x.OldestPending == 0 || x.LastProbe == 0 {
		t.Fatalf("积压保护状态 %v", x)
	}
	f.stopSync.Store(false)
	f.waitWritable(t, 0)
	x = f.b[0].haStatus().(pairStatus)
	if x.Pending != 0 || x.Warning || x.Protected || x.Checkpoint != 2 || x.LastReplication == 0 {
		t.Fatal("未解除保护", x)
	}
	f.b[0].writeMu.Lock()
	f.b[0].pair.pendingSince = time.Now().Unix() - 400
	f.b[0].pair.meta.Checkpoint = 1
	_, seconds, warning, held := f.b[0].pairDebtLocked()
	f.b[0].pair.meta.Checkpoint = 2
	f.b[0].pair.pendingSince = 0
	f.b[0].writeMu.Unlock()
	if seconds < 400 || !warning || !held {
		t.Fatal("最早未确认时间没有限制新增写入")
	}
}
func TestPairProbesDuringSlowSyncAndOneWayPartition(t *testing.T) {
	f := configuredPair(t, func(c *Config) { c.Cluster.FailureTimeout = 300 * time.Millisecond })
	f.syncDelay.Store(int64(950 * time.Millisecond))
	f.write(t, "delay")
	time.Sleep(520 * time.Millisecond)
	st := f.b[0].haStatus().(pairStatus)
	if !st.Connected || st.ReadOnly || st.Pending != 1 {
		t.Fatalf("独立探测受慢复制干扰 %v", st)
	}
	eventually(t, 3*time.Second, func() bool { return f.b[0].haStatus().(pairStatus).Checkpoint == 1 })
	f.oneWay.Store(true)
	eventually(t, 2*time.Second, func() bool { return f.b[0].haStatus().(pairStatus).ReadOnly && f.b[1].haStatus().(pairStatus).ReadOnly })
	if !f.b[0].pairDNSReady() || !f.b[1].pairDNSReady() {
		t.Fatal("已确认节点失联不能撤销本地解析")
	}
	f.oneWay.Store(false)
	f.waitWritable(t, 0)
}
func TestPairSameVersionCheckpointConflictAndPagedPreview(t *testing.T) {
	f := configuredPair(t, func(c *Config) { c.Cluster.FailureTimeout = time.Second })
	f.stopSync.Store(true)
	f.write(t, "main-value")
	alt := f.b[1]
	alt.writeMu.Lock()
	st := *alt.Store.State.Load()
	for i := 0; i < 5; i++ {
		v := fmt.Sprintf("extra%d", i)
		st.Records = append(st.Records, model.Record{ID: v, Name: v + ".test.", Type: "A", Value: "192.0.2.11", TTL: 30})
	}
	res := alt.Store.ApplyCommand(store.Command{ID: "diverge", Actor: "test", Expected: st.Revision, State: st})
	alt.writeMu.Unlock()
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	h := alt.Store.Digest(alt.Store.State.Load())
	main := f.b[0]
	main.writeMu.Lock()
	main.pair.meta.Checkpoint = 1
	main.pair.meta.CheckpointHash = h
	main.writeMu.Unlock()
	f.stopSync.Store(false)
	eventually(t, 2*time.Second, func() bool {
		return main.haStatus().(pairStatus).Sync == "conflict" && alt.haStatus().(pairStatus).Sync == "conflict"
	})
	if main.pairDNSReady() || alt.pairDNSReady() {
		t.Fatal("不应向网关发布不确定数据")
	}
	if alt.Store.Digest(alt.Store.State.Load()) != h {
		t.Fatal("同版分叉被自动覆盖")
	}
	req := previewQuery{Target: "a", Actor: "admin", Category: "record", Action: "remove", Size: 2, Page: 2}
	var preview pairPage
	if f.request(t, 0, "/api/ha/preview", req, &preview) != 200 || preview.Total != 5 || len(preview.Changes) != 2 || !preview.CanForce || preview.CanSwitch || preview.Token == "" {
		t.Fatalf("冲突分页 %v", preview)
	}
	req.Page = 1
	req.Token = preview.Token
	req.Query = "extra3"
	var filtered pairPage
	if f.request(t, 0, "/api/ha/preview", req, &filtered) != 200 || filtered.Total != 1 {
		t.Fatal(filtered)
	}
	cmd := preview.pairTask
	cmd.ID = "over"
	cmd.Actor = "other"
	if f.request(t, 0, "/api/ha/switch", cmd, nil) != 409 {
		t.Fatal("令牌与操作者未绑定")
	}
	cmd.Actor = "admin"
	cmd.Revision++
	if f.request(t, 0, "/api/ha/switch", cmd, nil) != 409 {
		t.Fatal("版本篡改未阻止")
	}
	cmd.Revision--
	if f.request(t, 0, "/api/ha/switch", cmd, nil) != 200 {
		t.Fatal("强制确认失效")
	}
	f.waitWritable(t, 0)
	for _, n := range []int{0, 1} {
		var out struct {
			Result     string
			Confirmed  bool
			Generation uint64
		}
		if f.request(t, n, "/api/ha/receipt", pairAction{ID: cmd.ID, Actor: "admin"}, &out) != 200 || !out.Confirmed || out.Result != "success" || out.Generation != cmd.Generation {
			t.Fatal("双端回执未确认", out)
		}
	}
}

func TestPairCancelBeforeInstallAndFence(t *testing.T) {
	f := configuredPair(t, func(c *Config) { c.Cluster.FailureTimeout = time.Second })
	f.blockRoute.Store("/api/ha/stage")
	var cmd pairTask
	if f.request(t, 1, "/api/ha/preview", previewQuery{Target: "b", Actor: "admin"}, &cmd) != 200 {
		t.Fatal("预览失败")
	}
	cmd.ID = "stage-interrupted"
	cmd.Actor = "admin"
	if f.request(t, 1, "/api/ha/switch", cmd, nil) == 200 {
		t.Fatal("预演阶段中断不应宣告成功")
	}
	before := f.b[0].haStatus().(pairStatus)
	if before.Phase != "prepared" || !before.CanCancel || !before.ReadOnly || before.TaskError == "" {
		t.Fatal(before)
	}
	q := pairAction{ID: cmd.ID, Actor: "admin", Fingerprint: before.TaskFingerprint}
	if f.request(t, 1, "/api/ha/cancel", q, nil) != 200 {
		t.Fatal("安全取消失败")
	}
	f.waitWritable(t, 0)
	for i, b := range f.b {
		var result struct{ Result string }
		if f.request(t, i, "/api/ha/receipt", q, &result) != 200 || result.Result != "cancelled" || b.Store.State.Load().Revision != 0 {
			t.Fatal("取消影响了业务数据", result)
		}
	}
	if f.request(t, 0, "/api/ha/switch", cmd, nil) == 200 {
		t.Fatal("旧任务重试冲掉已取消状态")
	}
	p := f.b[1]
	if p.applySync(pairSync{Sender: f.b[0].haStatus().(pairStatus)}, false, 0) != errPairChanged {
		t.Fatal("没有阻止旧复制任务")
	}
}
func TestPairCompatibilityAndTransferReservation(t *testing.T) {
	f := newPairFixture(t)
	b := f.b[0]
	info := b.haStatus().(pairStatus)
	raw, err := json.Marshal(info.legacy())
	if err != nil || strings.Contains(string(raw), "schema") || strings.Contains(string(raw), "last_probe") {
		t.Fatal(string(raw), err)
	}
	if _, _, msg := b.pairSwitchEligibility(info, info.legacy()); msg == "" {
		t.Fatal("不应允许在旧版成员间切换")
	}
	a, err := b.createPairTransferLocked(store.SnapshotData{State: *b.Store.State.Load()})
	if err != nil {
		t.Fatal(err)
	}
	if _, e := b.createPairTransferLocked(store.SnapshotData{}); e != nil {
		t.Fatal(e)
	}
	if _, e := b.createPairTransferLocked(store.SnapshotData{}); e == nil {
		t.Fatal("不能驱逐正在使用的快照")
	}
	if _, e := f.b[1].readPairTransfer(t.Context(), a); e != nil {
		t.Fatal(e)
	}
	p := f.config[0]
	p.Cluster.Peers = append([]Peer(nil), p.Cluster.Peers...)
	p.Cluster.Peers[1].API = p.Cluster.Peers[0].API
	if normalizeMode(&p) == nil {
		t.Fatal("主备 API 地址重复")
	}
}
func TestPairUnknownReceiptIsNotSuccess(t *testing.T) {
	f := newPairFixture(t)
	var reply struct {
		Result    string
		Confirmed bool
	}
	if f.request(t, 0, "/api/ha/receipt", pairAction{ID: "unknown", Actor: "admin"}, &reply) != http.StatusOK || reply.Confirmed || reply.Result != "unknown" {
		t.Fatal(reply)
	}
}

func TestPairReverseSnapshotRetry(t *testing.T) {
	f := configuredPair(t, func(c *Config) { c.Cluster.FailureTimeout = time.Second })
	f.blockRoute.Store("/api/ha/catchup")
	// 通过独立事务构造旧主节点本地数据库落后的状态。
	backup := f.b[1]
	backup.writeMu.Lock()
	for i := 0; i < 6; i++ {
		st := *backup.Store.State.Load()
		id := fmt.Sprintf("next%d", i)
		st.Records = append(append([]model.Record(nil), st.Records...), model.Record{ID: id, Name: id + ".example.", Type: "A", Value: "192.0.2.12", TTL: 60})
		result := backup.Store.ApplyCommand(store.Command{ID: id, Time: time.Now().Unix(), Actor: "admin", Expected: st.Revision, State: st})
		if result.Error != "" {
			backup.writeMu.Unlock()
			t.Fatal(result)
		}
	}
	backup.publish()
	backup.writeMu.Unlock()
	eventually(t, 2*time.Second, func() bool {
		st := f.b[0].haStatus().(pairStatus)
		return st.ReplicationError != "" && st.ReadOnly && st.Sync != "conflict"
	})
	f.blockRoute.Store("")
	f.waitWritable(t, 0)
	if f.b[0].Store.State.Load().Revision != 6 || f.b[0].Store.ReceiptDigest() != backup.Store.ReceiptDigest() {
		t.Fatal("反向快照未恢复提交历史")
	}
}

func TestPairConcurrentControllers(t *testing.T) {
	f := configuredPair(t, func(c *Config) {
		c.Cluster.FailureTimeout = time.Second
		c.Cluster.ProbeTimeout = 200 * time.Millisecond
	})
	var commands [2]pairTask
	for n, name := range []string{"a", "b"} {
		if f.request(t, n, "/api/ha/preview", previewQuery{Target: name, Actor: "admin"}, &commands[n]) != 200 {
			t.Fatal("无法预览")
		}
		commands[n].ID = "change-" + name
		commands[n].Actor = "admin"
	}
	results := make(chan int, 2)
	start := make(chan struct{})
	for i, task := range commands {
		raw, e := json.Marshal(task)
		if e != nil {
			t.Fatal(e)
		}
		req, e := http.NewRequestWithContext(t.Context(), "POST", f.server[i].URL+"/api/ha/switch", bytes.NewReader(raw))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		go func() {
			<-start
			res, e := f.client.Do(req)
			if e != nil {
				results <- 0
				return
			}
			defer res.Body.Close()
			_, _ = io.Copy(io.Discard, res.Body)
			results <- res.StatusCode
		}()
	}
	close(start)
	a, c := <-results, <-results
	if a+c != 609 || a != 200 && c != 200 {
		t.Fatalf("必须恰有一个交接生效 %d %d", a, c)
	}
	var writers int
	for _, node := range f.b {
		st := node.haStatus().(pairStatus)
		if st.Generation != 2 || st.Revision != 1 || st.Phase != "done" {
			t.Fatal(st)
		}
		if !st.ReadOnly {
			writers++
		}
	}
	if writers != 1 {
		t.Fatalf("写入节点数量 %d", writers)
	}
}

// 事务可跨过多个失联阈值。两端都忙时仍须有新鲜的双向探测；网络真的中断过，
// 即使在同一事务提交前已重新连通，也须先拒绝该事务并完成独立的一致性核对。
func TestPairProbeDuringWriteFreezeAndRealOutage(t *testing.T) {
	f := configuredPair(t, func(c *Config) {
		c.Cluster.FailureTimeout = 250 * time.Millisecond
		c.Cluster.ProbeTimeout = 80 * time.Millisecond
	})
	b, other := f.b[0], f.b[1]
	func() {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		other.writeMu.Lock()
		defer other.writeMu.Unlock()
		first := b.pair.evidence.Load()
		if first == nil {
			t.Fatal("未获得首次探测证据")
		}
		time.Sleep(3 * b.Config.Cluster.FailureTimeout)
		recent := b.pair.evidence.Load()
		if recent.seq <= first.seq || !b.pairConnectedLocked() || !other.pairConnectedLocked() || b.pairCommitGuardLocked() != nil {
			t.Fatal("正常网络下长写事务中断了探测或提交资格")
		}
		f.offline.Store(true)
		eventually(t, 2*time.Second, func() bool { return !b.pairConnectedLocked() && !other.pairConnectedLocked() })
		if b.pairCommitGuardLocked() == nil {
			t.Fatal("真实失联时仍允许提交")
		}
		f.offline.Store(false)
		eventually(t, 2*time.Second, func() bool { return b.pairConnectedLocked() && other.pairConnectedLocked() })
		if b.pairCommitGuardLocked() == nil {
			t.Fatal("重连后未核对角色和历史就允许提交旧事务")
		}
	}()
	f.waitWritable(t, 0)
}
func TestPairRejectsDelayedOrFrozenProbe(t *testing.T) {
	b := &Backend{Config: Config{Cluster: ClusterConfig{FailureTimeout: time.Second}}, pair: &pairRuntime{ctx: t.Context()}}
	local := pairStatus{Name: "a", Primary: "a", Generation: 1}
	peer := pairStatus{Name: "b", Primary: "a", Generation: 1, Connected: true}
	at := time.Now()
	b.recordProbe(pairEvidence{seq: 2, received: at, started: at, peer: peer}, local)
	prior := b.pair.evidence.Load()
	b.recordProbe(pairEvidence{seq: 1, received: at.Add(time.Second), started: at.Add(-time.Second), peer: peer}, local)
	if b.pair.evidence.Load() != prior {
		t.Fatal("迟到的旧探测覆盖了新证据")
	}
	b.pair.frozen.Add(1)
	b.recordProbe(pairEvidence{seq: 3, epoch: 0, received: at.Add(time.Second), started: at, peer: peer}, local)
	if b.pairConnectedLocked() || b.pair.evidence.Load() != prior {
		t.Fatal("冻结前的在途探测恢复了新一代资格")
	}
}
