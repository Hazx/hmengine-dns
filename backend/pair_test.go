// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type pairFixture struct {
	b          [2]*Backend
	config     [2]Config
	server     [2]*httptest.Server
	holder     [2]atomic.Pointer[Backend]
	offline    atomic.Bool
	stopSync   atomic.Bool
	blockRoute atomic.Value
	client     *http.Client
	syncDelay  atomic.Int64
	oneWay     atomic.Bool
}

func newPairFixture(t *testing.T) *pairFixture {
	t.Helper()
	return configuredPair(t, nil)
}
func configuredPair(t *testing.T, configure func(*Config)) *pairFixture {
	t.Helper()
	f := &pairFixture{client: &http.Client{Transport: platform.NewTransport(testToken, nil), Timeout: 5 * time.Second}}
	for i := range f.server {
		i := i
		f.server[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b := f.holder[i].Load()
			if b == nil || f.offline.Load() {
				http.Error(w, "offline", 503)
				return
			}
			if i == 1 && f.oneWay.Load() && r.URL.Path == "/api/ha/probe" {
				http.Error(w, "one way", 503)
				return
			}
			if delay := f.syncDelay.Load(); delay > 0 && r.URL.Path == "/api/ha/sync" {
				select {
				case <-time.After(time.Duration(delay)):
				case <-r.Context().Done():
					return
				}
			}
			if f.stopSync.Load() && r.URL.Path == "/api/ha/sync" {
				http.Error(w, "replication paused", 503)
				return
			}
			if blocked, _ := f.blockRoute.Load().(string); blocked != "" && r.URL.Path == blocked {
				http.Error(w, "interrupted", 503)
				return
			}
			b.Handler().ServeHTTP(w, r)
		}))
	}
	peers := []Peer{{ID: "a", API: f.server[0].URL}, {ID: "b", API: f.server[1].URL}}
	for i, name := range []string{"a", "b"} {
		cfg := baseConfig(t, name)
		cfg.Cluster = ClusterConfig{Mode: "pair", Primary: "a", Peers: peers, ProbeInterval: 20 * time.Millisecond, ProbeTimeout: 30 * time.Millisecond, FailureTimeout: 150 * time.Millisecond, LogEntries: 4}
		if configure != nil {
			configure(&cfg)
		}
		f.config[i] = cfg
		b, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		f.b[i] = b
		f.holder[i].Store(b)
	}
	t.Cleanup(func() {
		for i, b := range f.b {
			f.holder[i].Store(nil)
			b.Close()
		}
		for _, s := range f.server {
			s.Close()
		}
		f.client.CloseIdleConnections()
	})
	f.waitWritable(t, 0)
	return f
}

func (f *pairFixture) waitWritable(t *testing.T, index int) {
	t.Helper()
	eventually(t, 5*time.Second, func() bool { return !f.b[index].haStatus().(pairStatus).ReadOnly })
}

