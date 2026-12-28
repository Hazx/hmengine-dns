// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

type entry struct {
	row          int
	rr           dns.RR
	expires      int64
	forceResolve bool
}
type Index struct {
	inactive      map[string][]int
	nodeSnapshot  map[string]any
	access        *model.AccessIndex
	snapshot      model.AccessSnapshot
	accessVersion string
	views         *model.ViewIndex
	zones         model.ZoneIndex
	Blocks        *model.BlockIndex
	Policy        model.BlockPolicy
	BlockVersion  string
	legacyVersion string
	CacheVersion  string
	State         model.State
	Version       string
	records       map[string][]entry
	names         map[string]bool
	upstreams     map[string]*upstreamGroup
	bootstrap     *bootstrapResolver
	endpoints     []endpoint
	counters      map[endpoint]*upstreamCounter
	disabled      map[endpoint]bool
	groupCounters map[string]*forwardCounter
}
type Engine struct {
	index         atomic.Pointer[Index]
	flights       singleflight.Group
	Metrics       platform.Metrics
	localLatency  platform.Latency
	Timeout       time.Duration
	HTTP          *http.Client
	UpstreamSlots chan struct{}
	pressure      upstreamPressure
}

func New() *Engine {
	return &Engine{
		Timeout: 3 * time.Second, UpstreamSlots: make(chan struct{}, 4096),
		HTTP: &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				ForceAttemptHTTP2: true,
				MaxIdleConns:      128, MaxIdleConnsPerHost: 32,
				IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 3 * time.Second,
			},
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("DoH 不跟随重定向") },
		},
	}
}
func (e *Engine) Set(s model.State) {
	// 关联值已在管理写入时展开，解析索引无需持有常用记录目录。
	s.CommonRecords = nil
	s.PreserveBlockSettings(model.State{})
	s.RecycleBin = nil
	s.CommonRecycleBin = nil
	s.CommonRetentionDays = 0
	s.RetentionDays = 0
	asOf := time.Now()
	idx := &Index{State: s, Version: model.ExpiryVersion(s, asOf), records: map[string][]entry{}, names: map[string]bool{}}
	idx.views, _ = model.CompileViews(model.ActiveViews(s.Views))
	idx.snapshot = s.AccessSnapshot()
	idx.access, _ = idx.snapshot.Compile()
	idx.accessVersion = idx.snapshot.Version()
	idx.Policy = model.NewBlockPolicy(s)
	// 缓存中仅保存未被屏蔽的答案。屏蔽快照单独演进，变更后逐次复核命中的名称和别名。
	answers := s
	answers.Blocks = nil
	_, expiry, _ := strings.Cut(idx.Version, ":")
	idx.CacheVersion = model.DNSHash(answers) + ":" + expiry
	idx.BlockVersion = idx.Policy.Version()
	idx.legacyVersion = legacyBlockPolicy(idx.Policy).Version()
	idx.Blocks, _ = idx.Policy.Compile() // State 的视图网段已通过 Normalize 校验。
	previous := e.index.Load()
	e.buildRouting(idx, previous)
	now := asOf.Unix()
	for row, r := range s.Records {
		if r.Disabled || (r.ExpiresAt > 0 && r.ExpiresAt <= now) {
			// 诊断按名称解释跳过的配置，不能将其加入业务查询索引。
			if idx.inactive == nil {
				idx.inactive = map[string][]int{}
			}
			if len(idx.inactive[r.Name]) < 8 {
				idx.inactive[r.Name] = append(idx.inactive[r.Name], row)
			}
			continue
		}
		rr, err := model.RR(r)
		if err != nil {
			continue
		}
		key := r.View + "/" + r.Name
		idx.records[key] = append(idx.records[key], entry{row: row, rr: rr, expires: r.ExpiresAt, forceResolve: r.ForceResolve})
		for n := r.Name; ; {
			idx.names[r.View+"/"+n] = true
			if n == "." {
				break
			}
			_, rest, ok := strings.Cut(n, ".")
			if !ok || rest == "" {
				n = "."
			} else {
				n = rest
			}
		}
	}
	idx.installZones(s.Zones)
	var records int
	for _, entries := range idx.records {
		records += len(entries)
	}
	idx.nodeSnapshot = map[string]any{"loaded_at": time.Now().Unix(), "revision": s.Revision, "dns_version": idx.Version, "records": records, "blocks": len(idx.Policy.Rules), "sources": len(idx.snapshot.Sources), "policies": len(idx.snapshot.Rules), "views": len(idx.snapshot.Views), "zones": len(s.Zones), "groups": len(s.Groups), "block_version": idx.BlockVersion, "policy_version": idx.accessVersion}
	e.index.Store(idx)
	if previous != nil && previous.bootstrap != idx.bootstrap {
		previous.bootstrap.http.CloseIdleConnections()
	}
}
func (e *Engine) Version() string {
	if i := e.index.Load(); i != nil {
		return i.Version
	}
	return ""
}
func (e *Engine) State() model.State { return e.index.Load().State }
func (e *Engine) StateWithVersion() (model.State, string) {
	i := e.index.Load()
	return i.State, i.Version
}

