// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type pairTask struct {
	Token       string `json:"token,omitempty"`
	ReceiptHash string `json:"receipt_hash,omitempty"`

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

type pairPoint struct {
	Revision uint64 `json:"revision"`
	Hash     string `json:"hash"`
}

type pairMeta struct {
	PeerInstance    string      `json:"peer_instance_id,omitempty"`
	Awaiting        bool        `json:"awaiting,omitempty"`
	Confirmed       bool        `json:"confirmed,omitempty"`
	Checkpoints     []pairPoint `json:"checkpoints,omitempty"`
	Diverged        bool        `json:"diverged,omitempty"`
	LastReplication int64       `json:"last_replication,omitempty"`
	LastSnapshot    int64       `json:"last_snapshot,omitempty"`
	SnapshotBytes   int64       `json:"snapshot_bytes,omitempty"`
	TaskError       string      `json:"task_error,omitempty"`
	CancelBy        string      `json:"cancel_by,omitempty"`

	Identity       string    `json:"identity"`
	Primary        string    `json:"primary"`
	Generation     uint64    `json:"generation"`
	Checkpoint     uint64    `json:"checkpoint"`
	CheckpointHash string    `json:"checkpoint_hash"`
	Task           *pairTask `json:"task,omitempty"`
	Phase          string    `json:"phase,omitempty"`
}

