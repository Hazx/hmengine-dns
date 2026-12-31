// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

const memberRecord = "hmengine/members/2"
const retiredRecord = "hmengine/retired/2"
const readyRecord = "hmengine/confirmed/2"

type roster struct {
	Removed []string `json:"removed,omitempty"`
	Index   uint64
	Servers []raft.Server
}
type peerInfo struct {
	Members     []string `json:"members"`
	Schema      int      `json:"ha_schema"`
	Name        string   `json:"name"`
	Cluster     string   `json:"cluster_id"`
	Instance    string   `json:"instance_id"`
	Address     string   `json:"address"`
	Directory   string   `json:"directory"`
	Master      string   `json:"master"`
	Term        uint64   `json:"term"`
	Revision    uint64   `json:"revision"`
	Digest      string   `json:"data_hash"`
	Live        uint64   `json:"published_revision"`
	Durable     uint64   `json:"durable_index"`
	Committed   uint64   `json:"commit_index"`
	Config      uint64   `json:"configuration_index"`
	Ready       bool     `json:"dns_ready"`
	Storage     bool     `json:"storage_healthy"`
	Confirmed   bool     `json:"confirmed"`
	Quorum      bool     `json:"quorum"`
	PublishedAt int64    `json:"published_at"`
}
type observations struct {
	index uint64
	at    time.Time
	nodes map[string]peerInfo
}
type confirmation struct {
	term uint64
	at   time.Time
}
type haRuntime struct {
	security                    *raftSecurity
	pending                     atomic.Pointer[roster]
	identity                    nodeBinding
	client                      *http.Client
	directory                   string
	snaps                       raft.SnapshotStore
	bindingMu                   sync.Mutex
	committed                   atomic.Pointer[roster]
	confirmed                   atomic.Bool
	rosterError                 atomic.Bool
	liveIndex                   atomic.Uint64
	publishedAt                 atomic.Int64
	majority                    atomic.Pointer[confirmation]
	peers                       atomic.Pointer[observations]
	snapshotSeen                atomic.Uint64
	busy                        chan struct{}
	checks                      chan struct{}
	retired                     atomic.Bool
	previews                    map[string]memberPlan
	logCount, logBytes          atomic.Int64
	logStats                    atomic.Pointer[store.RaftLogStats]
	lastWriteUS, lastWriteBytes atomic.Int64
	serviceLast                 atomic.Int64
	serviceErr                  atomic.Pointer[string]
}
type observedFSM struct {
	*store.Store
	b *Backend
}

