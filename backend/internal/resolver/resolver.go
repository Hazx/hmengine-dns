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
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

type entry struct {
	rr           dns.RR
	expires      int64
	forceResolve bool
}
type Index struct {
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
}
type Engine struct {
	index         atomic.Pointer[Index]
	flights       singleflight.Group
	Metrics       platform.Metrics
	localLatency  platform.Latency
	Timeout       time.Duration
	HTTP          *http.Client
	UpstreamSlots chan struct{}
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
	idx.Policy = model.NewBlockPolicy(s)
	// 缓存中仅保存未被屏蔽的答案。屏蔽快照单独演进，变更后逐次复核命中的名称和别名。
	answers := s
	answers.Blocks = nil
	_, expiry, _ := strings.Cut(idx.Version, ":")
	idx.CacheVersion = model.DNSHash(answers) + ":" + expiry
	idx.BlockVersion = idx.Policy.Version()
	idx.legacyVersion = legacyBlockPolicy(idx.Policy).Version()
	idx.Blocks, _ = idx.Policy.Compile() // State 的视图网段已通过 Normalize 校验。
	idx.upstreams = make(map[string]*upstreamGroup, len(s.Groups))
	previous := e.index.Load()
	idx.counters = make(map[endpoint]*upstreamCounter)
	idx.bootstrap = e.newBootstrap(idx, previous)
	for _, group := range s.Groups {
		primary := make([]*upstreamCounter, len(group.Servers))
		fallback := make([]*upstreamCounter, len(group.FallbackServers))
		for j, addr := range group.Servers {
			primary[j] = idx.counter(previous, group.Name, "primary", addr)
		}
		for j, addr := range group.FallbackServers {
			fallback[j] = idx.counter(previous, group.Name, "fallback", addr)
		}
		if previous != nil && previous.bootstrap == idx.bootstrap {
			if existing := previous.upstreams[group.Name]; existing != nil && model.Hash(existing.config) == model.Hash(group) {
				idx.upstreams[group.Name] = existing
				continue
			}
		}
		idx.upstreams[group.Name] = &upstreamGroup{config: group, bootstrap: idx.bootstrap, primaryStats: primary, fallbackStats: fallback}
	}
	now := asOf.Unix()
	for _, r := range s.Records {
		if r.Disabled || (r.ExpiresAt > 0 && r.ExpiresAt <= now) {
			continue
		}
		rr, err := model.RR(r)
		if err != nil {
			continue
		}
		key := r.View + "/" + r.Name
		idx.records[key] = append(idx.records[key], entry{rr: rr, expires: r.ExpiresAt, forceResolve: r.ForceResolve})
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
	for _, z := range s.Zones {
		idx.names[z.View+"/"+z.Name] = true
	}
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
	i := e.index.Load()
	start := time.Now()
	e.Metrics.Requests.Add(1)
	e.Metrics.Inflight.Add(1)
	defer e.Metrics.Inflight.Add(-1)
	defer e.Metrics.Observe(start)
	if i == nil {
		return Failure(q, dns.RcodeServerFailure), "", "", nil, errors.New("解析数据未加载")
	}
	view := model.SelectView(i.State, source)
	if !model.Allowed(i.State.AllowedCIDRs, source) {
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
	m, err := e.resolve(ctx, i, q.Copy(), view, &forwarded)
	if err != nil {
		e.Metrics.Errors.Add(1)
		return Failure(q, dns.RcodeServerFailure), view, i.Version, nil, err
	}
	if hit := i.Blocks.MatchAliases(m, view); hit != nil {
		return model.BlockedReply(q), view, i.Version, hit, nil
	}
	return m, view, i.Version, nil, nil
}
func (e *Engine) resolve(ctx context.Context, i *Index, q *dns.Msg, view string, forwarded *bool) (*dns.Msg, error) {
	name := model.Name(q.Question[0].Name)
	typ := q.Question[0].Qtype
	policies := append([]model.Policy(nil), i.State.Policies...)
	sort.SliceStable(policies, func(a, b int) bool { return len(policies[a].Suffix) > len(policies[b].Suffix) })
	for _, p := range policies {
		if p.View != "" && p.View != view || !model.Under(name, p.Suffix) {
			continue
		}
		switch p.Action {
		case "allow":
			goto answer
		case "refuse":
			return Failure(q, dns.RcodeRefused), nil
		case "nxdomain":
			m := Failure(q, dns.RcodeNameError)
			m.Ns = []dns.RR{soa(p.Suffix, i.State.DNSRevision)}
			return m, nil
		case "address":
			m := Failure(q, dns.RcodeSuccess)
			ip, _ := netip.ParseAddr(p.Value)
			if (typ == dns.TypeA && ip.Is4()) || (typ == dns.TypeAAAA && ip.Is6()) {
				rr, _ := dns.NewRR(fmt.Sprintf("%s 60 IN %s %s", name, dns.TypeToString[typ], p.Value))
				m.Answer = []dns.RR{rr}
			}
			return m, nil
		}
	}
answer:
	m := Failure(q, dns.RcodeSuccess)
	zone := ""
	for _, z := range i.State.Zones {
		if (z.View == "" || z.View == view) && model.Under(name, z.Name) && len(z.Name) > len(zone) {
			zone = z.Name
		}
	}
	original := name
	for depth := 0; depth < 16; depth++ {
		entries, exists := i.lookup(view, name)
		now := time.Now().Unix()
		found := false
		forceResolve := false
		next := ""
		for _, x := range entries {
			if x.expires > 0 && x.expires <= now {
				continue
			}
			forceResolve = forceResolve || x.forceResolve
			rr := dns.Copy(x.rr)
			rr.Header().Name = name
			if x.expires > 0 {
				left := uint32(x.expires - now)
				if rr.Header().Ttl > left {
					rr.Header().Ttl = left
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
		if found {
			m.Authoritative = zone != ""
			return m, nil
		}
		if next != "" {
			// 保留 CNAME 供外层统一判定，禁止继续查询被屏蔽的目标。
			if i.Blocks.Match(next, view) != nil {
				return m, nil
			}
			name = model.Name(next)
			continue
		}
		if zone != "" && model.Under(name, zone) {
			m.Authoritative = true
			if name == zone && typ == dns.TypeSOA {
				m.Answer = append(m.Answer, soa(zone, i.State.DNSRevision))
			} else {
				if !exists {
					m.Rcode = dns.RcodeNameError
				}
				m.Ns = []dns.RR{soa(zone, i.State.DNSRevision)}
			}
			return m, nil
		}
		if forceResolve {
			// 本地记录已确定该名称存在。未配置的类型返回 NODATA。
			return m, nil
		}
		// 包含外部 CNAME 的查询和 singleflight 等待者都属于转发路径。
		*forwarded = true
		if name != original {
			up := q.Copy()
			up.Question[0].Name = name
			r, err := e.forward(ctx, i, up, view)
			if err != nil {
				return nil, err
			}
			m.Answer = append(m.Answer, r.Answer...)
			m.Ns = r.Ns
			m.Extra = r.Extra
			m.Rcode = r.Rcode
			return m, nil
		}
		return e.forward(ctx, i, q, view)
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
func (e *Engine) forward(ctx context.Context, i *Index, q *dns.Msg, view string) (*dns.Msg, error) {
	timeout := e.Timeout
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	ch := e.flights.DoChan(i.Version+"/"+Key(q, view), func() (any, error) {
		c, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return e.forwardOnce(c, i, q.Copy(), view)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return nil, result.Err
		}
		m := result.Val.(*dns.Msg).Copy()
		m.Id = q.Id
		return m, nil
	}
}
func (e *Engine) forwardOnce(ctx context.Context, i *Index, q *dns.Msg, view string) (*dns.Msg, error) {
	select {
	case e.UpstreamSlots <- struct{}{}:
		defer func() { <-e.UpstreamSlots }()
	default:
		return nil, errors.New("上游并发查询已达上限")
	}
	group := "default"
	best := -1
	for _, f := range i.State.Forwards {
		if (f.View == "" || f.View == view) && model.Under(model.Name(q.Question[0].Name), f.Suffix) && len(f.Suffix) > best {
			group = f.Group
			best = len(f.Suffix)
		}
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
	primary                     atomic.Uint64
	fallback                    atomic.Uint64
}

func (e *Engine) queryGroup(ctx context.Context, group *upstreamGroup, q *dns.Msg) (*dns.Msg, error) {
	primaryTimeout, attemptTimeout, fallbackTimeout, err := group.config.Timeouts()
	if err != nil {
		return nil, err
	}
	if len(group.config.FallbackServers) == 0 {
		if group.config.ServerTimeout == "" {
			attemptTimeout = e.Timeout
		}
		return e.queryTier(ctx, group, false, attemptTimeout, q)
	}
	// 首选阶段最多使用剩余时间的三分之二，保障备用查询的时间预算。
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		primaryTimeout = min(primaryTimeout, remaining-remaining/3)
	}
	primaryContext, cancel := context.WithTimeout(ctx, primaryTimeout)
	response, err := e.queryTier(primaryContext, group, false, attemptTimeout, q)
	cancel()
	if err == nil {
		return response, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return e.queryTier(ctx, group, true, fallbackTimeout, q)
}

func (e *Engine) queryTier(ctx context.Context, group *upstreamGroup, fallback bool, timeout time.Duration, q *dns.Msg) (*dns.Msg, error) {
	servers, counter, stats := group.config.Servers, &group.primary, group.primaryStats
	if fallback {
		servers, counter, stats = group.config.FallbackServers, &group.fallback, group.fallbackStats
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
		if err == nil && (r.Rcode == dns.RcodeServerFailure || r.Rcode == dns.RcodeRefused) {
			err = protocolError("上游返回 " + dns.RcodeToString[r.Rcode])
		}
		stats[index].record(time.Now(), time.Since(began), err, fallback && n == 0, peer)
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
			ips, lookupErr := boot.lookup(ctx, u.Hostname())
			if lookupErr != nil {
				return nil, bootstrapError{lookupErr}
			}
			for _, ip := range ips {
				peer.IP = ip.String()
				r, _, err = client.ExchangeContext(ctx, q, net.JoinHostPort(ip.String(), u.Port()))
				if err == nil || ctx.Err() != nil {
					break
				}
			}
		} else {
			peer.IP = u.Hostname()
			r, _, err = client.ExchangeContext(ctx, q, u.Host)
		}
		if err != nil {
			return nil, err
		}
		if r.Truncated && network == "udp" {
			client.Net = "tcp"
			r, _, err = client.ExchangeContext(ctx, q, u.Host)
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
