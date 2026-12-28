// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type pairTask struct {
	ID          string            `json:"id"`
	Actor       string            `json:"actor"`
	Target      string            `json:"target"`
	Generation  uint64            `json:"generation"`
	Expected    map[string]string `json:"expected"`
	Force       bool              `json:"force"`
	Revision    uint64            `json:"revision"`
	DNSRevision uint64            `json:"dns_revision"`
	ResultHash  string            `json:"result_hash"`
}

type pairMeta struct {
	Identity       string    `json:"identity"`
	Primary        string    `json:"primary"`
	Generation     uint64    `json:"generation"`
	Checkpoint     uint64    `json:"checkpoint"`
	CheckpointHash string    `json:"checkpoint_hash"`
	Task           *pairTask `json:"task,omitempty"`
	Phase          string    `json:"phase,omitempty"`
}

type pairStatus struct {
	Name         string    `json:"name"`
	Cluster      string    `json:"cluster_id"`
	Identity     string    `json:"identity"`
	Primary      string    `json:"primary"`
	Generation   uint64    `json:"generation"`
	Revision     uint64    `json:"revision"`
	Hash         string    `json:"hash"`
	Connected    bool      `json:"connected"`
	ReadOnly     bool      `json:"read_only"`
	Reason       string    `json:"reason"`
	Sync         string    `json:"sync"`
	LastSync     int64     `json:"last_sync"`
	Peer         string    `json:"peer"`
	PeerRevision uint64    `json:"peer_revision"`
	Pending      uint64    `json:"pending"`
	Task         *pairTask `json:"task,omitempty"`
	Phase        string    `json:"phase,omitempty"`
}

type pairRuntime struct {
	ctx       context.Context
	cancel    context.CancelFunc
	transfers map[string]pairTransfer
	identity  string
	wake      chan struct{}
	meta      pairMeta
	peer      Peer
	client    *http.Client
	lastOK    time.Time
	lastSync  time.Time
	ready     bool
	sync      string
	err       string
	observed  pairStatus
}

func normalizeMode(c *Config) error {
	if c.Cluster.Mode == "" || c.Cluster.Mode == "auto" {
		c.Cluster.Mode = "standalone"
		if c.Cluster.Enabled && len(c.Cluster.Peers) > 1 {
			c.Cluster.Mode = "raft"
			if len(c.Cluster.Peers) == 2 {
				c.Cluster.Mode = "pair"
			}
		}
		if c.Cluster.Mode == "standalone" {
			c.Cluster.Enabled = false
		}
	}
	switch c.Cluster.Mode {
	case "standalone":
		if c.Cluster.Enabled {
			return errors.New("standalone 模式不能启用 cluster.enabled")
		}
	case "raft":
		if len(c.Cluster.Peers) < 3 {
			return errors.New("Raft 模式至少需要三个节点")
		}
		c.Cluster.Enabled = true
	case "pair":
		if len(c.Cluster.Peers) != 2 {
			return errors.New("主备模式必须配置两个节点")
		}
		members := map[string]bool{}
		for _, p := range c.Cluster.Peers {
			u, err := url.Parse(p.API)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || p.ID == "" || members[p.ID] {
				return errors.New("主备成员必须有唯一名称和有效 API 地址")
			}
			members[p.ID] = true
		}
		if !members[c.Name] || !members[c.Cluster.Primary] {
			return errors.New("主备成员必须包含本节点及 cluster.primary 指定的初始主节点")
		}
		if c.Cluster.ProbeInterval == 0 {
			c.Cluster.ProbeInterval = 2 * time.Second
		}
		if c.Cluster.ProbeTimeout == 0 {
			c.Cluster.ProbeTimeout = 2 * time.Second
		}
		if c.Cluster.ReplicationTimeout == 0 {
			c.Cluster.ReplicationTimeout = 30 * time.Second
		}
		if c.Cluster.FailureTimeout == 0 {
			c.Cluster.FailureTimeout = 10 * time.Second
		}
		if c.Cluster.LogEntries == 0 {
			c.Cluster.LogEntries = 1024
		}
		if c.Cluster.ProbeInterval < time.Millisecond || c.Cluster.ProbeTimeout < time.Millisecond || c.Cluster.ReplicationTimeout < time.Millisecond || c.Cluster.FailureTimeout <= c.Cluster.ProbeInterval+c.Cluster.ProbeTimeout || c.Cluster.LogEntries < 1 {
			return errors.New("主备探测时间须为正，失联阈值须大于间隔与超时之和，日志条数须为正")
		}
	default:
		return errors.New("cluster.mode 必须为 standalone、pair 或 raft")
	}
	return nil
}