// ConfigurationStore 回调仅接收已提交配置。不能把 GetConfiguration 的临时成员集作为提交证明。
func (f *observedFSM) StoreConfiguration(index uint64, conf raft.Configuration) {
	f.b.installRoster(index, conf)
}
func (b *Backend) installRoster(index uint64, conf raft.Configuration) {
	b.ha.bindingMu.Lock()
	defer b.ha.bindingMu.Unlock()
	if cur := b.ha.committed.Load(); cur != nil && cur.Index >= index {
		return
	}
	if newer := b.ha.pending.Load(); newer != nil && newer.Index > index {
		return
	}
	set := &roster{Index: index, Servers: slices.Clone(conf.Servers)}
	if cur := b.ha.committed.Load(); cur != nil {
		set.Removed = slices.Clone(cur.Removed)
		for _, server := range cur.Servers {
			id := string(server.ID)
			if _, ok := set.member(id); !ok && !slices.Contains(set.Removed, id) {
				set.Removed = append(set.Removed, id)
			}
		}
	}

	raw, e := json.Marshal(set)
	if e != nil || b.raftDB.Set([]byte(memberRecord), raw) != nil {
		b.ha.pending.Store(set)
		b.ha.rosterError.Store(true)
		return
	}
	if _, member := set.member(b.Config.Name); !member && (b.ha.confirmed.Load() || b.ha.retired.Load()) {
		b.ha.retired.Store(true)
		b.ha.confirmed.Store(false)
		if err := b.raftDB.SetUint64([]byte(retiredRecord), index); err != nil {
			b.ha.pending.Store(set)
			b.ha.rosterError.Store(true)
			return
		}
	}
	b.ha.committed.Store(set)
	if b.ha.security != nil {
		// 成员提交回调只投递通知，关闭旧连接不阻塞 Raft 状态机。
		select {
		case b.ha.security.recheck <- struct{}{}:
		default:
		}
	}
	b.ha.pending.Store(nil)
	b.ha.rosterError.Store(false)
}
func (b *Backend) setupRaft(has bool, snaps raft.SnapshotStore) error {
	h := &b.ha
	h.snaps = snaps
	h.busy = make(chan struct{}, 1)
	h.checks = make(chan struct{}, 2)
	h.previews = make(map[string]memberPlan)
	h.client = &http.Client{Transport: b.Links.Transport(), Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	list := slices.Clone(b.Config.Cluster.Peers)
	slices.SortFunc(list, func(l, r Peer) int { return strings.Compare(l.ID, r.ID) })
	h.directory = model.Hash(list)
	db := b.raftDB
	if _, e := db.Get([]byte(retiredRecord)); e == nil {
		return errors.New("本数据目录已退役，请保留旧目录并使用新节点身份重新加入")
	} else if e.Error() != "not found" {
		return e
	}
	pos := b.Store.Applied()
	last, err := db.LastIndex()
	if err != nil {
		return err
	}
	metas, err := snaps.List()
	if err != nil {
		return err
	}
	var snap uint64
	for _, v := range metas {
		snap = max(snap, v.Index)
	}
	if pos.Index > max(last, snap) || !has && (pos.Index != 0 || b.Store.State.Load().Revision != 0) {
		return errors.New("业务库的已提交位置超出可恢复的 Raft 历史，拒绝重新引导")
	}
	if pos.Index > 0 && pos.Index > snap {
		var l raft.Log
		if err = db.GetLog(pos.Index, &l); err != nil || l.Term != pos.Term || pos.LogHash != "" && pos.LogHash != fmt.Sprintf("%x", sha256.Sum256(l.Data)) {
			return errors.New("业务库与 Raft 日志的已应用任期不匹配")
		}
	}
	raw, err := db.Get([]byte("hmengine/identity/2"))
	binding, _ := json.Marshal(h.identity)
	if err != nil {
		if err.Error() != "not found" {
			return err
		}
		if h.identity.existing {
			return errors.New("已绑定节点的 Raft 日志身份缺失，禁止重新引导")
		}
		if err = db.Set([]byte("hmengine/identity/2"), binding); err != nil {
			return err
		}
	} else if string(binding) != string(raw) {
		// 首次启动先写入日志库。只在业务库尚未绑定且本机身份完全相符时续接。
		var partial nodeBinding
		if h.identity.existing || json.Unmarshal(raw, &partial) != nil || partial.Cluster != h.identity.Cluster || partial.Name != h.identity.Name || partial.Mode != "raft" || len(partial.Instance) != 32 {
			return errors.New("Raft 日志归属与本地业务库不一致")
		}
		h.identity = partial
	}
	if last != 0 || snap != 0 {
		term, e := db.GetUint64([]byte("CurrentTerm"))
		if e != nil || term < pos.Term || term == 0 {
			return errors.New("Raft 持久化任期缺失或已回退")
		}
	}
	if raw, err = db.Get([]byte(memberRecord)); err == nil {
		var set roster
		if json.Unmarshal(raw, &set) != nil || set.Index > max(last, snap) || len(set.Servers) == 0 {
			return errors.New("Raft 成员记录无效")
		}
		h.committed.Store(&set)
	} else if err.Error() != "not found" {
		return err
	}
	if raw, err = db.Get([]byte(readyRecord)); err == nil && string(raw) == h.identity.Instance && (pos.Index != 0 || b.Store.State.Load().Revision == 0) {
		h.confirmed.Store(true)
	}
	return nil
}
func (b *Backend) registered(id string) (Peer, bool) {
	for _, p := range b.Config.Cluster.Peers {
		if p.ID == id {
			return p, true
		}
	}
	return Peer{}, false
}
func (set *roster) member(name string) (raft.Server, bool) {
	if set != nil {
		for _, s := range set.Servers {
			if string(s.ID) == name {
				return s, true
			}
		}
	}
	return raft.Server{}, false
}
func (b *Backend) quorumConfirmed() bool {
	x := b.ha.majority.Load()
	return b.Raft != nil && b.Raft.State() == raft.Leader && x != nil && x.term == b.Raft.CurrentTerm() && time.Since(x.at) < 3*time.Second
}
func (b *Backend) committedMember() bool {
	p, ok := b.ha.committed.Load().member(b.Config.Name)
	return ok && p.Suffrage == raft.Voter && !b.ha.rosterError.Load() && b.Raft.State() != raft.Shutdown
}
func (b *Backend) dnsBlock() string {
	if b.paused.Load() {
		return "解析已暂停"
	}
	if !b.Store.Healthy.Load() {
		return "业务存储异常"
	}
	if b.pair != nil && !b.pairDNSReady() {
		return "等待主备数据确认"
	}
	if b.Raft != nil {
		if b.ha.retired.Load() {
			return "本节点已退役"
		}
		if !b.committedMember() {
			return "尚未获准投票或已移除"
		}
		if !b.ha.confirmed.Load() {
			return "等待首次追赶与数据确认"
		}
	}
	if st := b.Store.State.Load(); st != nil && b.Engine.State().DNSRevision != st.DNSRevision {
		return "等待解析索引更新"
	}
	if b.Engine.LoadError() != "" {
		return "解析索引发布失败"
	}
	return ""
}
func (b *Backend) writeReason() string {
	if reason := b.Store.ManagementFault.Load(); reason != nil {
		return *reason
	}
	if b.Store.AuditUnavailable() {
		return "审计库不可用，暂停管理写入"
	}
	if b.Store.StorageError() != "" {
		return "业务存储异常，暂停管理写入"
	}
	if !b.Store.Healthy.Load() {
		return "业务存储异常"
	}
	if b.pair != nil {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		return b.pairWriteReasonLocked()
	}
	if b.Raft != nil {
		if b.ha.retired.Load() {
			return "本节点已退役"
		}
		if !b.committedMember() {
			return "当前节点没有投票资格"
		}
		if b.Raft.State() != raft.Leader {
			return "等待主节点写入"
		}
		if !b.quorumConfirmed() {
			return "尚未确认多数派"
		}
		if !b.ha.confirmed.Load() {
			return "等待已提交日志应用"
		}
	}
	return ""
}
func (b *Backend) selfInfo() peerInfo {
	s := b.Store.State.Load()
	master, _ := b.leader()
	me := peerInfo{Schema: 2, Name: b.Config.Name, Cluster: b.Config.ClusterID, Instance: b.ha.identity.Instance, Directory: b.ha.directory, Master: master, Revision: s.Revision, Digest: b.Store.Digest(s), Live: b.Engine.State().Revision, Ready: b.dnsBlock() == "", Storage: b.Store.Healthy.Load(), Confirmed: b.ha.confirmed.Load(), PublishedAt: b.ha.publishedAt.Load()}
	if b.Raft != nil {
		me.Address = string(b.transport.LocalAddr())
		me.Term = b.Raft.CurrentTerm()
		me.Committed = b.Raft.CommitIndex()
		me.Durable = b.Store.Applied().Index
		me.Quorum = b.quorumConfirmed()
		if set := b.ha.committed.Load(); set != nil {
			me.Config = set.Index
			for _, srv := range set.Servers {
				me.Members = append(me.Members, string(srv.ID))
			}
		}
	}
	return me
}

func (b *Backend) queryPeer(ctx context.Context, id string) (peerInfo, error) {
	var v peerInfo
	peer, ok := b.registered(id)
	if !ok {
		return v, errors.New("成员 API 尚未登记")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(peer.API, "/")+"/api/cluster/peer", nil)
	if err != nil {
		return v, err
	}
	platform.Expect(req, "backend", id, b.Config.ClusterID, peer.InstanceID)
	resp, err := b.ha.client.Do(req)
	if err != nil {
		return v, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&v) != nil || v.Schema != 2 || v.Name != id || v.Instance == "" || v.Instance == b.ha.identity.Instance || v.Cluster != b.Config.ClusterID || v.Address != peer.Raft || !validHAInstance(v.Instance) || peer.InstanceID != "" && v.Instance != peer.InstanceID {
		return v, errors.New("成员身份、地址或协议不匹配")
	}
	if b.ha.security != nil && !b.ha.security.confirmPeer(id, v.Instance) {
		return peerInfo{}, errors.New("成员实例与已登记身份不一致")
	}
	return v, nil
}
func (b *Backend) probeMembers(ctx context.Context, set *roster) *observations {
	o := &observations{index: set.Index, at: time.Now(), nodes: map[string]peerInfo{b.Config.Name: b.selfInfo()}}
	ch := make(chan peerInfo, len(set.Servers))
	n := 0
	sem := make(chan struct{}, 8)
	for _, srv := range set.Servers {
		if string(srv.ID) == b.Config.Name {
			continue
		}
		n++
		go func(id string) {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				ch <- peerInfo{}
				return
			}
			defer func() { <-sem }()
			v, e := b.queryPeer(ctx, id)
			if e != nil {
				v = peerInfo{}
			}
			ch <- v
		}(string(srv.ID))
	}
	for range n {
		v := <-ch
		if v.Name != "" {
			o.nodes[v.Name] = v
		}
	}
	return o
}
func (b *Backend) refreshConfig() {
	if v := b.ha.pending.Load(); v != nil {
		b.installRoster(v.Index, raft.Configuration{Servers: v.Servers})
	}
	s := b.Raft.Stats()
	index, _ := strconv.ParseUint(s["last_snapshot_index"], 10, 64)
	if index == 0 {
		return
	}
	if b.ha.snapshotSeen.Load() == index {
		return
	}
	snapshots, e := b.ha.snaps.List()
	if e != nil {
		return
	}
	for _, m := range snapshots {
		if m.Index == index && m.ConfigurationIndex > 0 {
			b.installRoster(m.ConfigurationIndex, m.Configuration)
			if !b.ha.rosterError.Load() {
				b.ha.snapshotSeen.Store(index)
			}
			return
		}
	}
}
func (b *Backend) confirmReplica() {
	if b.ha.confirmed.Load() || b.ha.rosterError.Load() || b.ha.retired.Load() {
		return
	}
	if b.raftDB.Set([]byte(readyRecord), []byte(b.ha.identity.Instance)) == nil {
		b.ha.confirmed.Store(true)
	}
}
func (b *Backend) watchRaft() {
	defer b.workers.Done()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-b.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastIO time.Time
	for {
		select {
		case <-b.stop:
			return
		case <-tick.C:
		}
		b.refreshConfig()
		if time.Since(lastIO) > 10*time.Second {
			if stats, e := b.raftDB.LogStats(); e == nil {
				b.ha.logCount.Store(int64(stats.Entries))
				b.ha.logStats.Store(&stats)
			}
			var size int64
			for _, f := range []string{"raft.db", "raft.db-wal"} {
				if fi, e := os.Stat(filepath.Join(b.Config.DataDir, f)); e == nil {
					size += fi.Size()
				}
			}
			b.ha.logBytes.Store(size)
			lastIO = time.Now()
		}
		set := b.ha.committed.Load()
		if set == nil {
			continue
		}
		leader := b.Raft.State() == raft.Leader
		if leader {
			cycle, end := context.WithTimeout(ctx, 1500*time.Millisecond)
			_ = b.checkPrimary(cycle, !b.quorumConfirmed())
			end()
		}
		cycle, end := context.WithTimeout(ctx, 1500*time.Millisecond)
		o := b.probeMembers(cycle, set)
		end()
		if b.ha.committed.Load() != set {
			continue
		}
		b.ha.peers.Store(o)
		if !leader {
			v := b.selfInfo()
			// 被移除的节点未必能收到最后一次成员提交。由已登记且已确认多数派的
			// 主节点证明新配置，持久化退役后不再投票、接受业务写入或提供解析。
			for _, remote := range o.nodes {
				if remote.Quorum && remote.Master == remote.Name && remote.Config > v.Config && len(remote.Members) > 0 && !slices.Contains(remote.Members, v.Name) {
					b.ha.retired.Store(true)
					b.ha.confirmed.Store(false)
					b.ha.rosterError.Store(true)
					if b.raftDB.SetUint64([]byte(retiredRecord), remote.Config) == nil {
						_ = b.Raft.Shutdown().Error()
						return
					}
				}
			}
			l, found := o.nodes[v.Master]
			// 滚动升级中旧主没有 peer 接口。仅凭已认证、同一任期的旧主状态和
			// 本地已提交位置确认解析可用，不借此启用新版日志或成员管理。
			if !found && v.Master != "" && !v.Confirmed && b.legacyCaughtUp(ctx, v) {
				b.confirmReplica()
			}
			if found && v.Master != v.Name && l.Master == l.Name && l.Quorum && l.Term == v.Term && l.Config == v.Config && l.Digest == v.Digest && l.Live == v.Live && l.Durable == v.Durable {
				b.confirmReplica()
			}
		}
	}
}
func (b *Backend) modernRaft() bool {
	o, set := b.ha.peers.Load(), b.ha.committed.Load()
	if o == nil || set == nil || o.index != set.Index || time.Since(o.at) > 5*time.Second {
		return false
	}
	for _, p := range set.Servers {
		x, ok := o.nodes[string(p.ID)]
		if !ok || x.Schema != 2 || x.Directory != b.ha.directory || !x.Storage {
			return false
		}
	}
	return true
}
func (b *Backend) raftIO() map[string]any {
	h := &b.ha
	m := b.Store.SnapshotStatus()
	return map[string]any{"log_stats": h.logStats.Load(), "log_entries": h.logCount.Load(), "log_bytes": h.logBytes.Load(), "snapshot_at": m["last_success"], "snapshot_bytes": m["bytes"], "snapshot_ms": m["duration_ms"], "snapshot_error": m["last_error"], "snapshot_limit": m["limit_bytes"], "replaying": m["replaying"], "snapshot_index": m["index"], "write_us": h.lastWriteUS.Load(), "write_bytes": h.lastWriteBytes.Load(), "disk_low": haDiskLow(b.Config.DataDir)}
}
func (b *Backend) haFields(out map[string]any) {
	b.securityFields(out)
	out["ha_schema"] = 2
	out["retired"] = b.ha.retired.Load()
	if b.pair != nil {
		if n, err := b.Store.RecoveryConflictCount(); err == nil {
			out["recovery_conflict_count"] = n
		}
	}
	out["instance_id"] = b.ha.identity.Instance
	out["published_revision"] = b.Engine.State().Revision
	reason := b.dnsBlock()
	out["dns_ready"] = reason == ""
	out["dns_reason"] = reason
	reason = b.writeReason()
	if reason == "" {
		if e := b.Store.AuditPressure(); e != nil {
			reason = "审计不可用或待转存条数、容量达到上限"
		}
	}
	out["writable"] = reason == ""
	out["write_reason"] = reason
	out["disk_low"] = haDiskLow(b.Config.DataDir)
	if sh, ok := out["service_health"].(map[string]any); ok {
		sheet := b.sheet()
		sh["last_success"] = b.ha.serviceLast.Load()
		sh["stale"] = len(sheet.Rows) > 0 && (sheet.Leader == "" || time.Now().Unix()-b.ha.serviceLast.Load() > int64(b.Config.Checks.Sync.Seconds())+15)
		if e := b.ha.serviceErr.Load(); e != nil {
			sh["error"] = *e
		}
	}
	if b.Raft == nil {
		members := []string{b.Config.Name}
		if b.pair != nil {
			members = nil
			for _, p := range b.Config.Cluster.Peers {
				members = append(members, p.ID)
			}
		}
		out["members"] = members
		return
	}
	out["raft"] = b.Raft.Stats()
	info := b.raftIO()
	me := b.selfInfo()
	set, o := b.ha.committed.Load(), b.ha.peers.Load()
	rosterOK := o != nil && set != nil && o.index == set.Index && time.Since(o.at) < 6*time.Second
	var members []string
	rows, candidates := []map[string]any{}, []map[string]any{}
	voters, online := 0, 0
	directoryOK := true
	if set != nil {
		for _, srv := range set.Servers {
			id := string(srv.ID)
			members = append(members, id)
			voter := srv.Suffrage == raft.Voter
			if voter {
				voters++
			}
			p, ok := b.registered(id)
			var v peerInfo
			if rosterOK {
				v = o.nodes[id]
			}
			if id == me.Name {
				v = me
			}
			if !ok || p.Raft != string(srv.Address) || v.Name != "" && v.Directory != b.ha.directory {
				directoryOK = false
			}
			if voter && v.Storage {
				online++
			}
			rows = append(rows, map[string]any{"id": id, "address": srv.Address, "api": p.API, "voter": voter, "online": v.Name != "", "durable_index": v.Durable, "revision": v.Revision, "published_revision": v.Live, "ready": v.Ready})
		}
	}
	for _, p := range b.Config.Cluster.Peers {
		if _, ok := set.member(p.ID); !ok {
			candidates = append(candidates, map[string]any{"id": p.ID, "address": p.Raft, "api": p.API, "voter": false})
		}
	}
	m := me.Quorum
	if rosterOK && me.Master != "" && me.Master != me.Name {
		l := o.nodes[me.Master]
		m = l.Quorum && l.Term == me.Term && l.Master == me.Master && l.Config == me.Config
	}
	info["term"] = me.Term
	info["state"] = b.Raft.State().String()
	info["members"] = rows
	info["candidates"] = candidates
	info["quorum"] = m
	info["voters"] = voters
	info["required"] = voters/2 + 1
	info["online_voters"] = online
	info["peers_seen"] = rosterOK
	info["directory_ok"] = directoryOK
	info["commit_index"] = me.Committed
	info["durable_index"] = me.Durable
	info["published_index"] = b.ha.liveIndex.Load()
	info["configuration_index"] = me.Config
	info["last_log_index"] = b.Raft.LastIndex()
	info["applied_index"] = b.Raft.AppliedIndex()
	info["recovering"] = !me.Confirmed || me.Live != me.Revision || info["replaying"] == true
	info["incremental"] = b.modernRaft()
	info["published_at"] = me.PublishedAt
	out["members"] = members
	out["raft_info"] = info
}
func (b *Backend) serviceEpoch() string {
	if b.Raft != nil {
		return fmt.Sprint(b.Raft.CurrentTerm())
	}
	if b.pair != nil {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		return fmt.Sprint(b.pair.meta.Generation)
	}
	return "standalone"
}