type pairExtra struct {
	Instance         string `json:"instance_id,omitempty"`
	Applying         bool   `json:"applying,omitempty"`
	Schema           int    `json:"schema,omitempty"`
	LastProbe        int64  `json:"last_probe,omitempty"`
	LastReplication  int64  `json:"last_replication,omitempty"`
	OldestPending    int64  `json:"oldest_pending,omitempty"`
	PendingSeconds   int64  `json:"pending_seconds,omitempty"`
	Warning          bool   `json:"warning,omitempty"`
	Protected        bool   `json:"protected,omitempty"`
	ProbeError       string `json:"probe_error,omitempty"`
	ReplicationError string `json:"replication_error,omitempty"`
	SyncMethod       string `json:"sync_method,omitempty"`
	Checkpoint       uint64 `json:"checkpoint,omitempty"`
	CheckpointHash   string `json:"checkpoint_hash,omitempty"`
	ReceiptHash      string `json:"receipt_hash,omitempty"`
	LogEntries       int    `json:"log_entries,omitempty"`
	LogBytes         int64  `json:"log_bytes,omitempty"`
	LastSnapshot     int64  `json:"last_snapshot,omitempty"`
	SnapshotBytes    int64  `json:"snapshot_bytes,omitempty"`
	TransferTotal    int64  `json:"transfer_total,omitempty"`
	TransferBytes    int64  `json:"transfer_bytes,omitempty"`
	CanCancel        bool   `json:"can_cancel,omitempty"`
	CanResume        bool   `json:"can_resume,omitempty"`
	TaskError        string `json:"task_error,omitempty"`
	TaskFingerprint  string `json:"task_fingerprint,omitempty"`
	Unhealthy        bool   `json:"unhealthy,omitempty"`
	Diverged         bool   `json:"diverged,omitempty"`
}
type pairStatus struct {
	pairExtra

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
	senders, receivers                chan struct{}
	rateMu                            sync.Mutex
	nextChunk                         time.Time
	chunkProof                        atomic.Bool
	instance                          atomic.Pointer[string]
	transferRetries, transferTimeouts atomic.Uint64
	creating                          int
	recent                            atomic.Pointer[pairStatus]
	stageMu                           sync.Mutex
	switchCancel                      context.CancelFunc
	dnsReady                          atomic.Bool
	frozen                            atomic.Uint64
	probeSeq                          atomic.Uint64
	verifiedSeq                       uint64
	evidence                          atomic.Pointer[pairEvidence]
	verifyWake                        chan struct{}
	workCancel                        context.CancelFunc
	probeWake, switchWake             chan struct{}
	observedAt                        time.Time
	replicationErr, method            string
	pendingSince                      int64
	protected                         bool
	logEntries                        int
	logBytes                          int64
	transferTotal, transferBytes      atomic.Int64
	transferMu                        sync.Mutex
	previewMu                         sync.Mutex
	previews                          map[string]*pairPreview
	previewBusy                       atomic.Bool

	ctx       context.Context
	cancel    context.CancelFunc
	transfers map[string]pairTransfer
	identity  string
	wake      chan struct{}
	meta      pairMeta
	peer      Peer
	client    *http.Client

	lastSync time.Time
	ready    bool
	sync     string
	err      string
	observed pairStatus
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
		addresses := map[string]bool{}
		for _, p := range c.Cluster.Peers {
			u, err := url.Parse(p.API)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || p.ID == "" || members[p.ID] {
				return errors.New("主备成员必须有唯一名称和有效 API 地址")
			}
			addr := strings.ToLower(u.Scheme + "://" + u.Host)
			if addresses[addr] || strings.TrimSpace(p.ID) != p.ID {
				return errors.New("主备成员的名称和 API 地址必须独立且可识别")
			}
			addresses[addr] = true
			members[p.ID] = true
		}
		if !members[c.Name] || !members[c.Cluster.Primary] {
			return errors.New("主备成员必须包含本节点及 cluster.primary 指定的初始主节点")
		}
		if c.Cluster.WarningEntries == 0 {
			c.Cluster.WarningEntries = 100
		}
		if c.Cluster.WarningTime == 0 {
			c.Cluster.WarningTime = 30 * time.Second
		}
		if c.Cluster.MaxPending == 0 {
			c.Cluster.MaxPending = 1000
		}
		if c.Cluster.MaxDelay == 0 {
			c.Cluster.MaxDelay = 5 * time.Minute
		}
		if c.Cluster.MaxPending < 1 || c.Cluster.WarningEntries < 1 || c.Cluster.MaxDelay < time.Millisecond || c.Cluster.WarningTime < time.Millisecond {
			return errors.New("复制积压上限、提醒条数和时间须为正数")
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
	if err := b.validatePeerLinks(); err != nil {
		return err
	}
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
		client: &http.Client{Transport: b.Links.Transport(), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}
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
	if pin := p.meta.PeerInstance; pin != "" {
		if !validHAInstance(pin) || pin == b.ha.identity.Instance {
			return errors.New("主备实例记录无效")
		}
		p.instance.Store(&pin)
	}
	b.pair = p
	p.identity = identity
	p.senders = make(chan struct{}, b.Config.Cluster.TransferConcurrency)
	p.receivers = make(chan struct{}, b.Config.Cluster.TransferConcurrency)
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
	p.probeWake = make(chan struct{}, 1)
	p.switchWake = make(chan struct{}, 1)
	p.previews = map[string]*pairPreview{}
	state := b.Store.State.Load()
	if len(raw) > 0 && p.meta.Checkpoint > 0 {
		p.meta.Confirmed = true
	}
	if p.meta.Checkpoint > state.Revision || (p.meta.Checkpoint == state.Revision && p.meta.CheckpointHash != b.Store.Digest(state)) {
		p.meta.Diverged = true
		if err = b.Store.SaveReplicaMeta(p.meta); err != nil {
			return err
		}
	}
	if state.Revision > p.meta.Checkpoint {
		p.pendingSince, err = b.Store.ReplicaOldest(p.meta.Checkpoint)
		if err != nil {
			return err
		}
		if p.pendingSince == 0 {
			p.pendingSince = time.Now().Unix()
		}
	}
	b.refreshPairDNSLocked()
	b.pairStatusLocked()
	p.verifyWake = make(chan struct{}, 1)
	b.workers.Add(5)
	go b.verifyProbeLoop()
	go b.pairProbeLoop()
	go b.pairReplicaLoop()
	go b.pairSwitchLoop()
	go b.pairStatisticsLoop()
	return nil
}

func (b *Backend) pairConnectedLocked() bool {
	return b.contactFresh(b.pair.evidence.Load(), time.Now())
}

func (b *Backend) pairWriteReasonLocked() string {
	p := b.pair
	if !b.Store.Healthy.Load() {
		return "业务存储异常"
	}
	proof := p.evidence.Load()
	if !b.contactFresh(proof, time.Now()) {
		p.ready = false
		return "对端失联，节点只读"
	}
	if p.meta.busy() || p.meta.Awaiting {
		return "正在交接主备，节点只读"
	}
	if proof.interrupted > p.verifiedSeq {
		p.ready = false
		return "探测已变化，等待重新确认主备状态"
	}
	if p.sync == "conflict" || p.meta.Diverged {
		return "数据不一致，需要管理员确定主节点"
	}
	if _, _, _, protected := b.pairDebtLocked(); protected && p.meta.Primary == b.Config.Name {
		return "复制积压达到保护阈值，暂停新增写入"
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
	if (p.err != "" || p.replicationErr != "") && syncState == "synced" || p.replicationErr != "" && syncState == "syncing" {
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
	extra := b.pairExtraLocked()
	status := pairStatus{pairExtra: extra, Name: b.Config.Name, Cluster: b.Config.ClusterID, Identity: p.meta.Identity, Primary: p.meta.Primary, Generation: p.meta.Generation,
		Revision: state.Revision, Hash: b.Store.Digest(state), Connected: b.pairConnectedLocked(), ReadOnly: reason != "", Reason: reason,
		Sync: syncState, LastSync: lastSync, Peer: p.peer.ID, PeerRevision: p.observed.Revision, Pending: pending, Task: p.meta.Task, Phase: p.meta.Phase}
	p.recent.Store(&status)
	return status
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
		ctx, stop := context.WithTimeout(ctx, b.Config.Cluster.TransferTimeout)
		defer stop()
		var manifest pairManifest
		if err := b.pairCall(ctx, "POST", "/api/ha/snapshot/start", struct{}{}, &manifest); err != nil {
			return err
		}
		data, err := b.readPairTransfer(ctx, manifest)
		if err != nil {
			return err
		}
		if ptr, ok := out.(*store.SnapshotData); ok {
			*ptr = data
			return nil
		}
		return errors.New("快照接收类型无效")
	}
	var raw []byte
	timeout := b.Config.Cluster.ReplicationTimeout
	large := longPairRoute(route)
	if v, ok := body.(pairSync); ok {
		large = v.Transfer != nil || v.Large != nil
	}
	if large {
		timeout = b.Config.Cluster.TransferTimeout
	}
	if route == "/api/ha/probe" {
		timeout = b.Config.Cluster.ProbeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stopCancel := context.AfterFunc(b.pair.ctx, cancel)
	defer stopCancel()
	var err error
	if st, ok := body.(pairStatus); ok && route == "/api/ha/probe" {
		body = st.legacy()
	}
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
	platform.Expect(req, "backend", b.pair.peer.ID, b.Config.ClusterID, b.pairExpectedInstance())
	resp, err := b.pair.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err = platform.VerifiedBody(resp.Body, 16<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return pairRemoteError(resp.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type pairHTTPError struct {
	Reason  string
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
	return peer.Name == b.pair.peer.ID && peer.Cluster == b.Config.ClusterID && peer.Identity == b.pair.identity && b.checkPairInstance(peer.Instance)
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
	Batch    []store.ReplicaEntry `json:"batch,omitempty"`
	Large    *pairManifest        `json:"large,omitempty"`
	Sender   pairStatus           `json:"sender"`
	Before   string               `json:"before"`
	Entry    *store.ReplicaEntry  `json:"entry,omitempty"`
	Snapshot *store.SnapshotData  `json:"snapshot,omitempty"`
	Transfer *pairManifest        `json:"transfer,omitempty"`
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
			if !b.pairCaller(r) {
				pairReplyError(w, errPairIdentity)
				return
			}
			if longPairRoute(r.URL.Path) {
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(b.Config.Cluster.TransferTimeout + 5*time.Second))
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
		if sender, ok := platform.Caller(r); ok && peer.Instance == "" {
			peer.Instance = sender.Instance
		}
		if !b.validPeer(peer) {
			pairReplyError(w, errPairIdentity)
			return
		}
		// 不让长事务拖住对端的存活检测。忙时只返回上一份已确认状态，禁止把旧状态解释成当前可写。
		if !b.writeMu.TryLock() {
			if view := b.pair.recent.Load(); view != nil {
				st := *view
				st.ReadOnly = true
				st.Reason = "节点正在应用变更"
				st.Applying = true
				st.Sync = "checking"
				e := b.pair.evidence.Load()
				st.Connected = b.contactFresh(e, time.Now())
				st.LastProbe = 0
				st.Unhealthy = !b.Store.Healthy.Load()
				if e != nil && !e.lastOK.IsZero() {
					st.LastProbe = e.lastOK.Unix()
				}
				platform.JSON(w, 200, st)
				return
			}
			b.writeMu.Lock()
		}
		reply := b.pairStatusLocked()
		b.writeMu.Unlock()
		platform.JSON(w, 200, reply)
	}))
	mux.HandleFunc("POST /api/ha/sync", guard(b.receivePairSync))
	mux.HandleFunc("POST /api/ha/catchup", guard(b.serveCatchup))
	mux.HandleFunc("POST /api/ha/cancel", guard(b.cancelPairSwitch))
	mux.HandleFunc("POST /api/ha/abort", guard(b.abortPair))
	mux.HandleFunc("POST /api/ha/resume", guard(b.resumePairSwitch))
	mux.HandleFunc("POST /api/ha/receipt", guard(b.pairReceipt))
	mux.HandleFunc("POST /api/ha/stage", guard(b.stagePair))
	mux.HandleFunc("GET /api/ha/state", guard(b.pairState))
	mux.HandleFunc("GET /api/ha/snapshot", guard(func(w http.ResponseWriter, r *http.Request) {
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
	mux.HandleFunc("POST /api/ha/confirm", guard(b.pairConfirm))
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
	if entry.Before != v.Before || entry.Revision() > v.Sender.Revision {
		return errors.New("恢复日志基础版本不匹配")
	}
	v.Entry = &entry
	return nil
}