func (f *pairFixture) request(t *testing.T, index int, route string, input any, out any) int {
	t.Helper()
	raw, _ := json.Marshal(input)
	req, err := http.NewRequest("POST", f.server[index].URL+route, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 && out != nil {
		if err = json.Unmarshal(body, out); err != nil {
			t.Fatal(err, string(body))
		}
	}
	if resp.StatusCode != 200 {
		t.Logf("%s -> %d %s", route, resp.StatusCode, body)
	}
	return resp.StatusCode
}

func (f *pairFixture) write(t *testing.T, id string) {
	t.Helper()
	b := f.b[0]
	st := *b.Store.State.Load()
	st.Records = append([]model.Record(nil), st.Records...)
	st.Records = append(st.Records, model.Record{ID: id, Name: id + ".test.", Type: "A", Value: "192.0.2.10", TTL: 30})
	raw, _ := json.Marshal(store.Command{ID: id, Actor: "admin", Expected: st.Revision, State: st})
	req, _ := http.NewRequest("PUT", f.server[0].URL+"/api/state", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("write %d %s", resp.StatusCode, body)
	}
}

func TestPairAsyncReplicationAndReconnect(t *testing.T) {
	f := newPairFixture(t)
	f.stopSync.Store(true)
	for _, id := range []string{"one", "two", "three", "four", "five", "six"} {
		f.write(t, id)
	}
	if f.b[0].Store.State.Load().Revision != 6 || f.b[1].Store.State.Load().Revision != 0 {
		t.Fatal("写入未独立确认或暂停复制失败")
	}
	// 超过保留日志条数后，通过共同检查点恢复快照。
	f.offline.Store(true)
	eventually(t, time.Second, func() bool { return f.b[0].haStatus().(pairStatus).ReadOnly && f.b[1].haStatus().(pairStatus).ReadOnly })
	q := new(dns.Msg)
	q.SetQuestion("one.test.", dns.TypeA)
	answer, _, err := f.b[0].Engine.Resolve(context.Background(), q, platform.IP("127.0.0.1"))
	if err != nil || len(answer.Answer) != 1 {
		t.Fatal("失联影响解析", err)
	}
	f.stopSync.Store(false)
	f.offline.Store(false)
	f.waitWritable(t, 0)
	if model.Hash(*f.b[0].Store.State.Load()) != model.Hash(*f.b[1].Store.State.Load()) {
		t.Fatal("重连没有恢复相同数据")
	}
	if f.b[1].haStatus().(pairStatus).Primary != "a" {
		t.Fatal("没有恢复原有主备关系")
	}
}

func TestPairConflictAndForcedSwitch(t *testing.T) {
	f := newPairFixture(t)
	f.write(t, "keep")
	eventually(t, time.Second, func() bool { return f.b[1].Store.State.Load().Revision == 1 })
	f.stopSync.Store(true)
	f.write(t, "primary-branch")
	f.b[1].writeMu.Lock()
	st := *f.b[1].Store.State.Load()
	st.Records = append([]model.Record(nil), st.Records...)
	st.Records[0].Value = "192.0.2.99"
	result := f.b[1].Store.ApplyCommand(store.Command{ID: "divergence", Actor: "test", Expected: st.Revision, State: st})
	f.b[1].writeMu.Unlock()
	if result.Error != "" {
		t.Fatal(result.Error)
	}
	f.stopSync.Store(false)
	eventually(t, time.Second, func() bool { return f.b[0].haStatus().(pairStatus).Sync == "conflict" })
	var task pairTask
	if f.request(t, 1, "/api/ha/preview", map[string]string{"target": "b"}, &task) != 200 {
		t.Fatal("preview failed")
	}
	task.ID = "switch-b"
	task.Actor = "admin"
	if !task.Force {
		t.Fatal("分叉未标记强制覆盖")
	}
	if f.request(t, 1, "/api/ha/switch", task, nil) != 200 {
		t.Fatal("switch failed")
	}
	f.waitWritable(t, 1)
	for _, b := range f.b {
		if b.Store.State.Load().Records[0].Value != "192.0.2.99" || b.Store.State.Load().Revision != task.Revision {
			t.Fatal("没有使用指定节点数据")
		}
		ev, err := b.Store.GetEvent(task.ID)
		if err != nil || ev == nil || ev.Result != "success" {
			t.Fatal("缺少切换审计", ev, err)
		}
		if len(ev.Changes) == 0 || ev.Changes[0].Kind != "pair.role" {
			t.Fatal("缺少主备角色变更审计")
		}
	}
	if f.request(t, 1, "/api/ha/switch", task, nil) != 200 {
		t.Fatal("幂等重试失败")
	}
	if f.b[0].Store.State.Load().Revision != task.Revision {
		t.Fatal("重试改变了数据版本")
	}
}

func TestPairRestartPreservesRoleAndPendingReplication(t *testing.T) {
	f := newPairFixture(t)
	f.stopSync.Store(true)
	f.write(t, "persist")
	f.holder[0].Store(nil)
	f.b[0].Close()
	b, err := Open(f.config[0])
	if err != nil {
		t.Fatal(err)
	}
	f.b[0] = b
	f.holder[0].Store(b)
	if !b.haStatus().(pairStatus).ReadOnly {
		t.Fatal("重启后未经核对就允许写入")
	}
	f.stopSync.Store(false)
	f.waitWritable(t, 0)
	if f.b[1].Store.State.Load().Revision != 1 {
		t.Fatal("重启丢失待复制日志")
	}
}

func TestPairSwitchResumesAfterCoordinatorRestart(t *testing.T) {
	f := newPairFixture(t)
	f.write(t, "survive")
	eventually(t, time.Second, func() bool { return f.b[1].Store.State.Load().Revision == 1 })
	var task pairTask
	if f.request(t, 0, "/api/ha/preview", map[string]string{"target": "b"}, &task) != 200 {
		t.Fatal("preview")
	}
	task.ID = "restart-during-install"
	task.Actor = "admin"
	f.blockRoute.Store("/api/ha/install")
	if f.request(t, 0, "/api/ha/switch", task, nil) == 200 {
		t.Fatal("切换中断被报告成功")
	}
	if !f.b[0].haStatus().(pairStatus).ReadOnly || !f.b[1].haStatus().(pairStatus).ReadOnly {
		t.Fatal("切换中断未保持只读")
	}
	f.holder[0].Store(nil)
	f.b[0].Close()
	b, err := Open(f.config[0])
	if err != nil {
		t.Fatal(err)
	}
	f.b[0] = b
	f.holder[0].Store(b)
	f.blockRoute.Store("")
	f.waitWritable(t, 1)
	if f.b[0].haStatus().(pairStatus).Primary != "b" || model.Hash(*f.b[0].Store.State.Load()) != model.Hash(*f.b[1].Store.State.Load()) {
		t.Fatal("交接未自动恢复")
	}
}

func TestPairSnapshotTransferBeyondMessageLimit(t *testing.T) {
	f := newPairFixture(t)
	data, err := f.b[0].Store.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 80000; i++ {
		data.Operations = append(data.Operations, store.Operation{ID: fmt.Sprintf("%08d%s", i, strings.Repeat("x", 120)), Hash: strings.Repeat("a", 64), Revision: uint64(i)})
	}
	f.b[0].writeMu.Lock()
	manifest, err := f.b[0].createPairTransferLocked(data)
	f.b[0].writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Size <= 16<<20 {
		t.Fatal("测试快照没有超过单次消息上限")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	received, err := f.b[1].readPairTransfer(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if model.Hash(received) != model.Hash(data) {
		t.Fatal("分块快照内容变化")
	}
	manifest.Hash = strings.Repeat("0", 64)
	if _, err = f.b[1].readPairTransfer(ctx, manifest); err == nil {
		t.Fatal("没有拒绝错误快照摘要")
	}
}
