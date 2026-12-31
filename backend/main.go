// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hashicorp/raft"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/resolver"
	"hmengine-dns/backend/internal/store"
)

type Peer struct {
	InstanceID string `yaml:"instance_id" json:"-"`
	ID         string `yaml:"id"`
	Raft       string `yaml:"raft"`
	API        string `yaml:"api"`
}
type ClusterConfig struct {
	RaftPasswordFile         string        `yaml:"raft_password_file" json:"-"`
	RaftPreviousPasswordFile string        `yaml:"raft_previous_password_file" json:"-"`
	RaftSignPrevious         bool          `yaml:"raft_sign_previous"`
	RaftPreviousUntil        string        `yaml:"raft_previous_until"`
	RaftCertificateTTL       time.Duration `yaml:"raft_certificate_ttl"`
	RaftRenewBefore          time.Duration `yaml:"raft_renew_before"`
	RaftRequireIdentity      bool          `yaml:"raft_require_identity"`
	PairRequireIdentity      bool          `yaml:"pair_require_identity"`
	TransferTimeout          time.Duration `yaml:"transfer_timeout"`
	TransferIdleTimeout      time.Duration `yaml:"transfer_idle_timeout"`
	TransferRate             string        `yaml:"transfer_rate"`
	TransferConcurrency      int           `yaml:"transfer_concurrency"`
	TransferRetries          *int          `yaml:"transfer_retries"`
	WriteTimeout             time.Duration `yaml:"write_timeout"`
	SnapshotInterval         time.Duration `yaml:"snapshot_interval"`
	SnapshotThreshold        uint64        `yaml:"snapshot_threshold"`
	TrailingLogs             uint64        `yaml:"trailing_logs"`
	InitialVoters            []string      `yaml:"initial_voters"`
	WarningEntries           int           `yaml:"replication_warning_entries"`
	WarningTime              time.Duration `yaml:"replication_warning_time"`
	MaxPending               int           `yaml:"replication_max_pending"`
	MaxDelay                 time.Duration `yaml:"replication_max_delay"`
	Mode                     string        `yaml:"mode"`
	Primary                  string        `yaml:"primary"`
	ProbeInterval            time.Duration `yaml:"probe_interval"`
	ProbeTimeout             time.Duration `yaml:"probe_timeout"`
	ReplicationTimeout       time.Duration `yaml:"replication_timeout"`
	FailureTimeout           time.Duration `yaml:"failure_timeout"`
	LogEntries               int           `yaml:"log_entries"`
	Enabled                  bool          `yaml:"enabled"`
	Bootstrap                bool          `yaml:"bootstrap"`
	Listen                   string        `yaml:"listen"`
	Advertise                string        `yaml:"advertise"`
	Peers                    []Peer        `yaml:"peers"`
}
type Config struct {
	platform.LinkConfig `yaml:",inline" json:"-"`
	Storage             store.StorageConfig `yaml:"storage"`
	Checks              serviceConfig       `yaml:"service_checks"`
	Pool                resolver.PoolConfig `yaml:"upstream_pool"`
	InternalPassword    string              `yaml:"internal_password" json:"-"`
	Name                string              `yaml:"name"`
	ClusterID           string              `yaml:"cluster_id"`
	DataDir             string              `yaml:"data_dir"`
	DNSListen           string              `yaml:"dns_listen"`
	HTTP                platform.HTTPConfig `yaml:"http"`
	Cluster             ClusterConfig       `yaml:"cluster"`
	AuditRetention      time.Duration       `yaml:"audit_retention"`
	QueryTimeout        time.Duration       `yaml:"query_timeout"`
	MaxPending          int                 `yaml:"audit_max_pending"`
	AuditMaxEvents      int                 `yaml:"audit_max_events"`
	MaxUpstream         int                 `yaml:"max_upstream_queries"`
}
type Backend struct {
	Links                       *platform.Links
	storage                     storageRuntime
	directoryLock               *os.File
	ha                          haRuntime
	services                    serviceMonitor
	workspace                   workCatalog
	restores                    restoreStaging
	auditBusy                   atomic.Int32
	diagnosticBusy              atomic.Int32
	publishMu                   sync.Mutex
	maintenance                 atomic.Pointer[maintenance]
	maintenanceError, loadError atomic.Value
	nodeStarted                 int64
	routingMu                   sync.Mutex
	routingNext                 time.Time
	routingBusy                 int
	blockMu                     sync.Mutex
	blockState                  *model.State
	blockInfo                   *blockAnalysis
	libraryMu                   sync.Mutex
	library                     *commonIndex
	Config                      Config
	Store                       *store.Store
	Engine                      *resolver.Engine
	Raft                        *raft.Raft
	raftDB                      *store.RaftDB
	transport                   *raft.NetworkTransport
	paused                      atomic.Bool
	stop                        chan struct{}
	closeOnce                   sync.Once
	workers                     sync.WaitGroup
	controlMu                   sync.Mutex
	writeMu                     sync.Mutex
	pair                        *pairRuntime
	switchMu                    sync.Mutex
}