// 旧网关只能识别名称和视图。普通规则保留原快照格式和摘要。
// 遇到例外或到期时间不能降级，保留完整摘要让旧网关进入快照待同步模式。
func legacyBlockPolicy(policy model.BlockPolicy) model.BlockPolicy {
	for _, r := range policy.Rules {
		if r.Action == "allow" || r.ExpiresAt != 0 {
			return policy
		}
	}
	legacy := model.BlockPolicy{Views: policy.Views, Rules: make([]model.BlockRule, 0, len(policy.Rules))}
	for _, r := range policy.Rules {
		legacy.Rules = append(legacy.Rules, model.BlockRule{Name: r.Name, View: r.View})
	}
	return legacy
}

func (e *Engine) HeartbeatSnapshot(v2 bool) (model.State, string, string, string) {
	i := e.index.Load()
	version := i.BlockVersion
	if !v2 {
		version = i.legacyVersion
	}
	return i.State, i.Version, version, i.CacheVersion
}
func (e *Engine) AccessPolicy() (model.AccessSnapshot, string, uint64) {
	i := e.index.Load()
	return i.snapshot, i.accessVersion, i.State.DNSRevision
}
func (e *Engine) AccessHeartbeat(v2 bool) (model.State, string, string, string, string) {
	i := e.index.Load()
	block := i.BlockVersion
	if !v2 {
		block = i.legacyVersion
	}
	return i.State, i.Version, block, i.CacheVersion, i.accessVersion
}
func (e *Engine) GatewayPolicy(v2 bool) (model.State, string, model.BlockPolicy) {
	i := e.index.Load()
	if !v2 {
		return i.State, i.legacyVersion, legacyBlockPolicy(i.Policy)
	}
	return i.State, i.BlockVersion, i.Policy
}
func (e *Engine) BlockSnapshot() (model.State, string, string, model.BlockPolicy) {
	i := e.index.Load()
	return i.State, i.Version, i.BlockVersion, i.Policy
}
func Key(q *dns.Msg, view string) string {
	m := q.Copy()
	m.Id = 0
	b, _ := m.Pack()
	return view + "/" + hex.EncodeToString(b)
}
func Failure(q *dns.Msg, code int) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(q, code)
	m.RecursionAvailable = true
	return m
}
func (e *Engine) Resolve(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, error) {
	m, view, _, _, err := e.ResolveDetailed(ctx, q, source)
	return m, view, err
}
func (e *Engine) ResolveVersion(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, string, error) {
	m, view, version, _, err := e.ResolveDetailed(ctx, q, source)
	return m, view, version, err
}
func (e *Engine) ResolveDetailed(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, string, *model.BlockRule, error) {
	return e.ResolveAccess(ctx, q, source, &model.AccessReceipt{})
}
func (e *Engine) ResolveAccess(ctx context.Context, q *dns.Msg, source netip.Addr, receipt *model.AccessReceipt) (*dns.Msg, string, string, *model.BlockRule, error) {
	i := e.index.Load()
	start := time.Now()
	e.Metrics.Requests.Add(1)
	e.Metrics.Inflight.Add(1)
	defer e.Metrics.Inflight.Add(-1)
	defer e.Metrics.Observe(start)
	if i == nil {
		return Failure(q, dns.RcodeServerFailure), "", "", nil, errors.New("解析数据未加载")
	}
	view := i.views.Match(source)
	*receipt = model.AccessReceipt{Version: i.accessVersion}
	receipt.Epoch = i.access.Epoch(start.Unix())
	if allowed, _ := i.access.Source(source, start.Unix()); !allowed {
		return Failure(q, dns.RcodeRefused), view, i.Version, nil, nil
	}
	if q.Response || len(q.Question) != 1 || q.Opcode != dns.OpcodeQuery {
		return Failure(q, dns.RcodeFormatError), view, i.Version, nil, nil
	}
	if q.Question[0].Qclass != dns.ClassINET {
		return Failure(q, dns.RcodeRefused), view, i.Version, nil, nil
	}
	forwarded := false
	defer func() {
		if !forwarded {
			e.localLatency.Observe(start)
		}
	}()
	if hit := i.Blocks.Match(q.Question[0].Name, view); hit != nil {
		return model.BlockedReply(q), view, i.Version, hit, nil
	}
	ctx, cancel := context.WithTimeout(ctx, e.Timeout)
	defer cancel()
	m, err := e.resolve(ctx, i, q.Copy(), view, &forwarded, nil, &receipt.Hit)
	if err != nil {
		e.Metrics.Errors.Add(1)
		return Failure(q, dns.RcodeServerFailure), view, i.Version, nil, err
	}
	if hit := i.Blocks.MatchAliases(m, view); hit != nil {
		return model.BlockedReply(q), view, i.Version, hit, nil
	}
	if !forwarded && receipt.Hit.Action == "forward" {
		receipt.Hit = model.AccessMark{}
	}
	now := time.Now().Unix()
	if p := i.access.Alias(q, m, view, now); p != nil {
		receipt.Hit = p.Mark(p.Effect(q.Question[0].Qtype))
		m = p.Reply(q, i.State.DNSRevision, now)
	}
	i.access.CapTTL(m, now)
	return m, view, i.Version, nil, nil
}
func (e *Engine) resolve(ctx context.Context, i *Index, q *dns.Msg, view string, forwarded *bool, trace *routeMatch, mark *model.AccessMark) (*dns.Msg, error) {
	name := model.Name(q.Question[0].Name)
	typ := q.Question[0].Qtype
	group := ""
	m := Failure(q, dns.RcodeSuccess)
	original := name
	for depth := 0; depth < 16; depth++ {
		// 每跳先检查屏蔽，再执行访问策略；指定上游只在正常解析确实需要转发时使用。
		now := time.Now().Unix()
		if p := i.access.Domain(name, view, typ, now); p != nil {
			effect := p.Effect(typ)
			if trace != nil {
				trace.detail.Link("policies", p.ID, p.Label())
				trace.Policy = p.Label() + " · " + effect
				trace.step("访问策略 %s · %s", p.Label(), effect)
			}
			switch effect {
			case "forward":
				group = p.Value
				*mark = p.Mark("forward")
			case "allow":
				if group == "" {
					*mark = p.Mark(effect)
				}
			default:
				*mark = p.Mark(effect)
				return p.Reply(q, i.State.DNSRevision, now), nil
			}
		} else if trace != nil {
			trace.step("%s 未命中访问策略", name)
		}
		// 每一跳都以本次目标判断权威边界，避免跨区别名泄露内网缺失项。
		authority := i.zones.Match(name, view)
		zone := ""
		if authority != nil {
			zone = authority.Name
		}
		if depth == 0 {
			m.Authoritative = zone != ""
		}
		entries, exists := i.lookup(view, name)
		if trace != nil {
			if zone != "" {
				if trace.detail != nil {
					trace.detail.Link("zones", model.ZoneKey(*authority), zone)
				}
				trace.Zone = zone
				trace.step("权威区域 %s", zone)
			}
			if len(entries) > 0 {
				owner := entries[0].rr.Header().Name
				origin := "默认记录"
				if view != "" {
					if local := i.records[view+"/"+owner]; len(local) > 0 && local[0].rr == entries[0].rr {
						origin = "专属记录"
					} else {
						origin = "继承默认"
					}
				}
				if owner != name {
					origin += " · 通配 " + owner
				}
				if depth == 0 {
					trace.Origin = origin
				}
				if trace.detail != nil && owner == name {
					origin += " · 精确匹配"
				}
				trace.step("%s · %s", name, origin)
			} else if trace.detail != nil {
				trace.step("%s 未命中本地记录", name)
				trace.explainMissing(i, name, view, now)
			}
		}
		found := false
		forceResolve := false
		next := ""
		for _, x := range entries {
			if x.expires > 0 && x.expires <= now {
				if trace != nil {
					trace.step("%s 临时记录已到期", name)
				}
				continue
			}
			if trace != nil && trace.detail != nil && x.row < len(i.State.Records) {
				rec := i.State.Records[x.row]
				trace.detail.Link("records", rec.ID, rec.Name+" "+rec.Type)
				if rec.CommonRecordID != "" {
					trace.detail.Link("common_records", rec.CommonRecordID, "关联常用记录")
				}
			}
			forceResolve = forceResolve || x.forceResolve
			rr := dns.Copy(x.rr)
			rr.Header().Name = name
			if x.expires > 0 {
				left := uint32(x.expires - now)
				if rr.Header().Ttl > left {
					rr.Header().Ttl = left
					if trace != nil {
						trace.step("临时记录剩余有效期限制 TTL 为 %d 秒", left)
					}
				}
			}
			if rr.Header().Rrtype == typ || typ == dns.TypeANY {
				m.Answer = append(m.Answer, rr)
				found = true
			} else if c, ok := rr.(*dns.CNAME); ok {
				m.Answer = append(m.Answer, c)
				next = c.Target
			}
		}
		if trace != nil && trace.detail != nil && !found && next == "" && len(entries) > 0 {
			trace.step("当前记录集没有 %s 类型的有效记录", dns.TypeToString[typ])
		}
		if trace != nil && forceResolve {
			trace.Force = true
			trace.step("已启用强制解析")
		}
		if authority != nil && name == zone && !found && next == "" && typ == dns.TypeNS && len(authority.NS) > 0 {
			for _, ns := range authority.NS {
				m.Answer = append(m.Answer, &dns.NS{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 300}, Ns: ns})
			}
			found = true
		}
		if found {
			if trace != nil {
				trace.step("命中本地记录 %s", name)
			}
			return m, nil
		}
		if next != "" {
			if trace != nil {
				trace.step("本地 CNAME %s → %s", name, next)
				if trace.detail != nil {
					for _, seen := range m.Answer {
						if strings.EqualFold(seen.Header().Name, next) {
							trace.step("CNAME 目标重复 · %s", next)
							break
						}
					}
				}
			}
			// 保留 CNAME 供外层统一判定，禁止继续查询被屏蔽的目标。
			if i.Blocks.Match(next, view) != nil {
				return m, nil
			}
			name = model.Name(next)
			continue
		}
		if zone != "" {
			if trace != nil {
				trace.step("命中权威区域 %s，不转发", zone)
				if trace.detail != nil && !(name == zone && typ == dns.TypeSOA) {
					if exists {
						trace.step("名称存在，指定类型无数据")
					} else {
						trace.step("权威区域内名称不存在")
					}
				}
			}
			if name == zone && typ == dns.TypeSOA {
				m.Answer = append(m.Answer, authority.Authority(i.State.DNSRevision))
			} else {
				if !exists {
					m.Rcode = dns.RcodeNameError
				}
				m.Ns = []dns.RR{i.negativeSOA(authority, view, now)}
			}
			return m, nil
		}
		if forceResolve {
			if trace != nil {
				trace.step("命中强制解析 %s，无此类型，不转发", name)
			}
			// 本地记录已确定该名称存在。未配置的类型返回 NODATA。
			return m, nil
		}
		// 包含外部 CNAME 的查询和 singleflight 等待者都属于转发路径。
		*forwarded = true
		if trace != nil {
			trace.step("%s 未命中有效本地答案、权威区域和强制解析", name)
			if group != "" {
				trace.Group = group
				trace.step("策略指定上游组 %s", group)
				trace.Result = "转发至上游组 " + group
			} else {
				trace.forward(i, name, view)
			}
			if trace.detail != nil {
				trace.detail.Group = trace.Group
				trace.detail.Link("routing", "", trace.Group)
				trace.detail.LocalAnswers = len(m.Answer)
			}
			if trace.live {
				up := q.Copy()
				if name != original {
					up.Question[0].Name = name
				}
				r, err := e.traceUpstream(ctx, i, up, trace)
				if err != nil || name == original {
					return r, err
				}
				m.Answer = append(m.Answer, r.Answer...)
				m.Ns, m.Extra, m.Rcode = r.Ns, r.Extra, r.Rcode
			}
			return m, nil
		}
		if name != original {
			up := q.Copy()
			up.Question[0].Name = name
			r, err := e.forward(ctx, i, up, view, group)
			if err != nil {
				return nil, err
			}
			m.Answer = append(m.Answer, r.Answer...)
			m.Ns = r.Ns
			m.Extra = r.Extra
			m.Rcode = r.Rcode
			return m, nil
		}
		return e.forward(ctx, i, q, view, group)
	}
	return nil, errors.New("CNAME 链过长或存在循环")
}
func (i *Index) lookup(view, name string) ([]entry, bool) {
	key := view + "/" + name
	if rs, ok := i.records[key]; ok {
		return rs, true
	}
	if rs, ok := i.records["/"+name]; ok {
		return rs, true
	}
	if i.names[key] || i.names["/"+name] {
		return nil, true
	}
	parent := name
	for parent != "." {
		_, parent, _ = strings.Cut(parent, ".")
		if parent == "" {
			parent = "."
		}
		if i.names[view+"/"+parent] || i.names["/"+parent] {
			wild := "*." + parent
			if parent == "." {
				wild = "*."
			}
			if rs, ok := i.records[view+"/"+wild]; ok {
				return rs, true
			}
			if rs, ok := i.records["/"+wild]; ok {
				return rs, true
			}
			break
		}
	}
	return nil, false
}
func soa(zone string, revision uint64) dns.RR {
	rr, _ := dns.NewRR(fmt.Sprintf("%s 30 IN SOA ns.invalid. hostmaster.invalid. %d 3600 600 86400 30", zone, uint32(revision)))
	return rr
}
func (e *Engine) forward(ctx context.Context, i *Index, q *dns.Msg, view, group string) (*dns.Msg, error) {
	timeout := e.Timeout
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	leader := false
	ch := e.flights.DoChan(i.Version+"/"+group+"/"+Key(q, view), func() (any, error) {
		leader = true
		c, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return e.forwardOnce(c, i, q.Copy(), view, group)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-ch:
		// singleflight 的发送发生在工作函数返回之后，只有发起方设置了自己的 leader。
		if !leader {
			e.pressure.current().merged.Add(1)
		}
		if result.Err != nil {
			return nil, result.Err
		}
		m := result.Val.(*dns.Msg).Copy()
		m.Id = q.Id
		return m, nil
	}
}
func (e *Engine) forwardOnce(ctx context.Context, i *Index, q *dns.Msg, view, group string) (*dns.Msg, error) {
	select {
	case e.UpstreamSlots <- struct{}{}:
		defer func() { <-e.UpstreamSlots }()
		e.pressure.observe(len(e.UpstreamSlots))
	default:
		e.pressure.current().rejected.Add(1)
		return nil, errors.New("上游并发查询已达上限")
	}
	if group == "" {
		group = i.forwardGroup(model.Name(q.Question[0].Name), view)
	}
	upstream := i.upstreams[group]
	if upstream == nil || len(upstream.config.Servers) == 0 {
		return nil, errors.New("没有可用上游配置")
	}
	return e.queryGroup(ctx, upstream, q)
}

type upstreamGroup struct {
	bootstrap                   *bootstrapResolver
	primaryStats, fallbackStats []*upstreamCounter
	config                      model.Group
	monitor                     *forwardCounter
	primary                     atomic.Uint64
	fallback                    atomic.Uint64
}

func (e *Engine) queryGroup(ctx context.Context, group *upstreamGroup, q *dns.Msg) (*dns.Msg, error) {
	var log forwardingLog
	start := time.Now()
	r, err := e.queryGroupLogged(ctx, group, q, &log)
	group.monitor.observe(start, log, err)
	return r, err
}
func (e *Engine) queryGroupLogged(ctx context.Context, group *upstreamGroup, q *dns.Msg, log *forwardingLog) (*dns.Msg, error) {
	primaryTimeout, attemptTimeout, fallbackTimeout, err := group.config.Timeouts()
	if err != nil {
		return nil, err
	}
	if len(group.config.FallbackServers) == 0 {
		if group.config.ServerTimeout == "" {
			attemptTimeout = e.Timeout
		}
		return e.queryTier(ctx, group, false, attemptTimeout, q, log)
	}
	// 首选阶段最多使用剩余时间的三分之二，保障备用查询的时间预算。
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		primaryTimeout = min(primaryTimeout, remaining-remaining/3)
	}
	primaryContext, cancel := context.WithTimeout(ctx, primaryTimeout)
	response, err := e.queryTier(primaryContext, group, false, attemptTimeout, q, log)
	cancel()
	if err == nil {
		return response, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return e.queryTier(ctx, group, true, fallbackTimeout, q, log)
}

func (e *Engine) queryTier(ctx context.Context, group *upstreamGroup, fallback bool, timeout time.Duration, q *dns.Msg, log *forwardingLog) (*dns.Msg, error) {
	servers, counter, stats := group.config.Servers, &group.primary, group.primaryStats
	if fallback {
		servers, counter, stats = group.config.FallbackServers, &group.fallback, group.fallbackStats
	}
	if len(servers) == 0 {
		return nil, errors.New("没有可用上游配置")
	}
	start := int((counter.Add(1) - 1) % uint64(len(servers)))
	var last error
	for n := range servers {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		e.Metrics.Forwarded.Add(1)
		attempt, cancel := context.WithTimeout(ctx, timeout)
		index := (start + n) % len(servers)
		began := time.Now()
		var peer upstreamPeer
		r, err := e.exchange(attempt, servers[index], q, group.bootstrap, &peer)
		cancel()
		err = checkResponse(r, err)
		end := time.Now()
		log.record(servers[index], fallback, r, err, end.Sub(began), peer)
		stats[index].record(end, end.Sub(began), err, fallback && n == 0, peer)
		if err == nil {
			return r, nil
		}
		last = err
	}
	return nil, last
}
func (e *Engine) Exchange(ctx context.Context, raw string, q *dns.Msg) (*dns.Msg, error) {
	var b *bootstrapResolver
	if idx := e.index.Load(); idx != nil {
		b = idx.bootstrap
	}
	return e.exchange(ctx, raw, q, b, &upstreamPeer{})
}
func (e *Engine) exchange(ctx context.Context, raw string, q *dns.Msg, boot *bootstrapResolver, peer *upstreamPeer) (*dns.Msg, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	_, ipErr := netip.ParseAddr(u.Hostname())
	if ipErr != nil && (boot == nil || u.Scheme != "https" && u.Scheme != "tls") {
		return nil, errors.New("上游域名缺少引导 DNS")
	}
	var r *dns.Msg
	if u.Scheme == "https" {
		b, err := q.Pack()
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/dns-message")
		req.Header.Set("Accept", "application/dns-message")
		client := e.HTTP
		if ipErr != nil {
			client = boot.http
		}
		resp, err := doHRequest(client, req, peer)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, protocolError(fmt.Sprintf("DoH 返回 HTTP %d", resp.StatusCode))
		}
		if strings.Split(resp.Header.Get("Content-Type"), ";")[0] != "application/dns-message" {
			return nil, protocolError("DoH 响应类型不是 application/dns-message")
		}
		b, err = io.ReadAll(io.LimitReader(resp.Body, 65536))
		if err != nil {
			return nil, err
		}
		r = new(dns.Msg)
		err = r.Unpack(b)
		if err != nil {
			return nil, protocolError("DoH 响应无法解码为 DNS 报文")
		}
	} else {
		network := u.Scheme
		if network == "tls" {
			network = "tcp-tls"
		}
		client := &dns.Client{Net: network, Timeout: e.Timeout, UDPSize: 1232}
		if network == "tcp-tls" {
			serverName := u.Query().Get("server_name")
			if serverName == "" {
				serverName = u.Hostname()
			}
			client.TLSConfig = &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
			// 两种加密上游沿用同一信任根，DoT 仍独立校验证书的名称。
			if boot != nil {
				client.TLSConfig.RootCAs = boot.roots
			}
		}
		if network == "tcp-tls" && ipErr != nil {
			t0 := time.Now()
			peer.stage = "bootstrap"
			ips, lookupErr := boot.lookup(ctx, u.Hostname())
			peer.bootstrap = time.Since(t0)
			if lookupErr != nil {
				return nil, bootstrapError{lookupErr}
			}
			for _, ip := range ips {
				peer.IP = ip.String()
				r, err = exchangeDNS(ctx, client, q, net.JoinHostPort(ip.String(), u.Port()), peer)
				if err == nil || ctx.Err() != nil {
					break
				}
			}
		} else {
			peer.IP = u.Hostname()
			r, err = exchangeDNS(ctx, client, q, u.Host, peer)
		}
		if err != nil {
			return nil, err
		}
		if r.Truncated && network == "udp" {
			peer.TCPRetry = true
			client.Net = "tcp"
			r, err = exchangeDNS(ctx, client, q, u.Host, peer)
			if err != nil {
				return nil, err
			}
		}
	}
	return r, validateReply(r, q)
}
func validateReply(r, q *dns.Msg) error {
	if !r.Response || r.Id != q.Id || len(r.Question) != len(q.Question) {
		return protocolError("上游响应与请求不匹配")
	}
	for n := range q.Question {
		if !strings.EqualFold(r.Question[n].Name, q.Question[n].Name) || r.Question[n].Qtype != q.Question[n].Qtype || r.Question[n].Qclass != q.Question[n].Qclass {
			return protocolError("上游问题字段不匹配")
		}
	}
	return nil
}

