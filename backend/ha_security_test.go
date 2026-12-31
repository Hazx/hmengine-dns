// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"

	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/store"
)

func TestRaftRotationAndLeafIdentity(t *testing.T) {
	dir := t.TempDir()
	secret := func(file, value string) string {
		p := filepath.Join(dir, file)
		if e := os.WriteFile(p, []byte(value+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
		return p
	}
	old := secret("old", "previous-value-for-local-tests")
	active := secret("active", "active-value-for-local-tests")
	a := Peer{ID: "a", Raft: freeAddress(t), API: "http://127.0.0.1:11031"}
	b := Peer{ID: "b", Raft: freeAddress(t), API: "http://127.0.0.1:11032"}
	if b.Raft == a.Raft {
		b.Raft = freeAddress(t)
	}
	makeSec := func(node Peer, previous bool) *raftSecurity {
		cfg := Config{Name: node.ID, ClusterID: "group", Cluster: ClusterConfig{Mode: "raft", Peers: []Peer{a, b}, RaftPasswordFile: active, RaftPreviousPasswordFile: old, RaftSignPrevious: previous, RaftPreviousUntil: time.Now().Add(2 * time.Hour).Format(time.RFC3339), RaftCertificateTTL: 4 * time.Hour, RaftRenewBefore: time.Hour, RaftRequireIdentity: true}}
		if e := checkClusterSecurity(&cfg); e != nil {
			t.Fatal(e)
		}
		db, e := store.OpenRaft(filepath.Join(dir, node.ID+".db"))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.DB.Close() })
		nodeBackend := &Backend{Config: cfg, raftDB: db}
		nodeBackend.ha.identity = nodeBinding{Cluster: "group", Mode: "raft", Name: node.ID, Instance: strings.Repeat(node.ID, 32)}
		nodeBackend.ha.committed.Store(&roster{Index: 1, Servers: []raft.Server{{ID: "a", Address: raft.ServerAddress(a.Raft)}, {ID: "b", Address: raft.ServerAddress(b.Raft)}}})
		sec, err := newRaftSecurity(nodeBackend)
		if err != nil {
			t.Fatal(err)
		}
		nodeBackend.ha.security = sec
		return sec
	}
	left, right := makeSec(a, true), makeSec(b, false)
	server, e := listenRaft(b.Raft, nil, nil, right)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	client, e := listenRaft(a.Raft, nil, nil, left)
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	out, e := client.Dial(raft.ServerAddress(b.Raft), 2*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer out.Close()
	var in net.Conn
	select {
	case in = <-server.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("双信任握手未完成")
	}
	defer in.Close()
	observ := right.metrics()
	if observ["previous_handshakes"] != uint64(1) || observ["previous_connections"] != 1 || observ["trust_count"] != 2 || observ["independent_trust"] != true {
		t.Fatal(observ)
	}
	if !left.confirmPeer("b", right.self.Instance) || left.confirmPeer("b", strings.Repeat("c", 32)) {
		t.Fatal("成员实例变化未阻断")
	}
	restarted, e := newRaftSecurity(left.b)
	if e != nil || restarted.known("b", strings.Repeat("c", 32), b.Raft) {
		t.Fatal("成员实例约束未持久化", e)
	}
	if left.known("b", right.self.Instance, a.Raft) || left.known("unknown", right.self.Instance, b.Raft) {
		t.Fatal("未核对节点和地址")
	}
	// 证书续期与旧根截止分别验证，不改系统时间。
	first := restarted.generation.Certificates[0].Leaf.SerialNumber
	next, prior, e := restarted.certificate(restarted.until.Add(time.Second))
	if e != nil || prior || restarted.prior != nil || first.Cmp(next.Certificates[0].Leaf.SerialNumber) == 0 {
		t.Fatal("旧根未按截止时间移除", e)
	}
	second := next.Certificates[0].Leaf.SerialNumber
	again, _, e := restarted.certificate(restarted.renew.Add(time.Second))
	if e != nil || second.Cmp(again.Certificates[0].Leaf.SerialNumber) == 0 || restarted.metrics()["renewals"] != uint64(2) {
		t.Fatal("到期前续期失败", e)
	}
	legacy, e := raftTLS("active-value-for-local-tests", "group")
	if e != nil {
		t.Fatal(e)
	}
	state := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{legacy.Certificates[0].Leaf, right.active.cert}}}
	if right.verifyPeer(state, "", &raftPeerEvidence{}) == nil {
		t.Fatal("严格模式接纳无实例声明的证书")
	}
	left.b.ha.committed.Store(&roster{Index: 2, Servers: []raft.Server{{ID: "a"}}, Removed: []string{"b"}})
	left.drain(false)
	if left.metrics()["active_connections"] != 0 || !left.retired("b") {
		t.Fatal("退役成员仍有活动连接")
	}
}

