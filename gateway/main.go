// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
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
	BackendTimeout   time.Duration       `yaml:"backend_timeout"`
	Attempts         int                 `yaml:"max_backend_attempts"`
	PrefetchLimit    int                 `yaml:"max_prefetch"`
	BlockTopDomains  bool                `yaml:"block_top_domains"`
	InternalPassword string              `yaml:"internal_password" json:"-"`
	Name             string              `yaml:"name"`
	Listen           string              `yaml:"listen"`
	HTTP             platform.HTTPConfig `yaml:"http"`
	Backends         []platform.Node     `yaml:"backends"`
	Heartbeat        time.Duration       `yaml:"heartbeat_interval"`
	HeartbeatTimeout time.Duration       `yaml:"heartbeat_timeout"`
	QueryTimeout     time.Duration       `yaml:"query_timeout"`
	CacheEntries     int                 `yaml:"cache_entries"`
	CacheMemory      string              `yaml:"cache_memory"`
	MaxInflight      int                 `yaml:"max_inflight"`
	Prefetch         time.Duration       `yaml:"prefetch_before"`
}
type health struct {
	Changes       *model.CacheChange `json:"changes,omitempty"`
	pendingChange *updateFilter
	EngineSchema  int `json:"engine_schema,omitempty"`
	namespace     string
	LastOK        int64  `json:"last_success,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Ready         bool   `json:"ready"`
	BlockVersion  string `json:"block_version,omitempty"`
	BlockApplied  string `json:"block_applied,omitempty"`
	BlockError    string `json:"block_error,omitempty"`
	BlockUpdated  int64  `json:"block_updated,omitempty"`
	Program       string `json:"program_version,omitempty"`
	access        *policySnapshot
	PolicyVersion string `json:"policy_version,omitempty"`
	PolicyApplied string `json:"policy_applied,omitempty"`
	PolicyPending bool   `json:"policy_pending,omitempty"`
	PolicyError   string `json:"policy_error,omitempty"`
	PolicyUpdated int64  `json:"policy_updated,omitempty"`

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
	order           resolver.Orderer
	engine          engineMeter
	prefetchSlots   chan struct{}
	diagnosticBusy  atomic.Int32
	cacheAdmin      cacheManager
	policyStats     accessStats
	policyLoads     singleflight.Group
	Config          Config
	Client          *http.Client
	Cache           *Cache
	Metrics         platform.Metrics
	cacheLatency    platform.Latency
	forwardSuccess  platform.Latency
	forwardFailures platform.Latency
	failedVia       []platform.Latency
	cacheWindow     *cacheWindow
	mu              sync.RWMutex
	health          []health
	next            atomic.Uint64
	flights         resolver.Flights
	blockLoads      singleflight.Group
	blocked         atomic.Uint64
	blockStats      *blockStats
	refused         atomic.Uint64
	slots           chan struct{}
	prefetching     sync.Map
}

func New(c Config) (*Gateway, error) {
	if c.Name == "" || len(c.Backends) == 0 || len(c.Backends) > 128 {
		return nil, errors.New("必须配置网关名称及 1 至 128 个后端")
	}
	if err := platform.ValidatePassword(c.InternalPassword); err != nil {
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
	for _, n := range c.Backends {
		if n.Name == "" || seen[n.Name] || (!strings.HasPrefix(n.URL, "http://") && !strings.HasPrefix(n.URL, "https://")) {
			return nil, errors.New("后端名称、地址或凭据无效")
		}
		seen[n.Name] = true
	}
	g := &Gateway{prefetchSlots: make(chan struct{}, min(c.PrefetchLimit, max(0, c.MaxInflight/4))), Config: c, Client: &http.Client{Timeout: c.QueryTimeout, Transport: platform.NewTransport(c.InternalPassword, &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 128, IdleConnTimeout: 60 * time.Second}), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("不跟随后端重定向") }}, Cache: NewCache(cacheBudget, c.CacheEntries), health: make([]health, len(c.Backends)), slots: make(chan struct{}, c.MaxInflight)}
	g.policyStats.since = time.Now().Unix()
	g.cacheWindow = newCacheWindow(time.Now())
	g.blockStats = newBlockStats(c.BlockTopDomains, time.Now())
	g.failedVia = make([]platform.Latency, len(c.Backends))
	return g, nil
}
func (g *Gateway) check(ctx context.Context, n int) {
	node := g.Config.Backends[n]
	g.mu.RLock()
	since := g.health[n].CacheVersion
	g.mu.RUnlock()
	tail := "/heartbeat?blocks=2"
	if since != "" {
		tail += "&since=" + url.QueryEscape(since)
	}
	ctx, cancel := context.WithTimeout(ctx, g.Config.HeartbeatTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(node.URL, "/")+tail, nil)
	var report struct {
		health
		Paused      bool          `json:"paused"`
		Maintenance bool          `json:"maintenance"`
		Storage     *bool         `json:"storage_healthy"`
		QueryACL    *heartbeatACL `json:"query_acl"`
	}
	var reportedACL *queryACL
	resp, e := g.Client.Do(req)
	if e == nil {
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			e = json.NewDecoder(resp.Body).Decode(&report)
			if e == nil && (!report.Healthy || report.Cluster == "" || report.Version == "") {
				e = errors.New("心跳缺少数据归属或版本")
			}
			if e == nil {
				reportedACL, e = report.QueryACL.parse()
			}
		} else {
			e = fmt.Errorf("心跳 HTTP %d", resp.StatusCode)
			if resp.StatusCode == 503 && json.NewDecoder(resp.Body).Decode(&report) == nil {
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
	var snapshot *blockSnapshot
	var access *policySnapshot
	if e == nil {
		snapshot = g.loadBlocks(ctx, node.URL, report.Cluster, report.BlockVersion, reportedACL.revision)
		access = g.loadAccess(ctx, node.URL, report.Cluster, report.PolicyVersion, reportedACL.revision)
	}
	h := report.health
	h.reportedBlockVersion = report.BlockVersion
	h.Name = node.Name
	h.Checked = time.Now()
	g.mu.Lock()
	old := g.health[n]
	if e == nil {
		if h.PolicyVersion != "" {
			h.acl = reportedACL
		} else {
			h.acl, e = g.installACL(h.Cluster, reportedACL)
		}
	}
	if e != nil {
		h.Healthy = false
		h.LastOK = old.LastOK
		h.Program = old.Program
		h.Error = e.Error()
		h.Cluster = old.Cluster
		h.Version = old.Version
		h.CacheVersion = old.CacheVersion
		h.pendingChange = old.pendingChange
		h.EngineSchema = old.EngineSchema
		h.reportedBlockVersion = old.reportedBlockVersion
		h.reportedBlockRevision = old.reportedBlockRevision
		h.acl = old.acl
		h.blocks = old.blocks
		h.PolicyVersion = old.PolicyVersion
		h.assignAccess(old.access)
	} else {
		h.LastOK = h.Checked.Unix()
		h.reportedBlockRevision = reportedACL.revision
		h.blocks = g.installBlocks(h.Cluster, snapshot)
		h.assignAccess(g.installAccess(h.Cluster, access))
	}
	h.BlockPending = h.blocks != nil && h.blocks.pending
	h.namespace = old.namespace
	invalidate := h.Healthy && old.Version != "" && (old.cacheGeneration() != h.cacheGeneration() || old.Cluster != h.Cluster)
	var until uint64
	var delta *updateFilter
	if invalidate {
		until = g.Cache.watermark()
		delta = compileChange(h.Changes, old, h, until)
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
	h.Changes = nil
	g.health[n] = h
	g.mu.Unlock()
	if delta != nil {
		g.purgeDelta(n, h)
	} else if invalidate {
		_, _ = g.Cache.walk(context.Background(), cacheFilter{Backend: node.Name}, h.Checked, until, 0, 0, true)
	}
}
func (g *Gateway) Heartbeat(ctx context.Context) {
	for {
		var wg sync.WaitGroup
		for n := range g.Config.Backends {
			wg.Add(1)
			go func(n int) { defer wg.Done(); g.check(ctx, n) }(n)
		}
		wg.Wait()
		timer := time.NewTimer(g.Config.Heartbeat)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (g *Gateway) statuses() []health {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]health(nil), g.health...)
}

func (g *Gateway) cached(n int, key string, source netip.Addr, stale bool, q *dns.Msg, meter *accessMeter) (message *dns.Msg, expired, denied bool) {
	g.mu.RLock()
	h := g.health[n]
	meter.selectNode(h, n)
	if h.Healthy == stale || !h.allows(source) || !h.readyAccess(stale) || !strings.HasPrefix(key, g.Config.Backends[n].Name+"/"+h.accessKey()) {
		g.mu.RUnlock()
		return nil, false, false
	}
	hit := h.blockDecision(q, nil, source)
	if isDenied(hit) {
		g.mu.RUnlock()
		meter.blocked = true
		return g.finalDecision(q, nil, h.Cluster, hit), false, true
	}
	if h.BlockPending && (!stale || h.blocks.appliedVersion == "") {
		g.mu.RUnlock()
		return nil, false, false
	}
	if reply, mark := h.accessDecision(q, nil, source); reply != nil {
		g.mu.RUnlock()
		meter.mark = mark
		return reply, false, true
	}
	if !resolver.Cacheable(q) {
		g.mu.RUnlock()
		return nil, false, false
	}
	m, ok, expired := g.Cache.get(key, stale, &meter.receipt, h, &meter.mark)
	if !ok {
		g.mu.RUnlock()
		return nil, false, false
	}
	if h.blocks != nil && h.blocks.index != nil {
		if alias := h.blocks.index.DecideAliases(m, h.blocks.index.View(source), time.Now().Unix()); isDenied(alias) || hit == nil {
			hit = alias
		}
	}
	g.mu.RUnlock()
	meter.blocked = isDenied(hit)
	if !meter.blocked {
		if reply, mark := h.accessDecision(q, m, source); reply != nil {
			meter.mark = mark
			return reply, false, true
		}
	}
	return g.finalDecision(q, m, h.Cluster, hit), expired, isDenied(hit)
}

type forwardedReply struct {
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
	clientIP = clientIP.Unmap()
	hs := g.statuses()
	var meter accessMeter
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
	healthy := []int{}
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
		hasRules, allowed := false, false
		for n, h := range hs {
			hasRules = hasRules || h.acl != nil
			if !h.allows(clientIP) {
				continue
			}
			allowed = true
			if m, stale, denied := g.cached(n, keyFor(n), clientIP, true, q, &meter); denied {
				return m, nil
			} else if m != nil {
				g.Metrics.Hits.Add(1)
				g.cacheLatency.Observe(began)
				if stale {
					g.Metrics.Stale.Add(1)
				}
				m.Id = q.Id
				return m, nil
			}
		}
		if hasRules && !allowed {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		return resolver.Failure(q, dns.RcodeServerFailure), errors.New("所有后端心跳不健康且没有缓存")
	}
	if len(healthy) == 0 {
		return resolver.Failure(q, dns.RcodeRefused), nil
	}
	start := int(g.next.Add(1)-1) % len(healthy)
	for offset := range healthy {
		n := healthy[(start+offset)%len(healthy)]
		key := keyFor(n)
		if m, _, denied := g.cached(n, key, clientIP, false, q, &meter); denied {
			return m, nil
		} else if m != nil {
			g.Metrics.Hits.Add(1)
			g.cacheLatency.Observe(began)
			if g.Config.Prefetch > 0 && resolver.TTL(m) <= uint32(g.Config.Prefetch/time.Second) {
				g.prefetch(n, q, source, key)
			}
			m.Id = q.Id
			return m, nil
		}
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		return resolver.Failure(q, dns.RcodeServerFailure), errors.New("并发请求已达上限")
	}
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
	ctx, cancel := context.WithTimeout(ctx, g.Config.QueryTimeout)
	defer cancel()
	var token strings.Builder
	token.WriteString(hs[healthy[start]].Cluster)
	token.WriteByte(0)
	for _, j := range healthy {
		token.WriteString(hs[j].BlockVersion)
		token.WriteByte(0)
		token.WriteString(hs[j].cacheGeneration())
		token.WriteByte(0)
		token.WriteString(hs[j].accessKey())
		token.WriteByte(0)
	}
	val, flightErr, joined := g.flights.Do(ctx, token.String()+prefix, g.Config.QueryTimeout, func(ctx context.Context) (any, error) {
		attempts := 0
		var last error
		var refusedBy []int
		for offset := range healthy {
			n := healthy[(start+offset)%len(healthy)]
			g.mu.RLock()
			current := g.health[n]
			g.mu.RUnlock()
			if !current.Healthy || !current.readyAccess(false) {
				last = errors.New("后端心跳不健康")
				continue
			}
			if !current.allows(clientIP) {
				continue
			}
			if current.behindBlockPolicy() {
				last = errors.New("该后端的域名屏蔽规则尚未同步")
				continue
			}
			if hit := current.blockDecision(q, nil, clientIP); isDenied(hit) {
				return forwardedReply{hit: hit, backend: n, cluster: current.Cluster}, nil
			}
			var receipt model.AccessReceipt
			if attempts >= g.Config.Attempts || ctx.Err() != nil {
				break
			}
			attempts++
			budget := g.Config.BackendTimeout
			if deadline, ok := ctx.Deadline(); ok {
				left := time.Until(deadline)
				if attempts < min(g.Config.Attempts, len(healthy)) {
					budget = min(budget, left-left/5)
				} else {
					budget = min(budget, left)
				}
			}
			attempt, end := context.WithTimeout(ctx, budget)
			g.engine.attempts.Add(1)
			m, version, cluster, hit, e := g.forward(attempt, n, q, source, &receipt)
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
			if current.Cluster != cluster || !current.accepts(receipt) {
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
			if resolver.Cacheable(q) && (receipt.CacheStamp == "" || current.CacheVersion == receipt.CacheStamp) && current.cacheGeneration() == hs[n].cacheGeneration() && current.accessKey() == hs[n].accessKey() && cacheableAccess(receipt) && !isDenied(hit) && !current.BlockPending && ttl > 0 && current.Healthy && current.Version == version && current.Cluster == cluster {
				now := time.Now()
				g.Cache.putEngine(keyFor(n), m, cacheEntry{now, now.Add(time.Duration(ttl) * time.Second), g.Config.Backends[n].Name, model.Name(q.Question[0].Name), dns.TypeToString[q.Question[0].Qtype], version}, clientIP, current.clientView(clientIP), receipt, receipt.Hit)
			}
			g.mu.RUnlock()
			return forwardedReply{receipt: receipt, hit: hit, message: m, backend: n, cluster: cluster}, nil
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
		if current.Cluster != reply.cluster || reply.message != nil && !current.accepts(reply.receipt) {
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
			return g.finalDecision(q, nil, current.Cluster, hit), nil
		}
		if policy, mark := current.accessDecision(q, reply.message, clientIP); policy != nil {
			meter.mark = mark
			return policy, nil
		}
		m := reply.message.Copy()
		m.Id = q.Id
		return g.finalDecision(q, m, current.Cluster, hit), nil
	}
}
func (g *Gateway) prefetch(n int, q *dns.Msg, source, key string) {
	select {
	case g.prefetchSlots <- struct{}{}:
	default:
		g.engine.skipped.Add(1)
		return
	}
	if _, loaded := g.prefetching.LoadOrStore(key, true); loaded {
		<-g.prefetchSlots
		return
	}
	select {
	case g.slots <- struct{}{}:
	default:
		<-g.prefetchSlots
		g.engine.skipped.Add(1)
		g.prefetching.Delete(key)
		return
	}
	q = q.Copy()
	go func() {
		defer func() { <-g.slots; <-g.prefetchSlots; g.prefetching.Delete(key) }()
		ctx, cancel := context.WithTimeout(context.Background(), min(g.Config.QueryTimeout, g.Config.BackendTimeout))
		defer cancel()
		clientIP := platform.IP(source)
		g.mu.RLock()
		current := g.health[n]
		g.mu.RUnlock()
		if !current.Healthy || !current.readyAccess(false) || current.BlockPending || current.blocked(q, nil, clientIP) || !current.allows(clientIP) {
			return
		}
		var receipt model.AccessReceipt
		m, version, cluster, hit, e := g.forward(ctx, n, q, source, &receipt)
		if e != nil {
			return
		}
		ttl := resolver.TTL(m)
		if ttl == 0 {
			return
		}
		g.mu.RLock()
		defer g.mu.RUnlock()
		current = g.health[n]
		if receipt.CacheStamp != "" && receipt.CacheStamp != current.CacheVersion || !current.accepts(receipt) || !cacheableAccess(receipt) || !strings.HasPrefix(key, g.Config.Backends[n].Name+"/"+current.accessKey()) || isDenied(hit) || current.BlockPending || current.blocked(q, m, clientIP) || !current.Healthy || current.Version != version || current.Cluster != cluster || !current.allows(clientIP) {
			return
		}
		now := time.Now()
		g.Cache.putEngine(key, m, cacheEntry{now, now.Add(time.Duration(ttl) * time.Second), g.Config.Backends[n].Name, model.Name(q.Question[0].Name), dns.TypeToString[q.Question[0].Qtype], version}, clientIP, current.clientView(clientIP), receipt, receipt.Hit)
	}()
}

func cacheableAccess(r model.AccessReceipt) bool {
	return r.Hit.Action == "" || r.Hit.Action == "allow" || r.Hit.Action == "forward"
}
func (g *Gateway) forward(ctx context.Context, n int, q *dns.Msg, source string, receipt *model.AccessReceipt) (*dns.Msg, string, string, *model.BlockRule, error) {
	node := g.Config.Backends[n]
	raw, e := q.Pack()
	if e != nil {
		return nil, "", "", nil, e
	}
	tail := "/api/resolve?details=1&blocks=2&policies=1"
	if deadline, ok := ctx.Deadline(); ok {
		tail += "&budget_ms=" + strconv.FormatInt(max(1, time.Until(deadline).Milliseconds()-5), 10)
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(node.URL, "/")+tail, bytes.NewReader(raw))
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
	raw, e = io.ReadAll(io.LimitReader(resp.Body, 65536))
	if e != nil {
		return nil, "", "", nil, e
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
	content, err := extractPolicy(resp.Header.Get("Content-Type"), receipt)
	return m, resp.Header.Get("X-DNS-Version"), resp.Header.Get("X-DNS-Cluster"), backendBlock(content), err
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
	wrap := platform.NewAuth(g.Config.InternalPassword, g.Config.HTTP.AllowedCIDRs).Wrap
	mux.HandleFunc("POST /api/diagnostics", wrap(g.diagnostics))
	mux.HandleFunc("GET /api/about", wrap(aboutHTTP))
	mux.HandleFunc("GET /api/notices", wrap(noticesHTTP))
	mux.HandleFunc("GET /api/status", wrap(func(w http.ResponseWriter, r *http.Request) {
		status := g.Cache.stats()
		status["name"] = g.Config.Name
		status["version"] = Version
		status["diagnostic_schema"] = 1
		status["policy_schema"] = 1
		status["node_schema"] = 1
		status["engine_schema"] = 1
		status["engine"] = g.engineMetrics()
		status["build_id"] = platform.ProgramDigest()
		status["heartbeat_seconds"] = g.Config.Heartbeat.Seconds()
		peers := g.statuses()
		healthy, ready := 0, 0
		for i := range peers {
			x := &peers[i]
			if x.blocks != nil {
				x.BlockApplied = x.blocks.appliedVersion
				x.BlockError = x.blocks.failure
				x.BlockUpdated = x.blocks.appliedAt
				x.BlockVersion = x.blocks.version
			}
			x.Ready = x.Healthy && x.readyAccess(false) && !x.behindBlockPolicy()
			if x.Healthy {
				healthy++
			}
			if x.Ready {
				ready++
			}
			if x.Healthy && !x.Ready {
				if !x.readyAccess(false) {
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
		metrics["engine"] = g.engineMetrics()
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
	c := Config{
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
	go g.Heartbeat(ctx)
	go g.collectCacheWindow(ctx)
	server, e := platform.Serve(c.HTTP, g.Handler())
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