func (b *Backend) startPair() error {
	if err := b.Store.InitReplica(); err != nil {
		return err
	}
	peers := b.Config.Cluster.Peers
	ids := []string{peers[0].ID, peers[1].ID}
	if ids[0] > ids[1] {
		ids[0], ids[1] = ids[1], ids[0]
	}
	identity := model.Hash([]string{b.Config.ClusterID, ids[0], ids[1], b.Config.Cluster.Primary})
	p := &pairRuntime{meta: pairMeta{Identity: identity, Primary: b.Config.Cluster.Primary, Generation: 1}, sync: "checking",
		client: &http.Client{Transport: platform.NewTransport(b.Config.InternalPassword, nil), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, peer := range peers {
		if peer.ID != b.Config.Name {
			p.peer = peer
		}
	}
	raw, err := b.Store.ReplicaMeta()
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &p.meta); err != nil {
			return err
		}
		if p.meta.Identity != identity {
			return errors.New("主备成员或初始主节点与持久化身份不一致")
		}
	} else {
		p.meta.Checkpoint = b.Store.State.Load().Revision
		p.meta.CheckpointHash = b.Store.Digest(b.Store.State.Load())
		if err = b.Store.SaveReplicaMeta(p.meta); err != nil {
			return err
		}
	}
	b.pair = p
	p.identity = identity
	p.wake = make(chan struct{}, 1)
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.transfers = map[string]pairTransfer{}
	if files, e := os.ReadDir(filepath.Join(b.Config.DataDir, "transfers")); e == nil {
		for _, file := range files {
			if file.Type().IsRegular() && strings.HasPrefix(file.Name(), "snapshot-") {
				if e = os.Remove(filepath.Join(b.Config.DataDir, "transfers", file.Name())); e != nil {
					return e
				}
			}
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	b.Store.Replication = true
	b.Store.ReplicaLogLimit = b.Config.Cluster.LogEntries
	b.workers.Add(1)
	go func() {
		defer b.workers.Done()
		ticker := time.NewTicker(b.Config.Cluster.ProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-b.stop:
				return
			case <-ticker.C:
			case <-p.wake:
			}
			b.pairStep()
		}
	}()
	return nil
}

func (b *Backend) pairConnectedLocked() bool {
	return !b.pair.lastOK.IsZero() && time.Since(b.pair.lastOK) < b.Config.Cluster.FailureTimeout
}

func (b *Backend) pairWriteReasonLocked() string {
	p := b.pair
	if !b.Store.Healthy.Load() {
		return "业务存储异常"
	}
	if !b.pairConnectedLocked() {
		p.ready = false
		return "对端失联，节点只读"
	}
	if p.meta.Task != nil && p.meta.Phase != "done" {
		return "正在交接主备，节点只读"
	}
	if p.sync == "conflict" {
		return "数据不一致，需要管理员确定主节点"
	}
	if !p.ready {
		return "正在核对或恢复数据，节点只读"
	}
	if p.meta.Primary != b.Config.Name {
		return "备节点只读"
	}
	return ""
}

func (b *Backend) pairStatusLocked() pairStatus {
	p := b.pair
	state := b.Store.State.Load()
	reason := b.pairWriteReasonLocked()
	syncState := p.sync
	if !b.pairConnectedLocked() {
		syncState = "offline"
	}
	if p.err != "" && syncState != "offline" && syncState != "conflict" {
		syncState = "error"
	}
	var pending uint64
	var lastSync int64
	if !p.lastSync.IsZero() {
		lastSync = p.lastSync.Unix()
	}
	if state.Revision > p.observed.Revision {
		pending = state.Revision - p.observed.Revision
	} else {
		pending = p.observed.Revision - state.Revision
	}
	return pairStatus{Name: b.Config.Name, Cluster: b.Config.ClusterID, Identity: p.meta.Identity, Primary: p.meta.Primary, Generation: p.meta.Generation,
		Revision: state.Revision, Hash: b.Store.Digest(state), Connected: b.pairConnectedLocked(), ReadOnly: reason != "", Reason: reason,
		Sync: syncState, LastSync: lastSync, Peer: p.peer.ID, PeerRevision: p.observed.Revision, Pending: pending, Task: p.meta.Task, Phase: p.meta.Phase}
}

func (b *Backend) haStatus() any {
	if b.pair == nil {
		return nil
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	return b.pairStatusLocked()
}

func (b *Backend) pairCall(ctx context.Context, method, route string, body any, out any) error {
	if method == "GET" && route == "/api/ha/snapshot" {
		var manifest pairManifest
		if err := b.pairCall(ctx, "POST", "/api/ha/snapshot/start", struct{}{}, &manifest); err != nil {
			return err
		}
		data, err := b.readPairTransfer(ctx, manifest)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	var raw []byte
	timeout := b.Config.Cluster.ReplicationTimeout
	if route == "/api/ha/probe" {
		timeout = b.Config.Cluster.ProbeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stopCancel := context.AfterFunc(b.pair.ctx, cancel)
	defer stopCancel()
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(b.pair.peer.API, "/")+route, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.pair.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return &pairHTTPError{Code: resp.StatusCode, Message: fmt.Sprintf("对端接口 %s 返回 %d: %s", route, resp.StatusCode, raw)}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type pairHTTPError struct {
	Code    int
	Message string
}

func (e *pairHTTPError) Error() string { return e.Message }

func savePairBackup(file string, raw []byte) error {
	if existing, err := os.ReadFile(file); err == nil {
		var data struct {
			Snapshot store.SnapshotData `json:"snapshot"`
			SHA256   string             `json:"sha256"`
		}
		if json.Unmarshal(existing, &data) != nil || data.SHA256 == "" || data.SHA256 != model.Hash(data.Snapshot) {
			return errors.New("切换备份损坏")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

func (b *Backend) validPeer(peer pairStatus) bool {
	return peer.Name == b.pair.peer.ID && peer.Cluster == b.Config.ClusterID && peer.Identity == b.pair.identity
}

func (b *Backend) pairStep() {
	ctx := b.pair.ctx
	b.writeMu.Lock()
	local := b.pairStatusLocked()
	job := b.pair.meta.Task
	resume := job != nil && b.pair.meta.Phase != "done" && b.Config.Name < b.pair.peer.ID
	b.writeMu.Unlock()
	if resume {
		_ = b.runPairSwitch(ctx, *job)
		return
	}
	var peer pairStatus
	if err := b.pairCall(ctx, "POST", "/api/ha/probe", local, &peer); err != nil {
		b.writeMu.Lock()
		b.pair.err = err.Error()
		if !b.pairConnectedLocked() {
			b.pair.ready = false
		}
		b.writeMu.Unlock()
		return
	}
	b.writeMu.Lock()
	p := b.pair
	if !b.validPeer(peer) {
		p.ready = false
		p.sync = "conflict"
		p.err = "主备身份不匹配"
		b.writeMu.Unlock()
		return
	}
	wasConnected := b.pairConnectedLocked()
	p.lastOK = time.Now()
	p.observed = peer
	p.err = ""
	if !wasConnected || !peer.Connected {
		p.ready = false
	}
	if p.meta.Task != nil && p.meta.Phase != "done" || peer.Task != nil && peer.Phase != "done" {
		p.ready = false
		p.sync = "switching"
		b.writeMu.Unlock()
		return
	}
	if peer.Generation != p.meta.Generation || peer.Primary != p.meta.Primary {
		p.ready = false
		p.sync = "conflict"
		b.writeMu.Unlock()
		return
	}
	st := b.Store.State.Load()
	if peer.Hash == b.Store.Digest(st) && peer.Revision == st.Revision {
		p.sync = "synced"
		p.ready = peer.Connected
		p.lastSync = time.Now()
		if p.meta.Checkpoint != st.Revision || p.meta.CheckpointHash != peer.Hash {
			meta := p.meta
			meta.Checkpoint = st.Revision
			meta.CheckpointHash = peer.Hash
			if err := b.Store.SaveReplicaMeta(meta); err != nil {
				p.ready = false
				p.err = err.Error()
			} else {
				p.meta = meta
			}
		}
		if err := b.Store.TrimReplica(b.Config.Cluster.LogEntries); err != nil {
			p.ready = false
			p.err = err.Error()
		}
		b.writeMu.Unlock()
		return
	}
	p.sync = "syncing"
	// 复制由失联前双方确认的主节点驱动。备节点不能把自己的分叉推给主节点。
	if p.meta.Primary != b.Config.Name {
		b.writeMu.Unlock()
		return
	}
	if peer.Revision > st.Revision {
		p.ready = false
		b.writeMu.Unlock()
		var recovery pairSync
		err := b.pairCall(ctx, "POST", "/api/ha/catchup", local, &recovery)
		if err == nil {
			err = b.readRestoreEntry(ctx, &recovery)
		}
		if err == nil && recovery.Transfer != nil {
			data, e := b.readPairTransfer(ctx, *recovery.Transfer)
			err = e
			recovery.Snapshot = &data
		}
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		if err != nil {
			p.sync = "conflict"
			p.err = err.Error()
			return
		}
		if p.meta.Generation != local.Generation || b.Store.Digest(b.Store.State.Load()) != local.Hash || !b.validPeer(recovery.Sender) {
			return
		}
		switch {
		case recovery.Entry != nil:
			err = b.Store.ApplyReplica(*recovery.Entry)
		case recovery.Snapshot != nil && model.Hash(recovery.Snapshot.State) == recovery.Sender.Hash:
			err = b.Store.InstallReplica(*recovery.Snapshot, nil)
		default:
			err = errors.New("对端缺少可核对的恢复数据")
		}
		if err != nil {
			p.sync = "conflict"
			p.err = err.Error()
			return
		}
		b.publish()
		return
	}
	entry, err := b.Store.ReplicaNext(peer.Revision, peer.Hash)
	proven := peer.Revision == p.meta.Checkpoint && peer.Hash == p.meta.CheckpointHash
	if !proven {
		h, e := b.Store.ReplicaHash(peer.Revision)
		proven = e == nil && h != "" && h == peer.Hash
	}
	if err != nil {
		p.err = err.Error()
		p.ready = false
		b.writeMu.Unlock()
		return
	}
	if entry == nil && !proven {
		p.ready = false
		p.sync = "conflict"
		b.writeMu.Unlock()
		return
	}
	var transfer *pairManifest
	if entry == nil {
		data, e := b.Store.ExportReplica()
		if e != nil {
			p.ready = false
			p.err = e.Error()
			b.writeMu.Unlock()
			return
		}
		manifest, e := b.createPairTransferLocked(data)
		if e != nil {
			p.ready = false
			p.err = e.Error()
			b.writeMu.Unlock()
			return
		}
		transfer = &manifest
	}
	request := pairSync{Sender: local, Before: peer.Hash, Entry: entry, Transfer: transfer}
	if e := b.packRestoreLocked(&request); e != nil {
		p.err = e.Error()
		p.ready = false
		b.writeMu.Unlock()
		return
	}
	request.Sender = b.pairStatusLocked()
	b.writeMu.Unlock()
	var accepted pairStatus
	err = b.pairCall(ctx, "POST", "/api/ha/sync", request, &accepted)
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if err != nil {
		p.err = err.Error()
		return
	}
	if !b.validPeer(accepted) {
		p.ready = false
		p.sync = "conflict"
		return
	}
	p.observed = accepted
	if b.Store.State.Load().Revision > accepted.Revision {
		b.wakePair()
	}
}

func (b *Backend) wakePair() {
	if b.pair != nil {
		select {
		case b.pair.wake <- struct{}{}:
		default:
		}
	}
}

type pairSync struct {
	Large    *pairManifest       `json:"large,omitempty"`
	Sender   pairStatus          `json:"sender"`
	Before   string              `json:"before"`
	Entry    *store.ReplicaEntry `json:"entry,omitempty"`
	Snapshot *store.SnapshotData `json:"snapshot,omitempty"`
	Transfer *pairManifest       `json:"transfer,omitempty"`
}

func (b *Backend) pairRoutes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	guard := func(fn http.HandlerFunc) http.HandlerFunc {
		return wrap(func(w http.ResponseWriter, r *http.Request) {
			if b.pair == nil {
				platform.Error(w, 400, errors.New("当前节点未启用主备模式"))
				return
			}
			select {
			case <-b.pair.ctx.Done():
				platform.Error(w, 503, errors.New("节点正在停止"))
				return
			default:
			}
			fn(w, r)
		})
	}
	b.pairTransferRoutes(mux, guard)
	mux.HandleFunc("POST /api/ha/probe", guard(func(w http.ResponseWriter, r *http.Request) {
		var peer pairStatus
		if err := platform.Decode(w, r, &peer); err != nil {
			platform.Error(w, 400, err)
			return
		}
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		if !b.validPeer(peer) {
			platform.Error(w, 409, errors.New("主备身份不匹配"))
			return
		}
		platform.JSON(w, 200, b.pairStatusLocked())
	}))
	mux.HandleFunc("POST /api/ha/sync", guard(b.receivePairSync))
	mux.HandleFunc("POST /api/ha/catchup", guard(func(w http.ResponseWriter, r *http.Request) {
		var peer pairStatus
		if err := platform.Decode(w, r, &peer); err != nil {
			platform.Error(w, 400, err)
			return
		}
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		p := b.pair
		if !b.validPeer(peer) || peer.Primary != p.meta.Primary || peer.Generation != p.meta.Generation || peer.Name != p.meta.Primary || p.meta.Task != nil && p.meta.Phase != "done" {
			platform.Error(w, 409, errors.New("恢复角色不匹配"))
			return
		}
		entry, err := b.Store.ReplicaNext(peer.Revision, peer.Hash)
		if err != nil {
			platform.Error(w, 503, err)
			return
		}
		out := pairSync{Sender: b.pairStatusLocked(), Before: peer.Hash, Entry: entry}
		if entry == nil {
			h, e := b.Store.ReplicaHash(peer.Revision)
			if e != nil || !(h != "" && h == peer.Hash || p.meta.Checkpoint == peer.Revision && p.meta.CheckpointHash == peer.Hash) {
				platform.Error(w, 409, errors.New("无法证明共同历史，需要人工恢复"))
				return
			}
			data, e := b.Store.ExportReplica()
			if e != nil {
				platform.Error(w, 503, e)
				return
			}
			manifest, e := b.createPairTransferLocked(data)
			if e != nil {
				platform.Error(w, 503, e)
				return
			}
			out.Transfer = &manifest
		}
		if e := b.packRestoreLocked(&out); e != nil {
			platform.Error(w, 503, e)
			return
		}
		platform.JSON(w, 200, out)
	}))
	mux.HandleFunc("GET /api/ha/snapshot", guard(func(w http.ResponseWriter, r *http.Request) {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		data, err := b.Store.ExportReplica()
		if err != nil {
			platform.Error(w, 503, err)
			return
		}
		platform.JSON(w, 200, data)
	}))
	mux.HandleFunc("POST /api/ha/preview", guard(b.previewPairSwitch))
	mux.HandleFunc("POST /api/ha/switch", guard(b.switchPair))
	mux.HandleFunc("POST /api/ha/prepare", guard(b.preparePair))
	mux.HandleFunc("POST /api/ha/install", guard(b.installPair))
	mux.HandleFunc("POST /api/ha/finish", guard(b.finishPair))
}

func (b *Backend) receivePairSync(w http.ResponseWriter, r *http.Request) {
	var v pairSync
	if err := platform.Decode(w, r, &v); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if err := b.readRestoreEntry(r.Context(), &v); err != nil {
		platform.Error(w, 409, err)
		return
	}
	if v.Transfer != nil {
		if v.Snapshot != nil || v.Entry != nil {
			platform.Error(w, 400, errors.New("快照传输字段冲突"))
			return
		}
		data, err := b.readPairTransfer(r.Context(), *v.Transfer)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		v.Snapshot = &data
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	if !b.validPeer(v.Sender) || v.Sender.Primary != v.Sender.Name || v.Sender.Primary != p.meta.Primary || v.Sender.Generation != p.meta.Generation || p.meta.Task != nil && p.meta.Phase != "done" || v.Before != b.Store.Digest(b.Store.State.Load()) {
		platform.Error(w, 409, errors.New("复制身份、角色或基础数据已变化"))
		return
	}
	var err error
	switch {
	case v.Entry != nil && v.Snapshot == nil:
		err = b.Store.ApplyReplica(*v.Entry)
	case v.Snapshot != nil && v.Entry == nil:
		if v.Snapshot.State.Revision < v.Sender.Revision || model.Hash(v.Snapshot.State) != v.Sender.Hash {
			err = errors.New("同步快照摘要不匹配")
		} else {
			err = b.Store.InstallReplica(*v.Snapshot, nil)
		}
	default:
		err = errors.New("同步必须包含一条日志或一个快照")
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	b.publish()
	platform.JSON(w, 200, b.pairStatusLocked())
}

func (b *Backend) previewPairSwitch(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Target string `json:"target"`
	}
	if err := platform.Decode(w, r, &input); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if input.Target != b.Config.Name && input.Target != b.pair.peer.ID {
		platform.Error(w, 400, errors.New("目标不属于当前主备组"))
		return
	}
	b.writeMu.Lock()
	local := b.pairStatusLocked()
	data, err := b.Store.ExportReplica()
	b.writeMu.Unlock()
	if err != nil {
		platform.Error(w, 503, err)
		return
	}
	var peer pairStatus
	var other store.SnapshotData
	if err = b.pairCall(r.Context(), "POST", "/api/ha/probe", local, &peer); err == nil {
		err = b.pairCall(r.Context(), "GET", "/api/ha/snapshot", nil, &other)
	}
	if err != nil || !b.validPeer(peer) || peer.Hash != model.Hash(other.State) {
		platform.Error(w, 409, errors.New("双方需在线且数据快照稳定后才能预览切换"))
		return
	}
	before, after := other.State, data.State
	if input.Target == peer.Name {
		before, after = data.State, other.State
	}
	gen := local.Generation
	if peer.Generation > gen {
		gen = peer.Generation
	}
	revision := data.State.Revision
	if other.State.Revision > revision {
		revision = other.State.Revision
	}
	dnsRevision := data.State.DNSRevision
	if other.State.DNSRevision > dnsRevision {
		dnsRevision = other.State.DNSRevision
	}
	result := after
	result.Revision = revision + 1
	result.DNSRevision = dnsRevision + 1
	platform.JSON(w, 200, map[string]any{"target": input.Target, "generation": gen + 1, "expected": map[string]string{local.Name: local.Hash, peer.Name: peer.Hash}, "force": local.Hash != peer.Hash, "counts": map[string]any{local.Name: nodeCounts(data.State), peer.Name: nodeCounts(other.State)}, "dns_revisions": map[string]uint64{local.Name: data.State.DNSRevision, peer.Name: other.State.DNSRevision}, "changes": model.Diff(before, after), "nodes": []pairStatus{local, peer}, "revision": result.Revision, "dns_revision": result.DNSRevision, "result_hash": model.Hash(result)})
}

func (b *Backend) switchPair(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if b.Config.Name > b.pair.peer.ID {
		var out any
		if err := b.pairCall(r.Context(), "POST", "/api/ha/switch", task, &out); err != nil {
			platform.Error(w, 409, err)
			return
		}
		platform.JSON(w, 200, out)
		return
	}
	if err := b.runPairSwitch(r.Context(), task); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]any{"ok": true, "id": task.ID})
}

func (b *Backend) preparePairTask(task pairTask) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	if task.ID == "" || len(task.ID) > 128 || task.Actor == "" || (task.Target != b.Config.Name && task.Target != p.peer.ID) || len(task.Expected) != 2 {
		return errors.New("切换操作标识、操作者、目标或预览无效")
	}
	if p.meta.Task != nil && p.meta.Task.ID == task.ID {
		if model.Hash(p.meta.Task) != model.Hash(task) {
			return errors.New("切换 ID 已用于不同请求")
		}
		return nil
	}
	if p.meta.Task != nil && p.meta.Phase != "done" {
		return errors.New("已有主备切换正在恢复，请重试原操作")
	}
	if task.Generation <= p.meta.Generation || task.Expected[b.Config.Name] != b.Store.Digest(b.Store.State.Load()) {
		return errors.New("数据或角色已改变，请重新预览")
	}
	if task.Revision <= b.Store.State.Load().Revision || task.DNSRevision <= b.Store.State.Load().DNSRevision || len(task.ResultHash) != 64 {
		return errors.New("覆盖后的数据版本须高于双方现有版本")
	}
	if !task.Force && task.Expected[b.Config.Name] != task.Expected[p.peer.ID] {
		return errors.New("数据不同，需要明确确认强制覆盖")
	}
	data, err := b.Store.ExportReplica()
	if err != nil {
		return err
	}
	backup, _ := json.Marshal(map[string]any{"meta": p.meta, "snapshot": data, "task": task, "sha256": model.Hash(data)})
	dir := filepath.Join(b.Config.DataDir, "recovery")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// 备份文件名来自摘要，操作 ID 不参与路径拼接。
	file := filepath.Join(dir, model.Hash(task)+".json")
	err = savePairBackup(file, backup)
	if err != nil {
		return err
	}
	ev := store.Event{ID: task.ID, Actor: task.Actor, Time: time.Now().Unix(), Action: "pair.switch." + model.Hash(task), Result: "requested", Changes: []model.Change{}}
	if old, e := b.Store.GetEvent(task.ID); e != nil {
		return e
	} else if old != nil && (old.Actor != ev.Actor || old.Action != ev.Action) {
		return errors.New("操作 ID 已用于其他切换请求")
	}
	if err = b.Store.LocalEvent(ev); err != nil {
		return err
	}
	meta := p.meta
	meta.Task = &task
	meta.Phase = "prepared"
	if err = b.Store.SaveReplicaMeta(meta); err != nil {
		return err
	}
	p.meta = meta
	p.ready = false
	p.sync = "switching"
	return nil
}

func (b *Backend) preparePair(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if err := b.preparePairTask(task); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}

type pairInstall struct {
	Task     pairTask           `json:"task"`
	Data     store.SnapshotData `json:"data"`
	Transfer *pairManifest      `json:"transfer,omitempty"`
}

func (b *Backend) installPairData(input pairInstall) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	if p.meta.Task == nil || model.Hash(p.meta.Task) != model.Hash(input.Task) {
		return errors.New("没有匹配的切换准备记录")
	}
	if p.meta.Phase == "done" || p.meta.Phase == "installed" {
		return nil
	}
	if hash := model.Hash(input.Data.State); hash != input.Task.Expected[input.Task.Target] && hash != input.Task.ResultHash {
		return errors.New("覆盖数据与预览选择的源数据不一致")
	}
	input.Data.State.Revision = input.Task.Revision
	input.Data.State.DNSRevision = input.Task.DNSRevision
	if model.Hash(input.Data.State) != input.Task.ResultHash {
		return errors.New("覆盖结果与预览摘要不一致")
	}
	meta := p.meta
	meta.Primary = input.Task.Target
	meta.Generation = input.Task.Generation
	meta.Phase = "installed"
	meta.Checkpoint = input.Data.State.Revision
	meta.CheckpointHash = model.Hash(input.Data.State)
	event, err := b.Store.GetEvent(input.Task.ID)
	if err != nil {
		return err
	}
	if event == nil {
		return errors.New("切换审计不存在")
	}
	event.Changes = append([]model.Change{{Kind: "pair.role", ID: b.Config.ClusterID,
		Before: map[string]any{"primary": p.meta.Primary, "generation": p.meta.Generation},
		After:  map[string]any{"primary": meta.Primary, "generation": meta.Generation}}}, model.Diff(*b.Store.State.Load(), input.Data.State)...)
	if err = b.Store.FinishEvent(*event); err != nil {
		return err
	}
	if err := b.Store.InstallReplica(input.Data, meta); err != nil {
		return err
	}
	p.meta = meta
	p.ready = false
	b.publish()
	return nil
}

func (b *Backend) installPair(w http.ResponseWriter, r *http.Request) {
	var input pairInstall
	if err := platform.Decode(w, r, &input); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if input.Transfer != nil {
		data, err := b.readPairTransfer(r.Context(), *input.Transfer)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		input.Data = data
	}
	if err := b.installPairData(input); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}

func (b *Backend) finishPairTask(task pairTask) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	if p.meta.Task == nil || model.Hash(p.meta.Task) != model.Hash(task) || p.meta.Phase == "prepared" {
		return errors.New("切换数据安装未确认")
	}
	if p.meta.Phase == "done" {
		return nil
	}
	event, err := b.Store.GetEvent(task.ID)
	if err != nil {
		return err
	}
	if event == nil {
		return errors.New("切换审计不存在")
	}
	event.Result = "success"
	if err = b.Store.FinishEvent(*event); err != nil {
		return err
	}
	meta := p.meta
	meta.Phase = "done"
	if err = b.Store.SaveReplicaMeta(meta); err != nil {
		return err
	}
	p.meta = meta
	p.ready = false
	p.sync = "checking"
	return nil
}

func (b *Backend) finishPair(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if err := b.finishPairTask(task); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}

func (b *Backend) runPairSwitch(ctx context.Context, task pairTask) error {
	b.switchMu.Lock()
	defer b.switchMu.Unlock()
	if err := b.preparePairTask(task); err != nil {
		return err
	}
	if err := b.pairCall(ctx, "POST", "/api/ha/prepare", task, nil); err != nil {
		// 明确拒绝表示对端没有进入准备阶段，本地可解除本次准备。
		var rejected *pairHTTPError
		if errors.As(err, &rejected) && rejected.Code == 409 {
			b.writeMu.Lock()
			if b.pair.meta.Phase == "prepared" && b.pair.meta.Task != nil && b.pair.meta.Task.ID == task.ID {
				meta := b.pair.meta
				meta.Task = nil
				meta.Phase = ""
				if saveErr := b.Store.SaveReplicaMeta(meta); saveErr == nil {
					b.pair.meta = meta
					b.pair.ready = false
				}
				if ev, e := b.Store.GetEvent(task.ID); e == nil && ev != nil {
					ev.Result = "failed: " + err.Error()
					_ = b.Store.FinishEvent(*ev)
				}
			}
			b.writeMu.Unlock()
		}
		return err
	}
	var data store.SnapshotData
	b.writeMu.Lock()
	installed := b.pair.meta.Phase == "installed" || b.pair.meta.Phase == "done"
	if task.Target == b.Config.Name || installed {
		var err error
		data, err = b.Store.ExportReplica()
		if err != nil {
			b.writeMu.Unlock()
			return err
		}
	}
	b.writeMu.Unlock()
	if task.Target != b.Config.Name && !installed {
		if err := b.pairCall(ctx, "GET", "/api/ha/snapshot", nil, &data); err != nil {
			return err
		}
	}
	input := pairInstall{Task: task, Data: data}
	if err := b.installPairData(input); err != nil {
		return err
	}
	b.writeMu.Lock()
	manifest, err := b.createPairTransferLocked(data)
	b.writeMu.Unlock()
	if err != nil {
		return err
	}
	input.Data = store.SnapshotData{}
	input.Transfer = &manifest
	if err := b.pairCall(ctx, "POST", "/api/ha/install", input, nil); err != nil {
		return err
	}
	if err := b.pairCall(ctx, "POST", "/api/ha/finish", task, nil); err != nil {
		return err
	}
	return b.finishPairTask(task)
}

// 只为超过单次消息上限的完整恢复日志分块。接收方在校验整笔摘要后沿用原事务。
func (b *Backend) packRestoreLocked(v *pairSync) error {
	if v.Entry == nil || !v.Entry.Chunked {
		return nil
	}
	m, err := b.createPairTransferLocked(v.Entry)
	if err != nil {
		return err
	}
	v.Large = &m
	v.Entry = nil
	return nil
}
func (b *Backend) readRestoreEntry(ctx context.Context, v *pairSync) error {
	if v.Large == nil {
		return nil
	}
	if v.Transfer != nil || v.Entry != nil || v.Snapshot != nil || v.Large.Size > 32<<20 {
		return errors.New("恢复日志传输无效")
	}
	var entry store.ReplicaEntry
	if err := b.readTransferBlob(ctx, *v.Large, &entry); err != nil {
		return err
	}
	if entry.Before != v.Before || entry.State.Revision > v.Sender.Revision {
		return errors.New("恢复日志基础版本不匹配")
	}
	v.Entry = &entry
	return nil
}
