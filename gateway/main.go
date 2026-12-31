// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

type Config struct {
	InstanceFile        string `yaml:"instance_id_file"`
	platform.LinkConfig `yaml:",inline" json:"-"`
	SnapshotTimeout     time.Duration       `yaml:"snapshot_timeout"`
	SnapshotConcurrency int                 `yaml:"snapshot_concurrency"`
	SnapshotRetry       time.Duration       `yaml:"snapshot_retry_interval"`
	BackendTimeout      time.Duration       `yaml:"backend_timeout"`
	Attempts            int                 `yaml:"max_backend_attempts"`
	PrefetchRatio       float64             `yaml:"prefetch_ratio"`
	PrefetchMinHits     int                 `yaml:"prefetch_min_hits"`
	RetryMin            time.Duration       `yaml:"prefetch_retry_min"`
	RetryMax            time.Duration       `yaml:"prefetch_retry_max"`
	WaitPerKey          int                 `yaml:"max_waiters_per_key"`
	WaitTotal           int                 `yaml:"max_waiters"`
	PrefetchLimit       int                 `yaml:"max_prefetch"`
	BlockTopDomains     bool                `yaml:"block_top_domains"`
	InternalPassword    string              `yaml:"internal_password" json:"-"`
	Name                string              `yaml:"name"`
	Listen              string              `yaml:"listen"`
	HTTP                platform.HTTPConfig `yaml:"http"`
	Backends            []platform.Node     `yaml:"backends"`
	Heartbeat           time.Duration       `yaml:"heartbeat_interval"`
	HeartbeatTimeout    time.Duration       `yaml:"heartbeat_timeout"`
	QueryTimeout        time.Duration       `yaml:"query_timeout"`
	CacheEntries        int                 `yaml:"cache_entries"`
	CacheMemory         string              `yaml:"cache_memory"`
	MaxInflight         int                 `yaml:"max_inflight"`
	Prefetch            time.Duration       `yaml:"prefetch_before"`
}
type health struct {
	ResolveSchema     int               `json:"resolve_schema,omitempty"`
	Forward           map[string]uint64 `json:"forward,omitempty"`
	identityEpoch     uint64
	Retired           bool   `json:"retired,omitempty"`
	HASchema          int    `json:"ha_schema,omitempty"`
	Instance          string `json:"instance_id,omitempty"`
	ReportedName      string `json:"reported_name,omitempty"`
	IdentityError     string `json:"identity_error,omitempty"`
	DataReady         bool   `json:"data_ready"`
	DNSReady          *bool  `json:"dns_ready,omitempty"`
	DNSReason         string `json:"dns_reason,omitempty"`
	PublishedRevision uint64 `json:"published_revision,omitempty"`
	CacheSchema       int    `json:"cache_schema,omitempty"`
	floor             *revisionFence
	Changes           *model.CacheChange `json:"changes,omitempty"`
	pendingChange     *updateFilter
	EngineSchema      int `json:"engine_schema,omitempty"`
	namespace         string
	LastOK            int64  `json:"last_success,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Ready             bool   `json:"ready"`
	BlockVersion      string `json:"block_version,omitempty"`
	BlockApplied      string `json:"block_applied,omitempty"`
	BlockError        string `json:"block_error,omitempty"`
	BlockUpdated      int64  `json:"block_updated,omitempty"`
	Program           string `json:"program_version,omitempty"`
	access            *policySnapshot
	PolicyVersion     string `json:"policy_version,omitempty"`
	PolicyApplied     string `json:"policy_applied,omitempty"`
	PolicyPending     bool   `json:"policy_pending,omitempty"`
	PolicyError       string `json:"policy_error,omitempty"`
	PolicyUpdated     int64  `json:"policy_updated,omitempty"`

	CacheVersion          string    `json:"cache_version,omitempty"`
	Healthy               bool      `json:"healthy"`
	Cluster               string    `json:"cluster_id"`
	Version               string    `json:"version"`
	Name                  string    `json:"name"`
	Error                 string    `json:"error,omitempty"`
	Checked               time.Time `json:"checked"`
	acl                   *queryACL
	blocks                *blockSnapshot
	reportedBlockVersion  string
	reportedBlockRevision uint64
	BlockPending          bool `json:"block_pending,omitempty"`
}
type Gateway struct {
	Links                           *platform.Links
	heartbeatClient, snapshotClient *http.Client
	snapshotSlots                   chan struct{}
	peers                           []peerMeter
	prefetchSeed                    uint64
	published                       atomic.Pointer[[]health]
	counters                        cacheCounters
	modeEpoch                       atomic.Uint64
	exchangeCalls                   resolver.Flights
	jobs                            []chan reclaim
	order                           resolver.Orderer
	engine                          engineMeter
	prefetchSlots                   chan struct{}
	diagnosticBusy                  atomic.Int32
	cacheAdmin                      cacheManager
	policyStats                     accessStats
	policyLoads                     singleflight.Group
	Config                          Config
	Client                          *http.Client
	Cache                           *Cache
	Metrics                         platform.Metrics
	cacheLatency                    platform.Latency
	forwardSuccess                  platform.Latency
	forwardFailures                 platform.Latency
	failedVia                       []platform.Latency
	cacheWindow                     *cacheWindow
	mu                              sync.RWMutex
	health                          []health
	next                            atomic.Uint64
	flights                         resolver.Flights
	blockLoads                      singleflight.Group
	blocked                         atomic.Uint64
	blockStats                      *blockStats
	refused                         atomic.Uint64
	slots                           chan struct{}
	prefetching                     sync.Map
}

func New(c Config) (*Gateway, error) {
	if c.Name == "" || len(c.Backends) == 0 || len(c.Backends) > 128 {
		return nil, errors.New("必须配置网关名称及 1 至 128 个后端")
	}
	if c.SnapshotTimeout == 0 {
		c.SnapshotTimeout = 10 * time.Second
	}
	if c.SnapshotRetry == 0 {
		c.SnapshotRetry = 2 * time.Second
	}
	if c.SnapshotConcurrency == 0 {
		c.SnapshotConcurrency = 4
	}
	if c.SnapshotTimeout < time.Millisecond || c.SnapshotTimeout > 5*time.Minute || c.SnapshotRetry < 100*time.Millisecond || c.SnapshotRetry > time.Minute || c.SnapshotConcurrency < 1 || c.SnapshotConcurrency > 64 {
		return nil, errors.New("快照超时、并发数或重试间隔无效")
	}
	links, err := platform.OpenLinks(&c.LinkConfig, &c.InternalPassword, "gateway", c.Name, "", "", &c.HTTP)
	if err != nil {
		return nil, err
	}
	if e := c.HTTP.Validate(); e != nil {
		return nil, e
	}
	if c.Heartbeat <= 0 {
		c.Heartbeat = 10 * time.Second
	}
	if c.HeartbeatTimeout <= 0 {
		c.HeartbeatTimeout = 2 * time.Second
	}
	if c.QueryTimeout <= 0 {
		c.QueryTimeout = 4 * time.Second
	}
	if c.BackendTimeout == 0 {
		c.BackendTimeout = 3200 * time.Millisecond
	}
	if c.Attempts == 0 {
		c.Attempts = 2
	}
	if c.PrefetchLimit == 0 {
		c.PrefetchLimit = 128
	}
	if c.BackendTimeout < time.Millisecond || c.Attempts < 1 || c.Attempts > 64 || c.PrefetchLimit < 1 || c.PrefetchLimit > 65536 {
		return nil, errors.New("后端超时、重试次数或预刷新并发无效")
	}
	if c.PrefetchRatio == 0 {
		c.PrefetchRatio = .1
	}
	if c.PrefetchMinHits == 0 {
		c.PrefetchMinHits = 3
	}
	if c.RetryMin == 0 {
		c.RetryMin = 2 * time.Second
	}
	if c.RetryMax == 0 {
		c.RetryMax = 30 * time.Second
	}
	if c.WaitPerKey == 0 {
		c.WaitPerKey = 256
	}
	if c.WaitTotal == 0 {
		c.WaitTotal = 8192
	}
	if !(c.PrefetchRatio > 0 && c.PrefetchRatio <= 1) || c.PrefetchMinHits < 1 || c.PrefetchMinHits > 1000000 || c.Prefetch < 0 || c.RetryMin < time.Millisecond || c.RetryMax < c.RetryMin || c.RetryMax > time.Hour || c.WaitPerKey < 1 || c.WaitPerKey > 65536 || c.WaitTotal < 1 || c.WaitTotal > 1048576 {
		return nil, errors.New("预刷新比例、命中门槛、重试间隔或合并等待上限无效")
	}
	if c.CacheEntries < 0 {
		return nil, errors.New("cache_entries 必须为非负整数")
	}
	cacheBudget, err := parseCacheMemory(c.CacheMemory)
	if err != nil {
		return nil, err
	}
	if c.MaxInflight <= 0 {
		c.MaxInflight = 4096
	}
	seen := map[string]bool{}
	addresses := map[string]bool{}
	for _, n := range c.Backends {
		if strings.TrimSpace(n.Name) == "" || strings.TrimSpace(n.Name) != n.Name || strings.TrimSpace(n.ExpectedName) != n.ExpectedName || seen[n.Name] || links.ValidateEndpoint(n.URL) != nil {
			return nil, errors.New("后端名称、地址或凭据无效")
		}
		address, e := backendAddress(n.URL)
		if e != nil {
			return nil, e
		}
		if addresses[address] {
			return nil, errors.New("重复配置同一后端地址")
		}
		addresses[address] = true
		seen[n.Name] = true
	}
	g := &Gateway{prefetchSlots: make(chan struct{}, min(c.PrefetchLimit, max(0, c.MaxInflight/4))), Config: c, Client: &http.Client{Transport: links.Transport(), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("不跟随后端重定向") }}, Cache: NewCache(cacheBudget, c.CacheEntries), health: make([]health, len(c.Backends)), slots: make(chan struct{}, c.MaxInflight)}
	g.Links = links
	g.peers = make([]peerMeter, len(c.Backends))
	g.snapshotSlots = make(chan struct{}, c.SnapshotConcurrency)
	g.heartbeatClient = &http.Client{Transport: g.Client.Transport, CheckRedirect: g.Client.CheckRedirect}
	g.snapshotClient = &http.Client{Transport: g.Client.Transport, CheckRedirect: g.Client.CheckRedirect}
	g.prefetchSeed = rand.Uint64()
	g.exchangeCalls.ShareWaitLimit(&g.flights)
	g.policyStats.since = time.Now().Unix()
	g.cacheWindow = newCacheWindow(time.Now())
	g.blockStats = newBlockStats(c.BlockTopDomains, time.Now())
	g.failedVia = make([]platform.Latency, len(c.Backends))
	return g, nil
}
func (g *Gateway) check(ctx context.Context, n int) {
	g.probe(ctx, n)
	g.syncSnapshot(ctx, n, policyKind)
	g.syncSnapshot(ctx, n, blockKind)
}

func (g *Gateway) probe(ctx context.Context, n int) {
	node := g.Config.Backends[n]
	g.mu.RLock()
	since := g.health[n].CacheVersion
	g.mu.RUnlock()
	tail := "/heartbeat?blocks=2&cache_schema=2&acl_schema=2"
	if since != "" {
		tail += "&since=" + url.QueryEscape(since)
	}
	ctx, cancel := context.WithTimeout(ctx, g.Config.HeartbeatTimeout)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(node.URL, "/")+tail, nil)
	var report struct {
		health
		Paused      bool          `json:"paused"`
		Maintenance bool          `json:"maintenance"`
		Storage     *bool         `json:"storage_healthy"`
		QueryACL    *heartbeatACL `json:"query_acl"`
	}
	var reportedACL *queryACL
	var resp *http.Response
	if e == nil {
		platform.Expect(req, "backend", expectedName(node), "", "")
		resp, e = g.heartbeatClient.Do(req)
	}
	if code := platform.ErrorCode(e); code == "IDENTITY_MISMATCH" || code == "CLUSTER_MISMATCH" {
		report.IdentityError = "后端签名身份与目标不匹配"
	}
	if e == nil {
		defer resp.Body.Close()
		raw, readErr := platform.VerifiedBody(resp.Body, 8<<20)
		if readErr != nil {
			e = readErr
		} else if resp.StatusCode == 200 {
			e = json.Unmarshal(raw, &report)
			if e == nil && (!report.Healthy || report.Cluster == "" || report.Version == "") {
				e = errors.New("心跳缺少数据归属或版本")
			}
			if e == nil {
				if report.QueryACL != nil && report.QueryACL.Digest != "" {
					if report.QueryACL.Revision == nil || report.PolicyVersion != report.QueryACL.Digest || report.QueryACL.CIDRs != nil {
						e = errors.New("心跳来源策略摘要无效")
					} else {
						reportedACL = &queryACL{revision: *report.QueryACL.Revision}
					}
				} else {
					reportedACL, e = report.QueryACL.parse()
				}
			}
		} else {
			e = fmt.Errorf("心跳 HTTP %d", resp.StatusCode)
			if resp.StatusCode == 503 && json.Unmarshal(raw, &report) == nil {
				switch {
				case report.Storage != nil && !*report.Storage:
					report.Reason = "存储异常"
				case report.Maintenance:
					report.Reason = "计划维护"
				case report.Paused:
					report.Reason = "解析已暂停"
				}
			}
		}
	}
	report.ReportedName = report.Name
	expected := expectedName(node)
	if e == nil && (report.Name != "" && report.Name != expected || report.HASchema >= 2 && (report.Name == "" || report.Instance == "") || node.ExpectedName != "" && report.Name == "") {
		report.IdentityError = "实际后端身份与配置不匹配"
		e = errors.New(report.IdentityError)
	}
	if e == nil && report.ResolveSchema >= 2 && (report.Name == "" || report.Instance == "") {
		report.IdentityError = "解析协议缺少后端实例身份"
		e = errors.New(report.IdentityError)
	}
	if e == nil && report.DNSReady != nil && !*report.DNSReady {
		e = errors.New("解析数据尚未就绪")
	}
	if report.Retired {
		report.IdentityError = "该实例已被集群移除"
		e = errors.New(report.IdentityError)
	}
	if report.Reason == "" && report.DNSReason != "" {
		report.Reason = report.DNSReason
	}
	h := report.health
	h.reportedBlockVersion = report.BlockVersion
	h.Name = node.Name
	h.Checked = time.Now()
	g.mu.Lock()
	wasOutage := outage(g.health)
	old := g.health[n]
	if e == nil {
		for j, p := range g.health {
			if n == j || !p.Healthy {
				continue
			}
			if h.Instance != "" && p.Instance == h.Instance || h.ReportedName != "" && p.ReportedName == h.ReportedName && h.Cluster == p.Cluster {
				h.IdentityError = "重复连接同一后端实例"
				e = errors.New(h.IdentityError)
				break
			}
		}
	}
	if e == nil {
		if h.PolicyVersion != "" {
			h.acl = reportedACL
		} else {
			h.acl, e = g.installACL(h.Cluster, reportedACL)
		}
	}
	if e != nil {
		h.Healthy = false
		// 已经确认身份错误或退役的地址，在有效探测前不能因随后断线恢复其缓存。
		if h.IdentityError == "" && old.IdentityError != "" {
			h.IdentityError = old.IdentityError
		}
		h.LastOK = old.LastOK
		h.Program = old.Program
		if h.IdentityError == "" {
			h.Instance = old.Instance
			h.ReportedName = old.ReportedName
			h.ResolveSchema = old.ResolveSchema
		}
		h.Error = e.Error()
		h.Cluster = old.Cluster
		h.Version = old.Version
		h.CacheVersion = old.CacheVersion
		h.pendingChange = old.pendingChange
		h.EngineSchema = old.EngineSchema
		h.CacheSchema = old.CacheSchema
		h.reportedBlockVersion = old.reportedBlockVersion
		h.reportedBlockRevision = old.reportedBlockRevision
		h.acl = old.acl
		h.blocks = old.blocks
		h.PolicyVersion = old.PolicyVersion
		h.assignAccess(old.access)
	} else {
		h.LastOK = h.Checked.Unix()
		h.reportedBlockRevision = reportedACL.revision
		g.advertiseSnapshots(&h)
	}
	h.BlockPending = h.blocks != nil && h.blocks.pending
	h.namespace = old.namespace
	h.identityEpoch = old.identityEpoch
	replaced := old.Cluster != "" && h.Healthy && (h.Cluster != old.Cluster || h.Instance != old.Instance || h.ReportedName != old.ReportedName || h.ResolveSchema != old.ResolveSchema || old.IdentityError != "")
	if replaced || h.IdentityError != old.IdentityError {
		h.identityEpoch++
	}
	if h.Cluster == old.Cluster {
		h.floor = old.floor
	}
	invalidate := h.Healthy && old.Version != "" && (replaced || old.cacheGeneration() != h.cacheGeneration() || old.Cluster != h.Cluster || old.CacheSchema != h.CacheSchema)
	var until uint64
	var delta *updateFilter
	if invalidate {
		until = g.Cache.watermark()
		if !replaced && old.CacheSchema == h.CacheSchema {
			delta = compileChange(h.Changes, old, h, until)
		}
		if delta != nil {
			h.pendingChange = delta
			g.engine.delta.Add(1)
		} else {
			h.namespace = fmt.Sprintf("%d/", h.Checked.UnixNano())
			g.engine.full.Add(1)
		}
	}
	if !invalidate && old.pendingChange != nil {
		h.pendingChange = old.pendingChange
	}
	changes := h.Changes
	h.Changes = nil
	g.health[n] = h
	g.reconcile(n, changes)
	if wasOutage != outage(g.health) {
		g.modeEpoch.Add(1)
	}
	g.publishHealth()
	g.mu.Unlock()
	if replaced {
		g.Links.CloseIdleConnections()
	}
	if invalidate {
		r := reclaim{idx: n, h: h, until: until}
		if g.jobs == nil {
			g.reclaimCache(r)
			return
		}
		ch := g.jobs[n]
		// 同节点下一次变化若无法衔接待清理的增量，已切换整代。保留最新的清理水位。
		select {
		case ch <- r:
		default:
			select {
			case prior := <-ch:
				r.fullThrough = prior.until
			default:
			}
			ch <- r
		}
	}
}
func (g *Gateway) Heartbeat(ctx context.Context) {
	g.jobs = make([]chan reclaim, len(g.Config.Backends))
	for n := range g.jobs {
		queue := make(chan reclaim, 1)
		g.jobs[n] = queue
		go g.drain(ctx, queue)
		wakePolicy, wakeBlocks := make(chan struct{}, 1), make(chan struct{}, 1)
		go g.snapshotLoop(ctx, n, policyKind, wakePolicy)
		go g.snapshotLoop(ctx, n, blockKind, wakeBlocks)
		go func(n int) {
			ticker := time.NewTicker(g.Config.Heartbeat)
			defer ticker.Stop()
			for {
				g.probe(ctx, n)
				select {
				case wakePolicy <- struct{}{}:
				default:
				}
				select {
				case wakeBlocks <- struct{}{}:
				default:
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}(n)
	}
	<-ctx.Done()
}
func (g *Gateway) statuses() []health {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]health(nil), g.health...)
}

type forwardedReply struct {
	version string
	receipt model.AccessReceipt
	hit     *model.BlockRule
	message *dns.Msg
	backend int
	cluster string
}

var errBackendServfail = errors.New("后端返回 SERVFAIL")
var errSourceRefused = errors.New("DNS 查询来源不在允许网段内")

func (g *Gateway) Query(ctx context.Context, q *dns.Msg, source string) (*dns.Msg, error) {
	return g.query(ctx, q, source, time.Now())
}

func (g *Gateway) query(ctx context.Context, q *dns.Msg, source string, began time.Time) (response *dns.Msg, queryErr error) {
	if code := resolver.RequestError(q); code != 0 {
		g.engine.invalid.Add(1)
		return resolver.Failure(q, code), nil
	}
	clientIP, err := netip.ParseAddr(source)
	if err != nil {
		return resolver.Failure(q, dns.RcodeRefused), nil
	}
	if clientIP.Is4In6() {
		clientIP = clientIP.Unmap()
		source = clientIP.String()
	} else if clientIP.Is6() {
		source = clientIP.String()
	}
	hs := g.readHealth()
	var meter accessMeter
	var lookup lookupStats
	defer func() {
		if !meter.served && (!lookup.eligible || meter.blocked) {
			g.counters.bypass.Add(1)
		}
	}()
	defer func() { response = g.respond(q, response, source, meter.receipt) }()
	defer func() { g.finishAccess(meter, q, clientIP, &response, &queryErr) }()
	for n, h := range hs {
		if h.Cluster != "" && (meter.h.Cluster == "" || h.Healthy) {
			meter.selectNode(h, n)
			if h.Healthy {
				break
			}
		}
	}
	var candidates [8]int
	healthy := candidates[:0]
	hasHealthy := false
	for n, h := range hs {
		if h.Healthy {
			hasHealthy = true
			if h.allows(clientIP) {
				healthy = append(healthy, n)
			}
		}
	}
	prefix := source + "/" + resolver.Key(q, "")
	keyFor := func(n int) string { return g.Config.Backends[n].Name + "/" + hs[n].accessKey() + prefix }
	if !hasHealthy {
		hasRules := false
		for n, h := range hs {
			hasRules = hasRules || h.acl != nil
			if h.allows(clientIP) {
				healthy = append(healthy, n)
			}
		}
		g.rankOutage(hs, healthy, prefix, time.Now())
		for _, n := range healthy {
			if answer, ok := g.tryCache(n, keyFor(n), clientIP, true, q, &meter, &lookup, began); ok {
				return answer, nil
			}
		}
		if hasRules && len(healthy) == 0 {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		g.miss(lookup, true)
		return resolver.Failure(q, dns.RcodeServerFailure), errors.New("所有后端心跳不健康且没有可用缓存")
	}
	if len(healthy) == 0 {
		return resolver.Failure(q, dns.RcodeRefused), nil
	}
	start := int((g.next.Add(1) - 1) % uint64(len(healthy)))
	for offset := range healthy {
		n := healthy[(start+offset)%len(healthy)]
		if answer, ok := g.tryCache(n, keyFor(n), clientIP, false, q, &meter, &lookup, began); ok {
			return answer, nil
		}
	}
	g.miss(lookup, false)
	// 计入同一查询合并等待、重试及超时，后台预刷新不计入客户端延迟。
	var failedVia []int
	defer func() {
		elapsed := time.Since(began)
		if queryErr == nil {
			g.forwardSuccess.ObserveDuration(elapsed)
			return
		}
		g.forwardFailures.ObserveDuration(elapsed)
		for _, n := range failedVia {
			g.failedVia[n].ObserveDuration(elapsed)
		}
	}()
	deadline := began.Add(g.Config.QueryTimeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var token strings.Builder
	token.WriteString(strconv.FormatUint(g.Cache.clearEpoch.Load(), 10))
	token.WriteByte(0)
	token.WriteString(hs[healthy[start]].Cluster)
	token.WriteByte(0)
	for _, j := range healthy {
		token.WriteString(strconv.Itoa(j))
		token.WriteByte(0)
		token.WriteString(strconv.FormatUint(hs[j].identityEpoch, 10))
		token.WriteByte(0)
		token.WriteString(hs[j].PolicyApplied)
		token.WriteByte(0)
		token.WriteString(hs[j].BlockVersion)
		token.WriteByte(0)
		token.WriteString(hs[j].cacheGeneration())
		token.WriteByte(0)
		token.WriteString(hs[j].accessKey())
		token.WriteByte(0)
	}
	val, flightErr, joined := g.flights.DoBounded(ctx, token.String()+prefix, time.Until(deadline), g.Config.WaitPerKey, g.Config.WaitTotal, func(ctx context.Context) (any, error) {
		attempts := 0
		var last error
		var refusedBy []int
		for offset := range healthy {
			n := healthy[(start+offset)%len(healthy)]
			g.mu.RLock()
			current := g.health[n]
			g.mu.RUnlock()
			if !current.sameLink(hs[n]) {
				last = errPeerChanged
				continue
			}
			if !current.canForward() {
				last = errors.New("后端尚未满足转发条件")
				continue
			}
			if !current.allows(clientIP) {
				continue
			}
			if hit := current.blockDecision(q, nil, clientIP); isDenied(hit) {
				return forwardedReply{hit: hit, backend: n, cluster: current.Cluster}, nil
			}
			if attempts >= g.Config.Attempts || ctx.Err() != nil {
				break
			}
			attempts++
			budget := g.Config.BackendTimeout
			if deadline, ok := ctx.Deadline(); ok {
				left := time.Until(deadline)
				remaining := false
				for j := offset + 1; j < len(healthy) && attempts < g.Config.Attempts; j++ {
					if hs[healthy[(start+j)%len(healthy)]].canForward() {
						remaining = true
						break
					}
				}
				if remaining {
					budget = min(budget, left-left/5)
				} else {
					budget = min(budget, left)
				}
			}
			attempt, end := context.WithTimeout(ctx, budget)
			key := keyFor(n)
			guard := cacheGuard{epoch: g.Cache.clearEpoch.Load(), guarded: true}
			before := g.Cache.watermark()
			if attempts > 1 {
				g.peers[n].retried.Add(1)
			}
			r, e := g.exchange(attempt, n, q, source, key, current, false)
			m, version, cluster, hit, receipt := r.message, r.version, r.cluster, r.hit, r.receipt
			end()
			if e != nil {
				if errors.Is(e, errBackendServfail) {
					refusedBy = append(refusedBy, n)
				}
				last = e
				continue
			}
			ttl := resolver.TTL(m)
			g.mu.RLock()
			current = g.health[n]
			if current.Cluster != cluster || !current.accepts(receipt) || current.rejectResponse(hs[n], r) {
				g.peers[n].discarded.Add(1)
				g.mu.RUnlock()
				last = errors.New("后端解析数据归属已变化")
				continue
			}
			if !current.allows(clientIP) {
				g.mu.RUnlock()
				continue
			}
			if current.behindBlockPolicy() {
				g.mu.RUnlock()
				last = errors.New("域名屏蔽规则已变化")
				continue
			}
			if local := current.blockDecision(q, m, clientIP); isDenied(local) || hit == nil {
				hit = local
			} else if current.staleDenial(hit) {
				// 旧副本返回的 CNAME 目标仍被当前规则屏蔽时，按当前胜者归因。
				// 其他旧屏蔽响应已不含实际答案，需要向其他节点重试。
				hit = current.recheckAlias(hit, clientIP)
				if hit == nil {
					g.mu.RUnlock()
					last = errors.New("后端屏蔽响应来自旧规则快照")
					continue
				}
			}
			guard.before = before
			if resolver.Cacheable(q) && (receipt.CacheStamp == "" || current.CacheVersion == receipt.CacheStamp) && current.cacheGeneration() == hs[n].cacheGeneration() && current.accessKey() == hs[n].accessKey() && cacheableAccess(receipt) && !isDenied(hit) && !current.BlockPending && current.Healthy && current.Version == version && current.Cluster == cluster {
				g.commitAnswer(q, clientIP, n, key, m, version, receipt, current, ttl, guard)
			}
			g.mu.RUnlock()
			if attempts > 1 {
				g.peers[n].recovered.Add(1)
			}
			return forwardedReply{version: version, receipt: receipt, hit: hit, message: m, backend: n, cluster: cluster}, nil
		}
		if last == nil {
			last = errSourceRefused
		}
		return refusedBy, last
	})
	if joined {
		g.engine.merged.Add(1)
	}
	{
		if errors.Is(flightErr, resolver.ErrBusy) {
			g.counters.overload.Add(1)
		}
		if errors.Is(flightErr, errSourceRefused) {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		if flightErr != nil {
			failedVia, _ = val.([]int)
			return resolver.Failure(q, dns.RcodeServerFailure), flightErr
		}
		reply := val.(forwardedReply)
		g.mu.RLock()
		current := g.health[reply.backend]
		g.mu.RUnlock()
		meter.selectNode(current, reply.backend)
		meter.mark = reply.receipt.Hit
		meter.receipt = reply.receipt
		if !current.sameLink(hs[reply.backend]) || current.Cluster != reply.cluster || reply.message != nil && (!current.accepts(reply.receipt) || current.rejectResponse(hs[reply.backend], reply)) {
			return resolver.Failure(q, dns.RcodeServerFailure), errors.New("后端解析数据归属已变化")
		}
		if !current.allows(clientIP) {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		if current.behindBlockPolicy() {
			return resolver.Failure(q, dns.RcodeServerFailure), errors.New("域名屏蔽规则已变化")
		}
		hit := reply.hit
		if local := current.blockDecision(q, reply.message, clientIP); isDenied(local) || !isDenied(hit) {
			hit = local
		}
		if isDenied(hit) {
			meter.blocked = true
			return g.finishBlocked(current, q, reply.message, clientIP, hit), nil
		}
		if policy, mark := current.accessDecision(q, reply.message, clientIP); policy != nil {
			meter.mark = mark
			return policy, nil
		}
		m := reply.message.Copy()
		m.Id = q.Id
		return g.finishBlocked(current, q, m, clientIP, hit), nil
	}
}
func cacheableAccess(r model.AccessReceipt) bool {
	return r.Hit.Action == "" || r.Hit.Action == "allow" || r.Hit.Action == "forward"
}
func (g *Gateway) forward(ctx context.Context, n int, q *dns.Msg, source string, h health, receipt *model.AccessReceipt) (*dns.Msg, string, string, *model.BlockRule, error) {
	node := g.Config.Backends[n]
	raw, e := q.Copy().Pack()
	if e != nil {
		return nil, "", "", nil, e
	}
	tail := "/api/resolve?details=1&blocks=2&policies=1"
	if h.ResolveSchema >= 2 {
		tail += "&resolve_schema=2"
	}
	if deadline, ok := ctx.Deadline(); ok {
		tail += "&budget_ms=" + strconv.FormatInt(max(1, time.Until(deadline).Milliseconds()-5), 10)
	}
	req, e := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(node.URL, "/")+tail, bytes.NewReader(raw))
	if e != nil {
		return nil, "", "", nil, errors.New("后端地址无效")
	}
	platform.Expect(req, "backend", expectedName(node), h.Cluster, h.Instance)
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("X-DNS-Client-IP", source)
	g.Metrics.Forwarded.Add(1)
	resp, e := g.Client.Do(req)
	if e != nil {
		return nil, "", "", nil, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, "", "", nil, fmt.Errorf("后端 HTTP %d", resp.StatusCode)
	}
	limit := int64(dns.MaxMsgSize)
	if h.ResolveSchema >= 2 {
		limit = model.ResolveMaxBytes
	}
	raw, e = platform.VerifiedBody(resp.Body, limit)
	if e != nil {
		return nil, "", "", nil, e
	}
	var hit *model.BlockRule
	version, cluster := resp.Header.Get("X-DNS-Version"), resp.Header.Get("X-DNS-Cluster")
	if h.ResolveSchema >= 2 {
		if resp.Header.Get("Content-Type") != model.ResolveMedia {
			return nil, "", "", nil, errPeerChanged
		}
		meta, wire, e := model.UnpackResolve(raw)
		if e != nil {
			return nil, "", "", nil, e
		}
		if meta.Cluster != h.Cluster || meta.Instance != h.Instance || meta.Backend != h.ReportedName || meta.Published < h.PublishedRevision {
			return nil, "", "", nil, errPeerChanged
		}
		raw, version, cluster, hit, *receipt = wire, meta.Version, meta.Cluster, meta.Rule, meta.Receipt
	} else {
		content, e := extractPolicy(resp.Header.Get("Content-Type"), receipt)
		if e != nil {
			return nil, "", "", nil, e
		}
		hit = backendBlock(content)
	}
	m := new(dns.Msg)
	if e = m.Unpack(raw); e != nil {
		return nil, "", "", nil, e
	}
	if len(raw) > dns.MaxMsgSize || m.Id != q.Id || !m.Response || m.Opcode != q.Opcode || len(m.Question) != 1 || !strings.EqualFold(m.Question[0].Name, q.Question[0].Name) || m.Question[0].Qtype != q.Question[0].Qtype || m.Question[0].Qclass != q.Question[0].Qclass {
		return nil, "", "", nil, errors.New("后端 DNS 响应无效")
	}
	if m.Rcode == dns.RcodeServerFailure {
		return nil, "", "", nil, errBackendServfail
	}
	return m, version, cluster, hit, nil
}
func (g *Gateway) ServeDNS(w dns.ResponseWriter, q *dns.Msg) {
	start := time.Now()
	g.Metrics.Requests.Add(1)
	g.Metrics.Inflight.Add(1)
	defer g.Metrics.Inflight.Add(-1)
	defer g.Metrics.Observe(start)
	source := platform.IP(w.RemoteAddr().String())
	m, e := g.query(context.Background(), q, source.String(), start)
	if m != nil && m.Rcode == dns.RcodeRefused {
		g.refused.Add(1)
	}
	if e != nil {
		g.Metrics.Errors.Add(1)
	}
	resolver.Write(w, q, m)
}

// 同一请求仅增加一个结果桶。转发总数由成功和失败快照相加，避免跨采样时重复计数。
func (g *Gateway) forwardSnapshot() map[string]any {
	total, failed := g.forwardSuccess.Counts(), g.forwardFailures.Counts()
	for i := range total {
		total[i] += failed[i]
	}
	via := make(map[string][]uint64)
	for i := range g.failedVia {
		counts := g.failedVia[i].Counts()
		for _, n := range counts {
			if n != 0 {
				via[g.Config.Backends[i].Name] = counts
				break
			}
		}
	}
	return map[string]any{"path": "forward", "counts": total, "failed_counts": failed, "servfail_counts": via}
}

func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	wrap := g.Links.Auth(g.Config.HTTP.AllowedCIDRs).Wrap
	mux.HandleFunc("POST /api/diagnostics", wrap(g.diagnostics))
	mux.HandleFunc("GET /api/about", wrap(aboutHTTP))
	mux.HandleFunc("GET /api/notices", wrap(noticesHTTP))
	mux.HandleFunc("GET /api/status", wrap(func(w http.ResponseWriter, r *http.Request) {
		status := g.Cache.stats()
		communication := g.Links.Summary()
		status["communication"] = communication
		status["instance_id"] = communication["instance_id"]
		status["name"] = g.Config.Name
		status["version"] = Version
		status["diagnostic_schema"] = 1
		status["policy_schema"] = 1
		status["node_schema"] = 1
		status["engine_schema"] = 1
		status["cache_schema"] = 2
		status["ha_schema"] = 2
		status["cache_detail"] = g.cacheDetail()
		status["engine"] = g.engineMetrics()
		status["build_id"] = platform.ProgramDigest()
		status["heartbeat_seconds"] = g.Config.Heartbeat.Seconds()
		peers := g.statuses()
		healthy, ready := 0, 0
		for i := range peers {
			x := &peers[i]
			x.Forward = g.peers[i].snapshot()
			if x.blocks != nil {
				x.BlockApplied = x.blocks.appliedVersion
				x.BlockError = x.blocks.failure
				x.BlockUpdated = x.blocks.appliedAt
				x.BlockVersion = x.blocks.version
			}
			x.DataReady = x.Healthy && !x.outdated() && x.IdentityError == "" && (x.DNSReady == nil || *x.DNSReady)
			x.Ready = x.canForward()
			if x.IdentityError != "" {
				x.Reason = x.IdentityError
			}
			if x.Healthy {
				healthy++
			}
			if x.Ready {
				ready++
			}
			if x.Healthy && !x.Ready {
				if x.outdated() {
					x.Reason = "解析数据落后于同组已确认版本"
				} else if !x.readyAccess(false) {
					x.Reason = "访问策略未就绪"
				} else {
					x.Reason = "屏蔽规则未就绪"
				}
			}
		}
		status["backends"] = peers
		status["ready"] = ready
		status["outage"] = healthy == 0 && len(peers) > 0
		platform.JSON(w, 200, status)
	}))
	mux.HandleFunc("GET /api/metrics", wrap(func(w http.ResponseWriter, r *http.Request) {
		metrics := g.Metrics.Snapshot()
		metrics["communication"] = g.Links.Snapshot()
		forward := map[string]any{}
		for i, node := range g.Config.Backends {
			forward[node.Name] = g.peers[i].snapshot()
		}
		metrics["backend_forward"] = forward
		metrics["engine"] = g.engineMetrics()
		metrics["cache_detail"] = g.cacheDetail()
		metrics["resources"] = platform.Resources()
		metrics["slots_used"] = len(g.slots)
		metrics["slots_limit"] = cap(g.slots)
		metrics["blocked"] = g.blocked.Load()
		metrics["refused"] = g.refused.Load()
		metrics["cache_window"] = g.cacheWindowSnapshot()
		metrics["latency_paths"] = []map[string]any{
			{"path": "cache", "counts": g.cacheLatency.Counts()},
			g.forwardSnapshot(),
		}
		for key, value := range g.Cache.stats() {
			metrics[key] = value
		}
		platform.JSON(w, 200, metrics)
	}))
	mux.HandleFunc("GET /api/policies/stats", wrap(g.accessReport))
	mux.HandleFunc("GET /api/blocks/stats", wrap(g.serveBlockStats))
	for _, op := range []string{"query", "preview", "execute", "receipt"} {
		mux.HandleFunc("POST /api/cache/"+op, wrap(g.cacheAPI))
	}
	mux.HandleFunc("GET /api/cache", wrap(func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, 200, g.Cache.List(r.URL.Query().Get("name")))
	}))
	mux.HandleFunc("POST /api/cache/clear", wrap(func(w http.ResponseWriter, r *http.Request) {
		var filter struct {
			Backend string `json:"backend"`
			Name    string `json:"name"`
			Zone    string `json:"zone"`
			Type    string `json:"type"`
		}
		if e := platform.Decode(w, r, &filter); e != nil {
			platform.Error(w, 400, e)
			return
		}
		f := cacheFilter{Backend: filter.Backend, Name: filter.Name, Zone: filter.Zone, Type: filter.Type}
		if e := f.normalize(true); e != nil {
			platform.Error(w, 400, e)
			return
		}
		platform.JSON(w, 200, map[string]int{"cleared": g.Cache.Clear(f.Backend, f.Name, f.Zone, f.Type)})
	}))
	return mux
}

// 统一日志和本地日历时间，不依赖宿主机时区或系统时区数据库。
func init() {
	time.Local = time.FixedZone("Asia/Shanghai", 8*60*60)
}

func main() {
	path := flag.String("config", "config.yaml", "网关配置文件")
	versionOnly := flag.Bool("version", false, "显示程序版本并退出")
	flag.Parse()
	if *versionOnly {
		fmt.Printf("HMengine-DNS gateway %s\n", Version)
		return
	}
	if infoCommand() {
		return
	}
	c := Config{InstanceFile: "/var/lib/hmengine-dns/gateway.id",
		Listen: "0.0.0.0:53", Prefetch: 5 * time.Second,
		HTTP: platform.HTTPConfig{Listen: "0.0.0.0:8054", AllowedCIDRs: []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7"}},
	}
	if e := platform.Load(*path, &c); e != nil {
		log.Fatal(e)
	}
	g, e := New(c)
	if e != nil {
		log.Fatal(e)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e = g.bindInstance(); e != nil {
		log.Fatal(e)
	}
	go g.Heartbeat(ctx)
	go g.collectCacheWindow(ctx)
	go g.maintainCache(ctx)
	defer g.Links.CloseIdleConnections()
	server, e := platform.Serve(g.Config.HTTP, g.Handler())
	if e != nil {
		log.Fatal(e)
	}
	errs := make(chan error, 2)
	servers := []*dns.Server{}
	for _, network := range []string{"udp", "tcp"} {
		s := &dns.Server{Addr: c.Listen, Net: network, Handler: g, UDPSize: 1232, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
		servers = append(servers, s)
		go func() { errs <- s.ListenAndServe() }()
	}
	log.Printf("网关 %s 已启动，版本 %s", c.Name, Version)
	logLicense()
	select {
	case <-ctx.Done():
	case e := <-errs:
		log.Printf("DNS 监听失败: %v", e)
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server.Shutdown(shutdown)
	for _, s := range servers {
		s.ShutdownContext(shutdown)
	}
}

func (h health) clientView(ip netip.Addr) string {
	if h.access != nil && h.access.index != nil {
		return h.access.index.View(ip)
	}
	if h.blocks != nil && h.blocks.index != nil {
		return h.blocks.index.View(ip)
	}
	return ""
}

// 资格取自最近一次认证心跳。一次请求失败不能更改健康或数据版本。
// 已知落后的节点仍可参与未受变更影响的缓存复核，不占新回源的重试名额。
func (h health) canForward() bool {
	return h.Healthy && h.IdentityError == "" && (h.DNSReady == nil || *h.DNSReady) && h.readyAccess(false) && !h.behindBlockPolicy() && !h.outdated()
}