func TTL(m *dns.Msg) uint32 {
	if m.Truncated {
		return 0
	}
	ttl := uint32(86400)
	seen := false
	if m.Rcode != dns.RcodeSuccess && m.Rcode != dns.RcodeNameError {
		return 0
	}
	for _, rr := range append(append([]dns.RR{}, m.Answer...), m.Ns...) {
		if rr.Header().Rrtype == dns.TypeOPT {
			continue
		}
		t := rr.Header().Ttl
		if s, ok := rr.(*dns.SOA); ok && s.Minttl < t {
			t = s.Minttl
		}
		if t < ttl {
			ttl = t
		}
		seen = true
	}
	for _, rr := range m.Extra {
		if rr.Header().Rrtype != dns.TypeOPT && rr.Header().Ttl < ttl {
			ttl = rr.Header().Ttl
		}
	}
	if !seen {
		return 0
	}
	return ttl
}
func Age(m *dns.Msg, seconds uint32, stale bool) {
	if stale {
		m.AuthenticatedData = false
	}
	for _, part := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range part {
			h := rr.Header()
			if h.Rrtype == dns.TypeOPT {
				continue
			}
			if stale {
				h.Ttl = 30
			} else if h.Ttl > seconds {
				h.Ttl -= seconds
			} else {
				h.Ttl = 0
			}
		}
	}
}
func Write(w dns.ResponseWriter, q, r *dns.Msg) {
	if strings.HasPrefix(w.RemoteAddr().Network(), "udp") {
		size := uint16(512)
		if opt := q.IsEdns0(); opt != nil && opt.UDPSize() > size {
			size = opt.UDPSize()
			if size > 1232 {
				size = 1232
			}
		}
		r = r.Copy()
		r.Truncate(int(size))
	}
	_ = w.WriteMsg(r)
}

func (e *Engine) NodeSnapshot() map[string]any { return e.index.Load().nodeSnapshot }
