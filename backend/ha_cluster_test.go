// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

type localRaft struct {
	peers   []Peer
	configs []Config
	nodes   []*Backend
	servers []*http.Server
}

func (f *localRaft) open(t *testing.T, i int) {
	t.Helper()
	l, err := net.Listen("tcp", strings.TrimPrefix(f.peers[i].API, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(f.configs[i])
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	f.nodes[i] = b
	s := &http.Server{Handler: b.Handler(), ReadHeaderTimeout: time.Second}
	f.servers[i] = s
	go func() { _ = s.Serve(l) }()
}
func (f *localRaft) close(i int) {
	if f.nodes[i] != nil {
		f.servers[i].Close()
		f.nodes[i].Close()
		f.nodes[i] = nil
	}
}
func (f *localRaft) primary() *Backend {
	for _, v := range f.nodes {
		if v != nil && v.quorumConfirmed() && v.ha.confirmed.Load() {
			return v
		}
	}
	return nil
}
func openLocalRaft(t *testing.T, count int) *localRaft {
	t.Helper()
	f := &localRaft{servers: make([]*http.Server, count), nodes: make([]*Backend, count)}
	used := map[string]bool{}
	alloc := func() string {
		for {
			a := freeAddress(t)
			if !used[a] {
				used[a] = true
				return a
			}
		}
	}
	for i := 0; i < count; i++ {
		f.peers = append(f.peers, Peer{ID: fmt.Sprintf("node-%d", i), Raft: alloc(), API: "http://" + alloc()})
	}
	for i, p := range f.peers {
		cfg := baseConfig(t, p.ID)
		cfg.Cluster = ClusterConfig{Mode: "raft", Bootstrap: i < 3, Listen: p.Raft, Peers: f.peers, InitialVoters: []string{"node-0", "node-1", "node-2"}}
		f.configs = append(f.configs, cfg)
	}
	t.Cleanup(func() {
		for n := range f.nodes {
			f.close(n)
		}
	})
	for i := range f.nodes {
		f.open(t, i)
	}
	eventually(t, 18*time.Second, func() bool {
		b := f.primary()
		if b == nil || !b.modernRaft() {
			return false
		}
		for _, v := range f.nodes[:3] {
			if v.dnsBlock() != "" {
				return false
			}
		}
		return true
	})
	return f
}
func putRaftFixture(t *testing.T, b *Backend, id, value string) {
	t.Helper()
	s := *b.Store.State.Load()
	s.Records = []model.Record{{ID: "r", Name: "ha.test.", Type: "A", Value: value, TTL: 30}}
	code, out := b.commitCommand(t.Context(), store.Command{ID: id, Actor: "operator", Expected: s.Revision, State: s})
	if code != 200 {
		t.Fatalf("commit %d %v", code, out)
	}
}
func TestRaftMembershipTransitions(t *testing.T) {
	f := openLocalRaft(t, 5)
	leader := f.primary()
	putRaftFixture(t, leader, "first", "192.0.2.10")
	if f.nodes[3].dnsBlock() == "" {
		t.Fatal("未加入的节点可解析")
	}
	transition := func(action, target, replace string) {
		t.Helper()
		q := memberCommand{ID: "id-" + action + "-" + target, Actor: "admin", Action: action, Target: target, Replace: replace}
		var p any
		var err error
		for start := time.Now(); time.Since(start) < 12*time.Second; {
			p, err = leader.memberAction(t.Context(), "preview", q)
			if err == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(action, err)
		}
		q.Token = p.(map[string]any)["token"].(string)
		res, err := leader.memberAction(t.Context(), "apply", q)
		if err != nil {
			t.Fatal(action, err)
		}
		if v := res.(memberOutcome); v.Result != "success" && v.Result != "running" {
			t.Fatal(action, v)
		}
		eventually(t, 12*time.Second, func() bool { v, e := leader.membershipReceipt(q); return e == nil && v.Result == "success" })
		if v, e := leader.memberAction(t.Context(), "apply", q); e != nil || v.(memberOutcome).Result != "success" {
			t.Fatal("重复操作", v, e)
		}
	}
	var old string
	for _, n := range f.nodes[:3] {
		if n != leader {
			old = n.Config.Name
			break
		}
	}
	if _, e := leader.memberAction(t.Context(), "preview", memberCommand{ID: "unsafe", Actor: "admin", Action: "remove", Target: old}); e == nil {
		t.Fatal("允许减少至两票")
	}
	transition("join", "node-3", "")
	transition("replace", "node-3", old)
	eventually(t, 8*time.Second, func() bool {
		for _, n := range f.nodes {
			if n.Config.Name == old {
				return n.dnsBlock() != ""
			}
		}
		return false
	})
	transition("join", "node-4", "")
	transition("promote", "node-4", "")
	transition("remove", "node-4", "")
	transition("transfer", "node-3", "")
	eventually(t, 10*time.Second, func() bool { return f.primary() == f.nodes[3] })
	putRaftFixture(t, f.primary(), "second", "192.0.2.11")
	if rev, ok, e := f.primary().Store.OperationReceipt("first", "operator"); e != nil || rev != 1 || !ok {
		t.Fatal("新主回执错误", rev, e)
	}
}
func TestRaftRestartRetainsLatestWhenIsolated(t *testing.T) {
	f := openLocalRaft(t, 3)
	l := f.primary()
	putRaftFixture(t, l, "one", "192.0.2.1")
	var i int
	for n, v := range f.nodes {
		if v != l {
			i = n
			break
		}
	}
	v := f.nodes[i]
	eventually(t, 4*time.Second, func() bool { return v.Engine.State().Revision == 1 && v.Store.Applied().Index > 0 })
	if err := v.Raft.Snapshot().Error(); err != nil {
		t.Fatal(err)
	}
	putRaftFixture(t, l, "two", "192.0.2.2")
	eventually(t, 4*time.Second, func() bool { return v.Engine.State().Revision == 2 && v.Store.Applied().Revision == 2 })
	for n := range f.nodes {
		f.close(n)
	}
	f.open(t, i)
	v = f.nodes[i]
	for range 15 {
		if v.Engine.State().Revision != 2 || v.Store.State.Load().Revision != 2 || v.dnsBlock() != "" || v.writeReason() == "" {
			t.Fatal("隔离重启后已确认状态回退", v.dnsBlock(), v.Engine.State().Revision, v.Store.State.Load().Revision)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for n := range f.nodes {
		if n != i {
			f.open(t, n)
		}
	}
	eventually(t, 16*time.Second, func() bool { return f.primary() != nil && f.primary().modernRaft() })
	putRaftFixture(t, f.primary(), "three", "192.0.2.3")
	eventually(t, 8*time.Second, func() bool {
		for _, b := range f.nodes {
			if b.Engine.State().Revision != 3 {
				return false
			}
		}
		return true
	})
}
func TestBoundIdentityAndWrongMode(t *testing.T) {
	cfg := baseConfig(t, "local")
	b, e := Open(cfg)
	if e != nil {
		t.Fatal(e)
	}
	b.Close()
	for _, mut := range []func(*Config){func(c *Config) { c.ClusterID = "wrong" }, func(c *Config) { c.Name = "other" }, func(c *Config) {
		c.Cluster = ClusterConfig{Mode: "pair", Primary: "local", Peers: []Peer{{ID: "local", API: "http://127.0.0.1:1"}, {ID: "other", API: "http://127.0.0.1:2"}}}
	}} {
		copy := cfg
		mut(&copy)
		if x, e := Open(copy); e == nil {
			x.Close()
			t.Fatal("错误身份仍成功启动")
		}
	}
	b, e = Open(cfg)
	if e != nil {
		t.Fatal(e)
	}
	b.Close()
}

// 隔离内存网络中运行实际 Raft 和每节点独享的 SQLite 状态机。
func TestFiveVotersPartition(t *testing.T) {
	const count = 5
	var trans []*raft.InmemTransport
	var nodes []*raft.Raft
	var stores []*store.Store
	var config raft.Configuration
	for i := range count {
		addr, x := raft.NewInmemTransport(raft.ServerAddress(fmt.Sprintf("n%d", i)))
		trans = append(trans, x)
		config.Servers = append(config.Servers, raft.Server{Suffrage: raft.Voter, ID: raft.ServerID(addr), Address: addr})
	}
	connect := func(split bool) {
		for i, x := range trans {
			for j, z := range trans {
				if i == j {
					continue
				}
				if split && (i < 2) != (j < 2) {
					x.Disconnect(z.LocalAddr())
				} else {
					x.Connect(z.LocalAddr(), z)
				}
			}
		}
	}
	for _, x := range trans {
		s, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err = s.BeginRaft(); err != nil {
			t.Fatal(err)
		}
		stores = append(stores, s)
		defer s.Close()
		db := raft.NewInmemStore()
		cfg := raft.DefaultConfig()
		cfg.LocalID = raft.ServerID(x.LocalAddr())
		cfg.LogOutput = io.Discard
		cfg.HeartbeatTimeout = 350 * time.Millisecond
		cfg.ElectionTimeout = 350 * time.Millisecond
		cfg.LeaderLeaseTimeout = 200 * time.Millisecond
		n, err := raft.NewRaft(cfg, s, db, db, raft.NewInmemSnapshotStore(), x)
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, n)
		defer func() { n.Shutdown().Error() }()
		if err = n.BootstrapCluster(config).Error(); err != nil {
			t.Fatal(err)
		}
	}
	connect(false)
	leader := func() int {
		for i, n := range nodes {
			if n.State() == raft.Leader {
				return i
			}
		}
		return -1
	}
	eventually(t, 8*time.Second, func() bool { return leader() >= 0 })
	if i := leader(); i >= 2 {
		trans[0], trans[i] = trans[i], trans[0]
		nodes[0], nodes[i] = nodes[i], nodes[0]
		stores[0], stores[i] = stores[i], stores[0]
	}
	connect(true)
	raw, _ := json.Marshal(store.Command{ID: "minority", Actor: "tester", State: model.Default()})
	if e := nodes[0].Apply(raw, time.Second).Error(); e == nil {
		t.Fatal("少数派写入成功")
	}
	eventually(t, 10*time.Second, func() bool { return leader() >= 2 })
	i := leader()
	raw, _ = json.Marshal(store.Command{ID: "majority", Actor: "tester", State: model.Default()})
	f := nodes[i].Apply(raw, time.Second)
	if err := f.Error(); err != nil || f.Response().(store.Result).Revision != 1 {
		t.Fatal("多数派写入失败", err)
	}
	if stores[0].State.Load().Revision != 0 || stores[1].State.Load().Revision != 0 {
		t.Fatal("分区数据错误")
	}
	connect(false)
	eventually(t, 12*time.Second, func() bool {
		for _, s := range stores {
			if s.State.Load().Revision != 1 {
				return false
			}
		}
		return true
	})
	for _, s := range stores {
		if _, ok, _ := s.OperationReceipt("minority", "tester"); ok {
			t.Fatal("被拒绝的命令覆盖已提交多数派日志")
		}
	}
}

// 仅在测试目录复现首次跨库绑定被中断及后续日志身份丢失。
func TestRaftBindingCrashAndIdentityLoss(t *testing.T) {
	cfg := baseConfig(t, "candidate")
	for _, name := range []string{"candidate", "peer-a", "peer-b"} {
		cfg.Cluster.Peers = append(cfg.Cluster.Peers, Peer{ID: name, Raft: freeAddress(t), API: "http://" + freeAddress(t)})
	}
	cfg.Cluster.Mode = "raft"
	cfg.Cluster.Listen = cfg.Cluster.Peers[0].Raft
	first, e := Open(cfg)
	if e != nil {
		t.Fatal(e)
	}
	original := first.ha.identity.Instance
	first.Close()
	db, e := store.OpenDB(filepath.Join(cfg.DataDir, "business.db"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("DELETE FROM node_binding"); e != nil {
		t.Fatal(e)
	}
	db.Close()
	recovered, e := Open(cfg)
	if e != nil {
		t.Fatal(e)
	}
	if recovered.ha.identity.Instance != original || recovered.dnsBlock() == "" {
		t.Fatal("未能安全续接半绑定状态")
	}
	recovered.Close()
	r, e := store.OpenRaft(filepath.Join(cfg.DataDir, "raft.db"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.DB.Exec("DELETE FROM stable WHERE key=?", []byte("hmengine/identity/2")); e != nil {
		t.Fatal(e)
	}
	r.DB.Close()
	if x, err := Open(cfg); err == nil {
		x.Close()
		t.Fatal("不应重建缺失的节点身份")
	}
}