func Open(c Config) (b *Backend, err error) {
	if err = c.Checks.validate(); err != nil {
		return nil, err
	}
	if err = normalizeMode(&c); err != nil {
		return nil, err
	}
	if c.Name == "" || c.ClusterID == "" || c.DataDir == "" {
		return nil, errors.New("必须配置节点名称、cluster_id 和 data_dir")
	}
	links, err := platform.OpenLinks(&c.LinkConfig, &c.InternalPassword, "backend", c.Name, c.ClusterID, "", &c.HTTP)
	if err != nil {
		return nil, err
	}
	if err = c.HTTP.Validate(); err != nil {
		return nil, err
	}
	if c.QueryTimeout <= 0 {
		c.QueryTimeout = 3 * time.Second
	}
	if c.AuditRetention <= 0 {
		c.AuditRetention = 30 * 24 * time.Hour
	}
	if err = validateHA(&c); err != nil {
		return nil, err
	}
	c.Storage = c.Storage.Defaults()
	c.Storage.ProgramVersion = Version
	if err = c.Storage.Validate(); err != nil {
		return nil, err
	}
	lock, err := prepareDirectory(&c)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	s, err := store.OpenWithConfig(c.DataDir, c.Storage)
	if err != nil {
		return nil, err
	}
	b = &Backend{Links: links, directoryLock: lock, Config: c, Store: s, Engine: resolver.New(), stop: make(chan struct{})}
	if b.ha.identity, err = bindStore(c, s); err != nil {
		s.Close()
		return nil, err
	}
	links.SetInstance(b.ha.identity.Instance)
	if c.MaxPending > 0 {
		s.MaxPending = c.MaxPending
	}
	if c.AuditMaxEvents <= 0 {
		c.AuditMaxEvents = 100000
	}
	s.MaxEvents = c.AuditMaxEvents
	b.Config = c
	if err = b.Engine.Configure(c.Pool); err != nil {
		s.Close()
		return nil, err
	}
	b.Engine.Timeout = c.QueryTimeout
	b.Engine.HTTP.Timeout = c.QueryTimeout
	if c.MaxUpstream > 0 {
		b.Engine.UpstreamSlots = make(chan struct{}, c.MaxUpstream)
	}
	b.nodeStarted = time.Now().UnixNano()
	b.publish()
	if err := b.Engine.LoadError(); err != "" {
		s.Close()
		return nil, errors.New(err)
	}
	if e := b.readMaintenance(); e != nil {
		s.Close()
		return nil, e
	}
	if c.Cluster.Mode == "raft" {
		if err = b.startRaft(); err != nil {
			b.Close()
			return nil, err
		}
	}
	if c.Cluster.Mode == "pair" {
		if err = b.startPair(); err != nil {
			b.Close()
			return nil, err
		}
	}
	if err = b.persistBinding(); err == nil {
		if bindErr := b.bindAudit(); bindErr != nil {
			s.IsolateAudit(bindErr)
		}
	}
	if err != nil {
		b.Close()
		return nil, err
	}
	if b.Raft != nil {
		b.publish()
		b.workers.Add(1)
		go b.watchRaft()
	}
	s.SetFailureHandler(func() {
		if b.Raft != nil {
			go func() { _ = b.Raft.Shutdown().Error() }()
		}
	})
	b.startStorage()
	b.workers.Add(3)
	go b.monitorServices()
	go func() { defer b.workers.Done(); s.AuditLoop(b.stop, c.AuditRetention) }()
	go func() {
		defer b.workers.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-b.stop:
				return
			case <-s.Published():
				if b.Raft != nil {
					b.publish()
				}
			case <-t.C:
				b.checkMaintenance()
				st := b.Store.State.Load()
				if b.Engine.Due(st.Revision, time.Now().Unix()) || time.Now().Unix()%300 == 0 && b.Engine.Version() != model.ExpiryVersion(*st, time.Now()) {
					b.publish()
				}
			}
		}
	}()
	return b, nil
}
func (b *Backend) startRaft() error {
	c := b.Config
	db, e := store.OpenRaftWithConfig(filepath.Join(c.DataDir, "raft.db"), c.Storage)
	if e != nil {
		return e
	}
	b.raftDB = db
	if e = b.Store.BeginRaft(); e != nil {
		return e
	}
	var advertised net.Addr
	if c.Cluster.Advertise != "" {
		advertised, e = net.ResolveTCPAddr("tcp", c.Cluster.Advertise)
		if e != nil {
			return e
		}
	}
	snaps, e := raft.NewFileSnapshotStore(c.DataDir, 3, os.Stderr)
	if e != nil {
		return e
	}
	rc := raft.DefaultConfig()
	rc.LocalID = raft.ServerID(c.Name)
	rc.SnapshotInterval = c.Cluster.SnapshotInterval
	rc.SnapshotThreshold = c.Cluster.SnapshotThreshold
	rc.TrailingLogs = c.Cluster.TrailingLogs
	has, e := raft.HasExistingState(db, db, snaps)
	if e != nil {
		return e
	}
	if e = b.setupRaft(has, snaps); e != nil {
		return e
	}
	stream, e := b.newClusterStream(advertised)
	if e != nil {
		return e
	}
	transport := raft.NewNetworkTransport(stream, 5, 5*time.Second, os.Stderr)
	b.transport = transport
	if !has && c.Cluster.Bootstrap {
		conf := raft.Configuration{}
		for _, p := range c.Cluster.Peers {
			if len(c.Cluster.InitialVoters) > 0 && !slices.Contains(c.Cluster.InitialVoters, p.ID) {
				continue
			}
			conf.Servers = append(conf.Servers, raft.Server{ID: raft.ServerID(p.ID), Address: raft.ServerAddress(p.Raft), Suffrage: raft.Voter})
		}
		if len(conf.Servers) == 0 {
			return errors.New("集群初始化必须配置 peers")
		}
		if e = raft.BootstrapCluster(rc, db, db, snaps, transport, conf); e != nil {
			return e
		}
	}
	r, e := raft.NewRaft(rc, &observedFSM{Store: b.Store, b: b}, db, db, snaps, transport)
	if e != nil {
		return e
	}
	b.Raft = r
	return nil
}
func (b *Backend) Close() {
	b.closeOnce.Do(func() {
		defer b.Links.CloseIdleConnections()
		if b.directoryLock != nil {
			defer b.directoryLock.Close()
		}
		b.stopStorage()
		if b.pair != nil {
			b.pair.cancel()
		}
		if b.stop != nil {
			close(b.stop)
		}
		b.workers.Wait()
		if b.Raft != nil {
			_ = b.Raft.Shutdown().Error()
			b.ha.client.CloseIdleConnections()
			b.ha.busy <- struct{}{}
			defer func() { <-b.ha.busy }()
		}
		b.switchMu.Lock()
		defer b.switchMu.Unlock()
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		if b.pair != nil {
			b.pair.client.CloseIdleConnections()
			b.pair.transferMu.Lock()
			for _, transfer := range b.pair.transfers {
				_ = os.Remove(transfer.file)
			}
			b.pair.transferMu.Unlock()
		}
		if b.Engine != nil {
			b.Engine.Close()
		}
		if b.transport != nil {
			b.transport.Close()
		}
		if b.raftDB != nil {
			b.raftDB.DB.Close()
		}
		if b.Store != nil {
			b.Store.Close()
		}
	})
}
func (b *Backend) leader() (string, string) {
	if b.pair != nil {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		name := b.pair.meta.Primary
		for _, peer := range b.Config.Cluster.Peers {
			if peer.ID == name {
				return name, peer.API
			}
		}
	}
	if b.Raft == nil {
		return b.Config.Name, ""
	}
	_, id := b.Raft.LeaderWithID()
	for _, p := range b.Config.Cluster.Peers {
		if p.ID == string(id) {
			return string(id), p.API
		}
	}
	return string(id), ""
}
func (b *Backend) Handler() http.Handler {
	mux := http.NewServeMux()
	auth := b.Links.Auth(b.Config.HTTP.AllowedCIDRs)
	if b.Links == nil {
		auth = platform.NewAuth(b.Config.InternalPassword, b.Config.HTTP.AllowedCIDRs)
	}
	wrap := func(fn http.HandlerFunc) http.HandlerFunc {
		return auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PUT" || r.Method == "POST" && (strings.HasSuffix(r.URL.Path, "/apply") || r.URL.Path == "/api/audit/restore" || r.URL.Path == "/api/backup/restore") {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					platform.Error(w, 400, err)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				r = r.WithContext(context.WithValue(r.Context(), requestHashKey{}, operationHash(r, raw)))
			}
			fn(w, r)
		})
	}
	b.storageRoutes(mux, wrap)
	b.pairRoutes(mux, wrap)
	b.clusterRoutes(mux, wrap)
	mux.HandleFunc("POST /api/operations/receipt", wrap(b.operationReceipt))
	mux.HandleFunc("GET /api/engine/health", wrap(b.authorizeSheet))
	mux.HandleFunc("POST /api/audit/query", wrap(b.auditQuery))
	mux.HandleFunc("POST /api/audit/restore", wrap(b.auditRestore))
	mux.HandleFunc("GET /api/control/receipt", wrap(b.controlReceipt))
	mux.HandleFunc("GET /heartbeat", wrap(func(w http.ResponseWriter, r *http.Request) {
		reason := b.dnsBlock()
		healthy := reason == ""
		status := 200
		if !healthy {
			status = 503
		}
		params := r.URL.Query()
		state, version, blockVersion, cacheVersion, policyVersion := b.Engine.AccessHeartbeat(params.Get("blocks") == "2")
		changes := b.Engine.Changes(params.Get("since"), cacheVersion)
		if changes != nil && changes.Policies && params.Get("cache_schema") != "2" {
			changes = nil
		}
		heartbeat := map[string]any{
			"ha_schema": 2, "instance_id": b.ha.identity.Instance, "retired": b.ha.retired.Load(), "dns_ready": healthy, "dns_reason": reason, "published_revision": state.Revision, "healthy": healthy, "paused": b.paused.Load(), "maintenance": b.maintenance.Load() != nil, "storage_healthy": b.Store.Healthy.Load(), "name": b.Config.Name, "cluster_id": b.Config.ClusterID,
			"version": version, "program_version": Version, "block_version": blockVersion, "cache_version": cacheVersion, "changes": changes, "cache_schema": 2, "engine_schema": 1, "policy_version": policyVersion, "policy_schema": 1,
			"resolve_schema": 2,
		}
		// 新网关使用已签名的完整访问策略快照，摘要覆盖来源规则，心跳不重复传输旧列表。
		acl := map[string]any{"revision": state.DNSRevision}
		if params.Get("acl_schema") == "2" && policyVersion != "" {
			acl["policy_digest"] = policyVersion
		} else {
			acl["allowed_cidrs"] = append([]string{}, state.AllowedCIDRs...)
		}
		heartbeat["query_acl"] = acl
		platform.JSON(w, status, heartbeat)
	}))
	mux.HandleFunc("GET /api/policies/snapshot", wrap(func(w http.ResponseWriter, r *http.Request) {
		snapshot, version, rev := b.Engine.AccessPolicy()
		platform.JSON(w, 200, map[string]any{"cluster_id": b.Config.ClusterID, "version": version, "revision": rev, "snapshot": snapshot})
	}))
	mux.HandleFunc("GET /api/blocks", wrap(func(w http.ResponseWriter, r *http.Request) {
		state, token, policy := b.Engine.GatewayPolicy(r.URL.Query().Get("blocks") == "2")
		platform.JSON(w, 200, map[string]any{"cluster_id": b.Config.ClusterID, "revision": state.DNSRevision, "block_version": token, "policy": policy})
	}))
	mux.HandleFunc("GET /api/diagnostics", wrap(b.diagnosticViews))
	mux.HandleFunc("POST /api/diagnostics", wrap(b.diagnostics))
	mux.HandleFunc("GET /api/about", wrap(aboutHTTP))
	mux.HandleFunc("GET /api/notices", wrap(noticesHTTP))
	mux.HandleFunc("GET /api/status", wrap(func(w http.ResponseWriter, r *http.Request) {
		id, api := b.leader()
		state := b.Store.State.Load()
		out := map[string]any{"name": b.Config.Name, "version": Version, "cluster_id": b.Config.ClusterID, "master": id, "master_api": api, "paused": b.paused.Load(), "storage_healthy": b.Store.Healthy.Load(), "revision": state.Revision, "dns_version": b.Engine.Version()}
		out["communication"] = b.Links.Summary()
		out["storage"] = b.storageSummary()
		out["mode"] = b.Config.Cluster.Mode
		_, policyVersion, _ := b.Engine.AccessPolicy()
		out["diagnostic_schema"] = 1
		out["audit_schema"] = 1
		out["backup_schema"] = 2
		out["workspace_schema"] = 1
		out["engine_schema"] = 1
		sh := b.sheet()
		down, failed := 0, 0
		denied := false
		for _, v := range sh.Rows {
			if v.Down {
				down++
			}
			if v.Error != "" {
				if v.Error == "目标未授权" {
					denied = true
				}
				failed++
			}
		}
		out["service_health"] = map[string]any{"unauthorized": denied, "total": len(sh.Rows), "down": down, "failed": failed, "leader": sh.Leader, "at": sh.Time}
		out["engine"] = b.Engine.Runtime()
		out["policy_schema"] = 1
		out["policy_version"] = policyVersion
		out["data_hash"] = b.Store.Digest(state)
		b.nodeFields(out)
		out["ha"] = b.haStatus()
		b.haFields(out)
		if e := b.Store.AuditError.Load(); e != nil {
			out["audit_error"] = *e
		}
		if e := b.Store.CleanupError.Load(); e != nil {
			out["audit_cleanup_error"] = *e
		}
		if pending, e := b.Store.PendingLive(); e == nil {
			out["audit_pending"] = pending
		}
		platform.JSON(w, 200, out)
	}))
	mux.HandleFunc("GET /api/metrics", wrap(func(w http.ResponseWriter, r *http.Request) {
		out := b.Engine.MetricsSnapshot()
		out["communication"] = b.Links.Snapshot()
		out["engine"] = b.Engine.Runtime()
		if b.Raft != nil {
			out["raft_io"] = b.raftIO()
		}
		out["resources"] = platform.Resources()
		out["slots_used"] = len(b.Engine.UpstreamSlots)
		out["slots_limit"] = cap(b.Engine.UpstreamSlots)
		platform.JSON(w, 200, out)
	}))
	mux.HandleFunc("GET /api/upstream-stats", wrap(func(w http.ResponseWriter, r *http.Request) { platform.JSON(w, 200, b.Engine.UpstreamStats()) }))
	mux.HandleFunc("POST /api/resolve", wrap(b.resolveHTTP))
	for _, path := range []string{"match", "stats"} {
		mux.HandleFunc("POST /api/blocks/"+path, wrap(b.blockAPI))
	}
	mux.HandleFunc("POST /api/diagnose", wrap(b.resolveHTTP))
	for _, path := range []string{"query", "preview", "apply", "stats", "test", "refresh"} {
		mux.HandleFunc("POST /api/routing/"+path, wrap(b.routingAPI))
	}
	for _, op := range []string{"query", "match", "check", "preview", "apply"} {
		mux.HandleFunc("POST /api/zones/"+op, wrap(b.zonesAPI))
	}
	for _, op := range []string{"query", "match", "compare", "check", "preview", "apply"} {
		mux.HandleFunc("POST /api/views/"+op, wrap(b.viewsAPI))
		mux.HandleFunc("POST /api/policies/"+op, wrap(b.policiesAPI))
	}
	mux.HandleFunc("POST /api/workspace", wrap(b.workspaceRead))
	mux.HandleFunc("GET /api/state", wrap(func(w http.ResponseWriter, r *http.Request) {
		state := *b.Store.State.Load()
		state.BootstrapDNS = state.EffectiveBootstrap()
		// 回收站只经专用管理接口或全局备份返回。
		state.RecycleBin = nil
		state.CommonRecycleBin = nil
		state.BlockRecycleBin, state.BlockBatches = nil, nil
		platform.JSON(w, 200, state)
	}))
	mux.HandleFunc("PUT /api/state", wrap(b.putState))
	for _, path := range []string{"query", "preview", "apply"} {
		mux.HandleFunc("POST /api/records/"+path, wrap(b.recordsAPI))
		mux.HandleFunc("POST /api/common_records/"+path, wrap(b.commonAPI))
		mux.HandleFunc("POST /api/blocks/"+path, wrap(b.blockAPI))
	}
	mux.HandleFunc("POST /api/preview", wrap(func(w http.ResponseWriter, r *http.Request) {
		var s model.State
		if e := platform.Decode(w, r, &s); e != nil {
			platform.Error(w, 400, e)
			return
		}
		old := b.Store.State.Load()
		if s.BootstrapDNS == nil {
			s.BootstrapDNS = old.BootstrapDNS
		}
		s.RecycleBin, s.RetentionDays = old.RecycleBin, old.RetentionDays
		s.CommonRecycleBin, s.CommonRetentionDays = old.CommonRecycleBin, old.CommonRetentionDays
		s.PreserveBlockSettings(*old)
		model.MigrateLegacyRemarks(&s)
		if err := protectPolicies(*old, s); err != nil {
			platform.Error(w, 400, err)
			return
		}
		if err := protectViews(*old, s); err != nil {
			platform.Error(w, 409, err)
			return
		}
		if err := protectZones(*old, s); err != nil {
			platform.Error(w, 409, err)
			return
		}
		if err := protectRouting(*old, s); err != nil {
			platform.Error(w, 409, err)
			return
		}
		if e := model.Normalize(&s); e != nil {
			platform.Error(w, 400, e)
			return
		}
		if err := model.ValidateCommonChange(*old, s); err != nil {
			platform.Error(w, 400, err)
			return
		}
		platform.JSON(w, 200, map[string]any{"valid": true, "changes": model.Diff(*old, s), "affected_records": model.CommonImpact(*old, s)})
	}))
	mux.HandleFunc("GET /api/backup", wrap(func(w http.ResponseWriter, r *http.Request) {
		if b.Raft != nil {
			if err := b.verifyPrimary(r.Context()); err != nil {
				platform.Error(w, 503, err)
				return
			}
		}
		s := *b.Store.State.Load()
		s.BootstrapDNS = s.EffectiveBootstrap()
		platform.JSON(w, 200, map[string]any{"format": "hmengine-dns/1", "state": s, "sha256": model.Hash(s)})
	}))
	mux.HandleFunc("POST /api/backup/preview", wrap(func(w http.ResponseWriter, r *http.Request) {
		var backup model.Backup
		if e := platform.Decode(w, r, &backup); e != nil {
			platform.Error(w, 400, e)
			return
		}
		if e := backup.Validate(); e != nil {
			platform.Error(w, 400, e)
			return
		}
		platform.JSON(w, 200, map[string]any{"state": backup.State, "changes": model.Diff(*b.Store.State.Load(), backup.State)})
	}))
	mux.HandleFunc("POST /api/backup/restore", wrap(b.restoreBackup))
	mux.HandleFunc("GET /api/audit", wrap(func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		events, e := b.Store.Events(limit, before)
		if e != nil {
			platform.Error(w, 500, e)
			return
		}
		platform.JSON(w, 200, events)
	}))
	mux.HandleFunc("POST /api/control", wrap(b.control))
	// 旧管理入口不得绕过新成员变更预览。
	mux.HandleFunc("POST /api/cluster/voter", wrap(func(w http.ResponseWriter, r *http.Request) {
		platform.Error(w, 409, errors.New("变更投票成员请先预览并使用集群确认接口"))
	}))
	return mux
}
func (b *Backend) notMaster(w http.ResponseWriter) {
	id, api := b.leader()
	platform.JSON(w, 409, map[string]string{"error": "not_master", "master": id, "master_api": api})
}
func (b *Backend) putState(w http.ResponseWriter, r *http.Request) {
	if b.Raft != nil && b.Raft.State() != raft.Leader {
		b.notMaster(w)
		return
	}
	var c store.Command
	if e := platform.Decode(w, r, &c); e != nil {
		platform.Error(w, 400, e)
		return
	}
	if c.State.Blocks == nil && !c.BlocksIncluded && len(b.Store.State.Load().Blocks) > 0 {
		platform.Error(w, 409, errors.New("提交缺少域名屏蔽列表，请更新控制器并刷新页面"))
		return
	}
	if c.State.CommonRecords == nil && !c.CommonIncluded && len(b.Store.State.Load().CommonRecords) > 0 {
		platform.Error(w, 409, errors.New("提交缺少常用记录列表，请更新控制器并刷新页面"))
		return
	}
	if c.State.BootstrapDNS == nil {
		c.State.BootstrapDNS = b.Store.State.Load().BootstrapDNS
	}
	// 普通配置表单不负责回收站，也不能代替记录接口写入操作回执。
	current := b.Store.State.Load()
	c.State.RecycleBin, c.State.RetentionDays = current.RecycleBin, current.RetentionDays
	c.State.CommonRecycleBin, c.State.CommonRetentionDays = current.CommonRecycleBin, current.CommonRetentionDays
	c.RecordFingerprint = ""
	c.RecoveryKind = ""
	c.RecordAction, c.Related, c.Origin, c.Executor, c.HighRisk = "", "", "", "", false
	c.Routing = false
	c.ZoneAction = ""
	c.ViewAction = ""
	c.PolicyAction = ""
	c.RecycleOmitted = true
	c.Restore = false
	c.CommonAction, c.CommonTarget = "", ""
	// 旧表单可能省略例外、有效期等字段，禁止它通过完整配置覆盖新版规则。
	if !slices.Equal(current.Blocks, c.State.Blocks) && (hasManagedBlocks(current.Blocks) || hasManagedBlocks(c.State.Blocks)) {
		platform.Error(w, 409, errors.New("请通过域名屏蔽专用接口预览并提交规则变更"))
		return
	}
	if err := protectPolicies(*current, c.State); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if err := protectViews(*current, c.State); err != nil {
		platform.Error(w, 409, err)
		return
	}
	if err := protectZones(*current, c.State); err != nil {
		platform.Error(w, 409, err)
		return
	}
	if err := protectRouting(*current, c.State); err != nil {
		platform.Error(w, 409, err)
		return
	}
	c.State.PreserveBlockSettings(*current)
	c.BlockAction, c.BlockImpact = "", 0
	b.commitState(w, r, c)
}
func (b *Backend) commitState(w http.ResponseWriter, r *http.Request, c store.Command) {
	c.RequestHash, _ = r.Context().Value(requestHashKey{}).(string)
	c.Origin = "internal"
	if r.URL.Query().Get("origin") == "web" {
		c.Origin = "web"
	}
	status, result := b.commitCommand(r.Context(), c)
	if err, ok := result.(error); ok {
		platform.Error(w, status, err)
		return
	}
	if success, ok := result.(store.Result); ok && status == 200 && r.URL.Query().Get("origin") == "web" {
		if info, e := b.Store.AuditSummary(r.Context(), c.ID); e == nil && info.Actor == c.Actor && info.Revision == success.Revision {
			platform.JSON(w, 200, map[string]any{"revision": success.Revision, "impact": max(info.Affected, info.Count), "risk": info.Risk})
			return
		}
	}
	platform.JSON(w, status, result)
}