func TestPairInstanceAndProtocolCompatibility(t *testing.T) {
	f := newPairFixture(t)
	a, b := f.b[0], f.b[1]
	eventually(t, 3*time.Second, func() bool {
		return a.pairExpectedInstance() == b.ha.identity.Instance && b.pairExpectedInstance() == a.ha.identity.Instance
	})
	raw, e := a.Store.ReplicaMeta()
	var m pairMeta
	if e != nil || json.Unmarshal(raw, &m) != nil || m.PeerInstance != b.ha.identity.Instance {
		t.Fatal("未保留对端身份", e)
	}
	peer := b.haStatus().(pairStatus)
	if !a.validPeer(peer) || !a.validPeer(peer.legacy()) {
		t.Fatal("兼容协商失败")
	}
	peer.Instance = strings.Repeat("0", 32)
	if a.validPeer(peer) {
		t.Fatal("无确认即接受不同实例")
	}
	strict := &Backend{Config: a.Config, pair: a.pair}
	strict.Config.Cluster.PairRequireIdentity = true
	strict.ha.identity = a.ha.identity
	if strict.validPeer(peer.legacy()) {
		t.Fatal("严格配置接受了旧版对端")
	}
	if !strict.validPeer(b.haStatus().(pairStatus)) {
		t.Fatal("严格配置拒绝已确认实例")
	}
}

type transferTestClient func(*http.Request) (*http.Response, error)

func (fn transferTestClient) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
func TestPairChunkResumeAndIdleBound(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var attempts atomic.Int32
	p := &pairRuntime{ctx: ctx, peer: Peer{ID: "peer", API: "http://127.0.0.1:18052"}}
	b := &Backend{Config: Config{ClusterID: "example", Cluster: ClusterConfig{ReplicationTimeout: time.Second}}, pair: p}
	if e := checkClusterSecurity(&b.Config); e != nil {
		t.Fatal(e)
	}
	p.client = &http.Client{Transport: transferTestClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("token") != "snapshot-current" || req.URL.Query().Get("offset") != "10" {
			t.Fatal("重试的清单或偏移变化")
		}
		if attempts.Add(1) == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":"YWJj"}`))}, nil
	})}
	r := pairChunkReader{b: b, ctx: ctx, m: pairManifest{Token: "snapshot-current", Size: 13}, offset: 10, progress: time.Now()}
	got, e := io.ReadAll(&r)
	if e != nil || string(got) != "abc" || attempts.Load() != 2 || p.transferRetries.Load() != 1 {
		t.Fatal(e, string(got), attempts.Load())
	}
	r.offset = 10
	r.progress = time.Now().Add(-time.Minute)
	if _, e = io.ReadAll(&r); e == nil || attempts.Load() != 2 || p.transferTimeouts.Load() != 1 {
		t.Fatal("超时后不应再次发送")
	}
	if retryChunk(pairRemoteError(409, []byte(`{"error_code":"PAIR_MANIFEST_EXPIRED"}`))) {
		t.Fatal("过期清单不应重试")
	}
	recorder := httptest.NewRecorder()
	pairReplyError(recorder, errPairHistory)
	if pairRemoteError(recorder.Code, recorder.Body.Bytes()).Reason != "HISTORY_CONFLICT" {
		t.Fatal("历史分叉分类丢失")
	}
	if pairRemoteError(409, []byte(`{"error":"无法证明共同历史，需要人工恢复"}`)).Reason != "HISTORY_CONFLICT" {
		t.Fatal("旧版判定失败")
	}
	if strings.Contains(pairRemoteError(409, []byte(`{"error":"internal data"}`)).Error(), "internal data") {
		t.Fatal("泄露原文")
	}

}
func TestClusterTransportConstraints(t *testing.T) {
	c := Config{Cluster: ClusterConfig{TransferIdleTimeout: time.Minute, TransferTimeout: 5 * time.Second}}
	if checkClusterSecurity(&c) == nil {
		t.Fatal("超过总预算的空闲时限")
	}
	c = Config{Cluster: ClusterConfig{RaftSignPrevious: true}}
	if checkClusterSecurity(&c) == nil {
		t.Fatal("没有配置旧根却允许用旧根签发")
	}
	c = Config{Cluster: ClusterConfig{RaftPasswordFile: "new", RaftPreviousPasswordFile: "old", RaftPreviousUntil: time.Now().Add(-time.Second).Format(time.RFC3339)}}
	if checkClusterSecurity(&c) != nil {
		t.Fatal("过渡结束后应能仅用新根启动")
	}
	c.Cluster.RaftPreviousUntil = "invalid"
	if checkClusterSecurity(&c) == nil {
		t.Fatal("接受了无效的旧根截止时间")
	}
	c = Config{Cluster: ClusterConfig{Peers: []Peer{{ID: "x", InstanceID: "missing", API: "http://127.0.0.1"}}}}
	if checkClusterSecurity(&c) == nil {
		t.Fatal("接纳非法实例")
	}
}

func TestPairTransferRateAndChunkProof(t *testing.T) {
	now := time.Now()
	p := &pairRuntime{}
	if p.reserveChunk(now, 512<<10, 0) != 0 || p.reserveChunk(now, 512<<10, 1<<20) != 500*time.Millisecond || p.reserveChunk(now, 512<<10, 1<<20) != time.Second {
		t.Fatal("传输速率未按并发任务总量限制")
	}
	m := pairManifest{Token: "snapshot-a", Size: 32, Hash: strings.Repeat("1", 64)}
	chunk := pairChunk{Data: []byte{1, 2, 3}, Manifest: m.Hash, Offset: 9}
	chunk.Digest = chunkHash(chunk.Data)
	if !chunk.valid(m, 9, true) || chunk.valid(m, 8, true) {
		t.Fatal("未核对分块偏移")
	}
	chunk.Data[1] = 3
	if chunk.valid(m, 9, false) {
		t.Fatal("损坏分块通过")
	}
	chunk = pairChunk{Data: chunk.Data}
	if !chunk.valid(m, 9, false) || chunk.valid(m, 9, true) {
		t.Fatal("新旧分块能力限制无效")
	}
}