func haDiskLow(dir string) bool {
	total, free, err := haDiskCapacity(dir)
	return err == nil && total > 0 && (free < 512<<20 || free < total/20)
}

func (b *Backend) legacyCaughtUp(ctx context.Context, v peerInfo) bool {
	p, ok := b.registered(v.Master)
	if !ok || v.Committed == 0 || v.Config == 0 || v.Live != v.Revision || v.Master == v.Name {
		return false
	}
	old, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(p.API, "/")+"/api/status", nil)
	if err != nil {
		return false
	}
	if b.Links.Strict() || b.Config.Cluster.RaftRequireIdentity || p.InstanceID != "" {
		return false
	}
	platform.Expect(old, "backend", p.ID, b.Config.ClusterID, "")
	res, e := b.ha.client.Do(old)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	var st struct {
		Name, Master, Mode string
		Cluster            string `json:"cluster_id"`
		Hash               string `json:"data_hash"`
		Version            string `json:"dns_version"`
		Healthy            bool   `json:"storage_healthy"`
		Schema             int    `json:"ha_schema"`
		Raft               map[string]string
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&st) != nil || st.Schema >= 2 || st.Name != p.ID || st.Master != p.ID || st.Mode != "raft" || st.Cluster != v.Cluster || st.Hash != v.Digest || !st.Healthy || st.Version != b.Engine.Version() {
		return false
	}
	commit, e := strconv.ParseUint(st.Raft["commit_index"], 10, 64)
	return e == nil && commit > 0 && b.Raft.CommitIndex() >= commit && st.Raft["state"] == "Leader" && st.Raft["term"] == strconv.FormatUint(v.Term, 10) && v.Term == b.Raft.CurrentTerm()
}