// 管理请求和回收站定时清理共用写入资格、容量保护、审计和复制流程。
func (b *Backend) commitCommand(ctx context.Context, c store.Command) (int, any) {
	if e := model.Normalize(&c.State); e != nil {
		return 400, e
	}
	if err := b.validateChecks(*b.Store.State.Load(), c.State); err != nil {
		return 400, err
	}
	c.Time = time.Now().Unix()
	c.Executor = b.Config.Name
	if c.Origin == "" {
		c.Origin = "system"
	}
	if !c.Restore && c.ZoneAction == "" && c.RecordFingerprint == "" {
		if old := b.Store.State.Load(); old.Revision == c.Expected {
			if err := validateZoneDelta(*old, c.State, c.Time); err != nil {
				return 400, err
			}
		}
	}
	c.TrackRecordHistory = true
	if b.Raft != nil {
		return b.submitRaft(ctx, c)
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.pair != nil {
		if reason := b.pairWriteReasonLocked(); reason != "" {
			return 409, map[string]any{"error": reason, "master": b.pair.meta.Primary, "read_only": true}
		}
	}
	if e := ctx.Err(); e != nil {
		return 503, e
	}
	if existing, e := b.Store.Admission(c); e != nil {
		return 503, e
	} else if existing != nil {
		if existing.Error != "" {
			return 409, existing
		}
		return 200, existing
	}
	var result store.Result
	if b.pair != nil {
		result = b.Store.ApplyGuarded(c, b.pairCommitGuardLocked)
	} else {
		result = b.Store.ApplyCommand(c)
	}
	if result.Error != "" {
		if strings.HasPrefix(result.Error, "业务提交结果未知") {
			v := uncertain(c.ID)
			return v.status, v.data
		}
		return 409, result
	}
	if b.pair != nil {
		b.pairCommittedLocked()
	}
	b.publish()
	b.wakePair()
	if b.Engine.LoadError() != "" {
		return 503, publicationError(c.ID, result.Revision)
	}
	return 200, result
}
func (b *Backend) control(w http.ResponseWriter, r *http.Request) {
	b.controlMu.Lock()
	defer b.controlMu.Unlock()
	var c nodeCommand
	if e := platform.Decode(w, r, &c); e != nil || c.ID == "" || len(c.ID) > 128 || len(c.Reason) > 1024 || c.Actor == "" {
		platform.Error(w, 400, errors.New("缺少操作 ID、操作者或请求无效"))
		return
	}
	if c.Action != "pause" && c.Action != "resume" && c.Action != "refresh" && c.Action != "maintenance" {
		platform.Error(w, 400, errors.New("动作必须为 pause、resume、maintenance 或 refresh"))
		return
	}
	ev := store.Event{ID: c.ID, Actor: c.Actor, Time: time.Now().Unix(), Action: c.Action, Detail: commandDetails(c), Fingerprint: model.Hash(c), Result: "requested"}
	previous, e := b.Store.GetEvent(c.ID)
	if e != nil {
		platform.Error(w, 503, e)
		return
	}
	if previous != nil {
		if previous.Actor != c.Actor || previous.Action != c.Action || previous.Revision != 0 || previous.Fingerprint != ev.Fingerprint {
			platform.Error(w, 409, errors.New("操作标识已被其他请求使用"))
			return
		}
		if previous.Result == "requested" {
			platform.Error(w, 409, errors.New("先前操作结果待核对"))
			return
		}
		if previous.Result == "success" {
			platform.JSON(w, 200, map[string]bool{"ok": true})
			return
		}
	}
	if e := b.Store.LocalEvent(ev); e != nil {
		platform.Error(w, 503, e)
		return
	}
	err := b.runControl(c)
	if err != nil {
		ev.Result = err.Error()
		_ = b.Store.FinishEvent(ev)
		platform.Error(w, 500, err)
		return
	}
	ev.Result = "success"
	if err = b.Store.FinishEvent(ev); err != nil {
		platform.Error(w, 503, fmt.Errorf("指令已执行但审计结果写入失败，请核对节点状态: %w", err))
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}
func (b *Backend) resolveHTTP(w http.ResponseWriter, r *http.Request) {
	if b.dnsBlock() != "" {
		http.Error(w, "解析服务暂停或存储异常", 503)
		return
	}
	raw, e := platform.VerifiedBody(r.Body, 65535)
	if e != nil {
		platform.Error(w, 400, e)
		return
	}
	q := new(dns.Msg)
	if len(raw) > dns.MaxMsgSize {
		platform.Error(w, 400, errors.New("DNS 请求长度无效"))
		return
	}
	if e = q.Unpack(raw); e != nil {
		platform.Error(w, 400, e)
		return
	}
	source := platform.IP(r.RemoteAddr)
	if h := r.Header.Get("X-DNS-Client-IP"); h != "" {
		source, e = netip.ParseAddr(h)
		if e != nil {
			platform.Error(w, 400, e)
			return
		}
	}
	var receipt model.AccessReceipt
	var m *dns.Msg
	var view, version string
	var hit *model.BlockRule
	if r.URL.Path == "/api/diagnose" {
		if b.diagnosticBusy.Add(1) > 3 {
			b.diagnosticBusy.Add(-1)
			http.Error(w, "诊断并发已达上限", 429)
			return
		}
		defer b.diagnosticBusy.Add(-1)
		m, view, version, hit, _ = b.Engine.DiagnoseDetailed(r.Context(), q, source)
	} else {
		ctx := r.Context()
		if raw := r.URL.Query().Get("budget_ms"); raw != "" {
			ms, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || ms <= 0 {
				platform.Error(w, 400, errors.New("解析时间预算无效"))
				return
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, min(time.Duration(ms)*time.Millisecond, b.Config.QueryTimeout))
			defer cancel()
		}
		m, view, version, hit, _ = b.Engine.ResolveAccess(ctx, q, source, &receipt)
	}
	m.Compress = true
	if m.Len() > dns.MaxMsgSize {
		m = resolver.Failure(q, dns.RcodeServerFailure)
	}
	data, e := m.Pack()
	if e != nil {
		platform.Error(w, 500, e)
		return
	}
	if r.URL.Path == "/api/diagnose" && r.URL.Query().Get("details") == "1" {
		platform.JSON(w, 200, map[string]any{"wire": data, "view": view, "block": hit})
		return
	}
	if r.URL.Path == "/api/resolve" && r.URL.Query().Get("resolve_schema") == "2" {
		meta := model.ResolveMeta{Schema: 2, Backend: b.Config.Name, Instance: b.ha.identity.Instance, Cluster: b.Config.ClusterID, Published: receipt.PublishedRevision, Version: version, View: view, Receipt: receipt, Rule: hit}
		body, err := meta.Pack(data)
		if err != nil {
			platform.Error(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", model.ResolveMedia)
		_, _ = w.Write(body)
		return
	}
	contentType := "application/dns-message"
	if hit != nil && r.URL.Query().Get("details") == "1" {
		contentType += "; blocked=1"
		// 仅向支持规则归因的网关返回胜者。媒体类型参数在原有响应签名保护范围内。
		if r.URL.Query().Get("blocks") == "2" {
			info, _ := json.Marshal(hit)
			contentType += "; rule=" + base64.RawURLEncoding.EncodeToString(info)
		}
	}
	if r.URL.Query().Get("policies") == "1" && receipt.Version != "" {
		raw, _ := json.Marshal(receipt)
		contentType += "; access=" + base64.RawURLEncoding.EncodeToString(raw)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-DNS-View", view)
	w.Header().Set("X-DNS-Version", version)
	w.Header().Set("X-DNS-Cluster", b.Config.ClusterID)
	_, _ = w.Write(data)
}
func (b *Backend) ServeDNS(w dns.ResponseWriter, q *dns.Msg) {
	if b.dnsBlock() != "" {
		resolver.Write(w, q, resolver.Failure(q, dns.RcodeServerFailure))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.Config.QueryTimeout)
	defer cancel()
	m, _, _ := b.Engine.Resolve(ctx, q, platform.IP(w.RemoteAddr().String()))
	resolver.Write(w, q, m)
}

// 统一日志和本地日历时间，不依赖宿主机时区或系统时区数据库。
func init() {
	time.Local = time.FixedZone("Asia/Shanghai", 8*60*60)
}

func main() {
	path := flag.String("config", "config.yaml", "节点配置文件")
	versionOnly := flag.Bool("version", false, "显示程序版本并退出")
	storageOp := flag.String("storage", "", "本机存储维护操作 backup、verify、restore")
	input := flag.String("archive", "", "本机归档目录")
	target := flag.String("target", "", "恢复到新目录")
	flag.Parse()
	if *versionOnly {
		fmt.Printf("HMengine-DNS backend %s\n", Version)
		return
	}
	if infoCommand() {
		return
	}
	c := Config{Storage: store.DefaultStorageConfig(),
		DNSListen: "0.0.0.0:5353", QueryTimeout: 3 * time.Second,
		HTTP:    platform.HTTPConfig{Listen: "0.0.0.0:8053", AllowedCIDRs: []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7"}},
		Cluster: ClusterConfig{Listen: "0.0.0.0:8750"},
	}
	if e := platform.Load(*path, &c); e != nil {
		log.Fatal(e)
	}
	if *storageOp != "" {
		if e := offlineStorage(c, *storageOp, *input, *target); e != nil {
			log.Fatal(e)
		}
		return
	}
	b, e := Open(c)
	if e != nil {
		log.Fatal(e)
	}
	defer b.Close()
	server, e := platform.Serve(b.Config.HTTP, b.Handler())
	if e != nil {
		log.Fatal(e)
	}
	var servers []*dns.Server
	errs := make(chan error, 2)
	for _, network := range []string{"udp", "tcp"} {
		s := &dns.Server{Addr: c.DNSListen, Net: network, Handler: b, UDPSize: 1232, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
		servers = append(servers, s)
		go func() {
			if e := s.ListenAndServe(); e != nil {
				log.Printf("DNS 监听失败: %v", e)
				errs <- e
			}
		}()
	}
	log.Printf("后端 %s 已启动，版本 %s", c.Name, Version)
	logLicense()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go b.Engine.RefreshBootstrap(ctx)
	b.workers.Add(1)
	go func() { defer b.workers.Done(); b.sweepRecycleBin(ctx) }()
	select {
	case <-ctx.Done():
	case <-errs:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server.Shutdown(shutdown)
	for _, s := range servers {
		s.ShutdownContext(shutdown)
	}
	fmt.Println("后端已停止")
}
