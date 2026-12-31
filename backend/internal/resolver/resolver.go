// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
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
	tableHash, viewHash, zoneHash, routeHash, baseStamp string
	nextExpiry                                          int64
	forwardIndex                                        map[string][]int
	until                                               map[string]int64
	down                                                map[string]bool
	changes                                             []model.CacheChange
	inactive                                            map[string][]int
	nodeSnapshot                                        map[string]any
	access                                              *model.AccessIndex
	snapshot                                            model.AccessSnapshot
	accessVersion                                       string
	views                                               *model.ViewIndex
	zones                                               model.ZoneIndex
	Blocks                                              *model.BlockIndex
	Policy                                              model.BlockPolicy
	BlockVersion                                        string
	legacyVersion                                       string
	CacheVersion                                        string
	State                                               model.State
	Version                                             string
	records                                             map[string][]entry
	names                                               map[string]bool
	upstreams                                           map[string]*upstreamGroup
	bootstrap                                           *bootstrapResolver
	endpoints                                           []endpoint
	counters                                            map[endpoint]*upstreamCounter
	disabled                                            map[endpoint]bool
	groupCounters                                       map[string]*forwardCounter
}
type Engine struct {
	publish       sync.Mutex
	stats         engineCounters
	pool          connectionPool
	order         Orderer
	index         atomic.Pointer[Index]
	flights       Flights
	Metrics       platform.Metrics
	localLatency  platform.Latency
	Timeout       time.Duration
	HTTP          *http.Client
	UpstreamSlots chan struct{}
	pressure      upstreamPressure
}

func New() *Engine {
	e := &Engine{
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
	_ = e.Configure(PoolConfig{})
	return e
}
func (e *Engine) install(s model.State) error {
	// 关联值已在管理写入时展开，解析索引无需持有常用记录目录。
	s.CommonRecords = nil
	s.PreserveBlockSettings(model.State{})
	s.RecycleBin = nil
	s.CommonRecycleBin = nil
	s.CommonRetentionDays = 0
	s.RetentionDays = 0
	asOf := time.Now()
	idx := &Index{State: s, Version: model.ExpiryVersion(s, asOf), records: map[string][]entry{}, names: map[string]bool{}}
	previous := e.index.Load()
	if err := idx.compile(previous, asOf.Unix()); err != nil {
		return err
	}
	answers := s
	answers.Blocks = nil
	_, expiry, _ := strings.Cut(idx.Version, ":")
	idx.baseStamp = model.DNSHash(answers) + ":" + expiry
	if previous != nil && len(previous.down) > 0 {
		idx.down = map[string]bool{}
		for _, row := range s.Records {
			if previous.down[row.ID] && !row.Disabled && row.RRSet.Check != "" {
				for _, v := range previous.records[row.View+"/"+row.Name] {
					old := previous.State.Records[v.row]
					if old.ID == row.ID && old.Value == row.Value && old.RRSet == row.RRSet {
						idx.down[row.ID] = true
						break
					}
				}
			}
		}
	}
	if previous != nil && idx.routeHash == previous.routeHash {
		idx.upstreams, idx.bootstrap, idx.endpoints, idx.counters, idx.disabled, idx.groupCounters = previous.upstreams, previous.bootstrap, previous.endpoints, previous.counters, previous.disabled, previous.groupCounters
	} else {
		e.buildRouting(idx, previous)
		if previous != nil {
			e.pool.reset()
		}
	}
	idx.track(previous)
	var records int
	for _, entries := range idx.records {
		records += len(entries)
	}
	idx.nodeSnapshot = map[string]any{"loaded_at": time.Now().Unix(), "revision": s.Revision, "dns_version": idx.Version, "records": records, "blocks": len(idx.Policy.Rules), "sources": len(idx.snapshot.Sources), "policies": len(idx.snapshot.Rules), "views": len(idx.snapshot.Views), "zones": len(s.Zones), "groups": len(s.Groups), "block_version": idx.BlockVersion, "policy_version": idx.accessVersion}
	e.index.Store(idx)
	if previous != nil && previous.bootstrap != idx.bootstrap {
		previous.bootstrap.http.CloseIdleConnections()
	}
	return nil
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
func (e *Engine) Resolve(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, error) {
	m, view, _, _, err := e.ResolveDetailed(ctx, q, source)
	return m, view, err
}
func (e *Engine) ResolveVersion(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, string, error) {
	m, view, version, _, err := e.ResolveDetailed(ctx, q, source)
	return m, view, version, err
}
func (e *Engine) ResolveDetailed(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, string, *model.BlockRule, error) {
	var rec model.AccessReceipt
	m, v, stamp, rule, err := e.ResolveAccess(ctx, q, source, &rec)
	e.order.Apply(m, rec.Order, rec.SetID, rec.Owner, source.String())
	return m, v, stamp, rule, err
}
func (e *Engine) ResolveAccess(ctx context.Context, q *dns.Msg, source netip.Addr, receipt *model.AccessReceipt) (answer *dns.Msg, resultView, stamp string, blocked *model.BlockRule, failure error) {
	forwarded := false
	start := time.Now()
	e.Metrics.Requests.Add(1)
	e.Metrics.Inflight.Add(1)
	defer e.Metrics.Inflight.Add(-1)
	defer e.Metrics.Observe(start)
	ctx, cancel := context.WithTimeout(ctx, e.Timeout)
	defer cancel()
	// 回源期间发生配置切换或依赖到期时，仅在原有预算内重判一次。不能把
	// 第一次尝试的命中、截止时间、别名地址顺序带入第二次尝试的回执。
	for attempt := 0; ; attempt++ {
		i := e.index.Load()
		if i == nil {
			return Failure(q, dns.RcodeServerFailure), "", "", nil, errors.New("解析数据未加载")
		}
		resultView, stamp = i.views.Match(source), i.Version
		var sent bool
		answer, blocked, failure = e.resolveAt(ctx, i, q, source, resultView, &sent, receipt)
		forwarded = forwarded || sent
		if failure != errAnswerChanged && !e.answerChanged(i, receipt) {
			break
		}
		if attempt > 0 || ctx.Err() != nil {
			answer, blocked, failure = Failure(q, dns.RcodeServerFailure), nil, errAnswerChanged
			break
		}
	}
	if !forwarded {
		e.localLatency.Observe(start)
	}
	if failure != nil {
		e.Metrics.Errors.Add(1)
	}
	UniformTTL(answer)
	Cap(answer, receipt.HardUntil)
	Finalize(q, answer)
	e.countAnswer(answer, forwarded)
	return
}

var errAnswerChanged = errors.New("解析期间配置已变化或相关记录已到期")

func (e *Engine) answerChanged(i *Index, receipt *model.AccessReceipt) bool {
	if receipt.HardUntil > 0 && time.Now().Unix() >= receipt.HardUntil {
		return true
	}
	current := e.index.Load()
	return current != i && (current == nil || current.CacheVersion != i.CacheVersion ||
		current.accessVersion != i.accessVersion || current.BlockVersion != i.BlockVersion)
}

func (e *Engine) resolveAt(ctx context.Context, i *Index, q *dns.Msg, source netip.Addr, view string, forwarded *bool, receipt *model.AccessReceipt) (*dns.Msg, *model.BlockRule, error) {
	now := time.Now().Unix()
	*receipt = model.AccessReceipt{PublishedRevision: i.State.Revision, Scope: 2, Version: i.accessVersion, CacheStamp: i.CacheVersion, Epoch: i.access.Epoch(now)}
	allowed, sourceRule := i.access.Source(source, now)
	if !allowed {
		return Failure(q, dns.RcodeRefused), nil, nil
	}
	if sourceRule != nil {
		receipt.Limit(sourceRule.ExpiresAt)
	}
	if code := RequestError(q); code != 0 {
		e.stats.invalid.Add(1)
		return Failure(q, code), nil, nil
	}
	if hit := i.Blocks.Decide(q.Question[0].Name, view, now); hit != nil {
		receipt.Limit(hit.ExpiresAt)
		if hit.Action != "allow" {
			return receipt.BlockedReply(q), hit, nil
		}
	}
	m, err := e.resolve(ctx, i, q.Copy(), view, forwarded, nil, &receipt.Hit, receipt)
	if err != nil {
		return Failure(q, dns.RcodeServerFailure), nil, err
	}
	now = time.Now().Unix()
	if hit := i.Blocks.DecideAliasesFor(m, view, now, receipt); hit != nil && hit.Action != "allow" {
		return receipt.BlockedReply(q), hit, nil
	}
	if !*forwarded && receipt.Hit.Action == "forward" {
		receipt.Hit = model.AccessMark{}
	}
	if p := i.access.AliasFor(q, m, view, now, receipt); p != nil {
		receipt.Hit = p.Mark(p.Effect(q.Question[0].Qtype))
		m = p.Reply(q, i.State.DNSRevision, now)
	}
	return m, nil, nil
}
func (e *Engine) resolve(ctx context.Context, i *Index, q *dns.Msg, view string, forwarded *bool, trace *routeMatch, mark *model.AccessMark, receipt *model.AccessReceipt) (*dns.Msg, error) {
	name := model.Name(q.Question[0].Name)
	typ := q.Question[0].Qtype
	group := ""
	m := Failure(q, dns.RcodeSuccess)
	original := name
	var seen [17]string
	var supplied *dns.Msg
	var via string
	for depth := 0; depth <= 16; depth++ {
		for _, prev := range seen[:depth] {
			if prev == name {
				if trace != nil {
					trace.step("CNAME 循环 · %s", name)
				}
				return nil, errors.New("CNAME 存在循环")
			}
		}
		seen[depth] = name
		group = ""
		// 每跳先检查屏蔽，再执行访问策略；指定上游只在正常解析确实需要转发时使用。
		now := time.Now().Unix()
		if depth > 0 {
			if hit := i.Blocks.Decide(name, view, now); hit != nil {
				receipt.Limit(hit.ExpiresAt)
				if hit.Action != "allow" {
					return m, nil
				}
			}
		}
		if p := i.access.Domain(name, view, typ, now); p != nil {
			receipt.Limit(p.ExpiresAt)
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
		entries, exists := i.lookupAt(view, name, now, receipt)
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
		var forceUntil int64
		next := ""
		healthy := false
		if len(i.down) > 0 {
			for _, x := range entries {
				if x.rr.Header().Rrtype == typ && (x.expires == 0 || x.expires > now) && !i.down[i.State.Records[x.row].ID] {
					healthy = true
					break
				}
			}
		}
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
			if x.forceResolve {
				if !forceResolve || forceUntil != 0 && (x.expires == 0 || x.expires > forceUntil) {
					forceUntil = x.expires
				}
				forceResolve = true
			}
			header := x.rr.Header()
			if header.Rrtype != typ && typ != dns.TypeANY && header.Rrtype != dns.TypeCNAME {
				continue
			}
			if header.Rrtype == dns.TypeA || header.Rrtype == dns.TypeAAAA {
				if x.row < len(i.State.Records) {
					row := i.State.Records[x.row]
					if i.down[row.ID] {
						if healthy || typ == dns.TypeANY {
							if trace != nil {
								trace.step("跳过异常地址 %s", row.Value)
							}
							continue
						}
						if row.RRSet.AllDown == "servfail" {
							return nil, errors.New("记录集全部地址异常")
						}
					}
					if row.RRSet.Order != "" {
						receipt.Order = row.RRSet.Order
						receipt.Owner = name
						receipt.SetID = row.SetKey()
					}
				}
			}
			if trace == nil && !found && header.Name != name {
				e.stats.wildcard.Add(1)
			}
			receipt.Limit(x.expires)
			rr := dns.Copy(x.rr)
			rr.Header().Name = name
			if x.expires > 0 {
				left := uint32(min(x.expires-now, int64(1<<32-1)))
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
			supplied = nil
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
			// 保留 CNAME，下一跳先检查屏蔽再解析。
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
				m.Ns = []dns.RR{i.negativeSOA(authority, view, now, receipt)}
			}
			return m, nil
		}
		if forceResolve {
			receipt.Limit(forceUntil)
			if trace == nil {
				e.stats.forced.Add(1)
			}
			if trace != nil {
				trace.step("命中强制解析 %s，无此类型，不转发", name)
			}
			// 本地记录已确定该名称存在。未配置的类型返回 NODATA。
			return m, nil
		}
		if trace == nil && e.answerChanged(i, receipt) {
			return nil, errAnswerChanged
		}
		*forwarded = true
		selected := group
		if selected == "" {
			selected = i.forwardGroup(name, view)
		}
		if receipt.Group != "" && receipt.Group != selected {
			receipt.Group = "*"
		} else {
			receipt.Group = selected
		}
		if trace != nil {
			trace.step("%s 未命中有效本地答案、权威区域和强制解析", name)
			if group != "" {
				trace.Group = group
				trace.Policy = group
				trace.step("策略指定上游组 %s", group)
				trace.Result = "转发至上游组 " + group
			} else {
				trace.forward(i, name, view)
			}
			if trace.detail != nil {
				trace.detail.Group = selected
				trace.detail.Link("routing", "", selected)
				trace.detail.LocalAnswers = len(m.Answer)
			}
			if !trace.live {
				return m, nil
			}
		}
		if supplied == nil || via != selected || !coversTarget(supplied, name, typ) {
			up := q.Copy()
			if name != original {
				up.Question[0].Name = name
			}
			var err error
			if trace != nil {
				supplied, err = e.traceUpstream(ctx, i, up, trace)
			} else {
				supplied, err = e.forward(ctx, i, up, view, selected)
			}
			if err != nil {
				return nil, err
			}
			via = selected
		} else if trace != nil {
			trace.step("复用同组应答中 %s 的记录", name)
		}
		if supplied.Rcode != dns.RcodeSuccess && supplied.Rcode != dns.RcodeNameError {
			return Failure(q, supplied.Rcode), nil
		}
		// 每次只接受本跳真正需要的答案。遇到别名先回到本地决策，再决定是否复用包内的下一跳。
		if typ != dns.TypeCNAME && typ != dns.TypeANY {
			var alias *dns.CNAME
			for _, rr := range supplied.Answer {
				if c, ok := rr.(*dns.CNAME); ok && strings.EqualFold(c.Hdr.Name, name) && c.Hdr.Class == dns.ClassINET {
					if alias != nil && !strings.EqualFold(alias.Target, c.Target) {
						return nil, errors.New("上游别名目标冲突")
					}
					alias = c
				}
			}
			if alias != nil {
				m.Answer = append(m.Answer, alias)
				for _, rr := range supplied.Answer {
					if sig, ok := rr.(*dns.RRSIG); ok && strings.EqualFold(sig.Hdr.Name, name) && sig.TypeCovered == dns.TypeCNAME {
						m.Answer = append(m.Answer, sig)
					}
				}
				if trace != nil {
					trace.step("重新匹配别名目标 %s", alias.Target)
				}
				name = model.Name(alias.Target)
				continue
			}
		}
		if depth == 0 {
			// 显式 CNAME/ANY 不额外追查，已随包到达的可达别名仍要逐跳核对。
			relevant := map[string]bool{name: true}
			if typ == dns.TypeCNAME || typ == dns.TypeANY {
				next := name
				for range 16 {
					found := ""
					for _, rr := range supplied.Answer {
						if a, ok := rr.(*dns.CNAME); ok && model.Name(a.Hdr.Name) == next {
							found = model.Name(a.Target)
							break
						}
					}
					if found == "" {
						break
					}
					if relevant[found] {
						return nil, errors.New("CNAME 存在循环")
					}
					relevant[found] = true
					next = found
				}
			}
			var rows []dns.RR
			for _, rr := range supplied.Answer {
				h := rr.Header()
				if relevant[model.Name(h.Name)] || h.Rrtype == dns.TypeDNAME && model.Under(name, h.Name) {
					rows = append(rows, rr)
				}
			}
			if len(rows) != len(supplied.Answer) {
				supplied.AuthenticatedData = false
				supplied.Answer = rows
			}
			supplied.Answer = dns.Dedup(supplied.Answer, nil)
			return supplied, nil
		}
		for _, rr := range supplied.Answer {
			h := rr.Header()
			if h.Class == dns.ClassINET && strings.EqualFold(h.Name, name) && (h.Rrtype == typ || h.Rrtype == dns.TypeRRSIG || typ == dns.TypeANY) {
				m.Answer = append(m.Answer, rr)
			}
		}
		m.Answer = dns.Dedup(m.Answer, nil)
		m.Ns = supplied.Ns
		m.Extra = supplied.Extra
		m.Rcode = supplied.Rcode
		m.AuthenticatedData = false
		return m, nil
	}
	return nil, errors.New("CNAME 链过长或存在循环")
}
func (i *Index) lookup(view, name string) ([]entry, bool) {
	return i.lookupAt(view, name, time.Now().Unix(), nil)
}
func (i *Index) lookupAt(view, name string, t int64, receipt *model.AccessReceipt) ([]entry, bool) {
	if view != "" {
		if rs := i.live(view+"/"+name, t, receipt); len(rs) > 0 {
			return rs, true
		}
	}
	if rs := i.live("/"+name, t, receipt); len(rs) > 0 {
		return rs, true
	}
	if until, exists := i.enclosing(view, name, t); exists {
		receipt.Limit(until)
		return nil, true
	}
	parent := name
	for parent != "." {
		_, parent, _ = strings.Cut(parent, ".")
		if parent == "" {
			parent = "."
		}
		if until, exists := i.enclosing(view, parent, t); exists {
			wild := "*." + parent
			if parent == "." {
				wild = "*."
			}
			if view != "" {
				if rs := i.live(view+"/"+wild, t, receipt); len(rs) > 0 {
					return rs, true
				}
			}
			if rs := i.live("/"+wild, t, receipt); len(rs) > 0 {
				return rs, true
			}
			if receipt != nil && until != 0 && i.shadowsWildcard(view, parent, until) {
				receipt.Limit(until)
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
	v, err, joined := e.flights.Do(ctx, i.Version+"/"+group+"/"+Key(q, view), e.Timeout, func(work context.Context) (any, error) {
		return e.forwardOnce(work, i, q.Copy(), view, group)
	})
	if joined {
		e.pressure.current().merged.Add(1)
		e.stats.upstreamMerged.Add(1)
	}
	if err != nil {
		return nil, err
	}
	return Finalize(q, v.(*dns.Msg).Copy()), nil
}
func (e *Engine) forwardOnce(ctx context.Context, i *Index, q *dns.Msg, view, group string) (*dns.Msg, error) {
	select {
	case e.UpstreamSlots <- struct{}{}:
		defer func() { <-e.UpstreamSlots }()
		e.pressure.observe(len(e.UpstreamSlots))
		e.stats.outbound.Add(1)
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
	q = UpstreamQuery(q)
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
		e.pool.httpCalls.Add(1)
		if peer.reused {
			e.pool.httpHits.Add(1)
		}
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode == 429 {
			e.stats.rateLimit.Add(1)
		}
		if resp.StatusCode == 503 {
			e.stats.unavailable.Add(1)
		}
		if resp.StatusCode != 200 {
			return nil, protocolError(fmt.Sprintf("DoH 返回 HTTP %d", resp.StatusCode))
		}
		if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "application/dns-message" {
			return nil, protocolError("DoH 响应类型不是 application/dns-message")
		}
		b, err = io.ReadAll(io.LimitReader(resp.Body, 65536))
		if err != nil {
			return nil, err
		}
		if len(b) > dns.MaxMsgSize || len(b) < 12 {
			e.stats.large.Add(1)
			return nil, protocolError("DoH 响应报文长度无效")
		}
		r = new(dns.Msg)
		err = r.Unpack(b)
		if err != nil {
			return nil, protocolError("DoH 响应无法解码为 DNS 报文")
		}
		if age := strings.TrimSpace(resp.Header.Get("Age")); age != "" {
			n, e := strconv.ParseUint(age, 10, 32)
			if e != nil {
				return nil, protocolError("DoH Age 无效")
			}
			Age(r, uint32(n), false)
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
			for j, ip := range ips {
				peer.IP = ip.String()
				attempt, done := addressBudget(ctx, len(ips)-j)
				r, err = e.exchangeDNS(attempt, client, q, net.JoinHostPort(ip.String(), u.Port()), peer)
				done()
				if err == nil || ctx.Err() != nil {
					break
				}
			}
		} else {
			peer.IP = u.Hostname()
			r, err = e.exchangeDNS(ctx, client, q, u.Host, peer)
		}
		if err != nil {
			return nil, err
		}
		if r.Truncated && network == "udp" {
			peer.TCPRetry = true
			e.stats.tc.Add(1)
			client.Net = "tcp"
			r, err = e.exchangeDNS(ctx, client, q, u.Host, peer)
			if err != nil {
				return nil, err
			}
		}
	}
	if r.Truncated {
		return nil, protocolError("上游最终应答仍被截断")
	}
	if err := validateReply(r, q); err != nil {
		return nil, err
	}
	UniformTTL(r)
	return r, nil
}
func validateReply(r, q *dns.Msg) error {
	if r != nil {
		count := 0
		for _, rr := range r.Extra {
			if opt, ok := rr.(*dns.OPT); ok {
				count++
				if count > 1 || opt.Hdr.Name != "." || opt.Version() != 0 {
					return protocolError("上游 EDNS 扩展无效")
				}
			}
		}
	}
	if r == nil || !r.Response || r.Opcode != q.Opcode || r.Id != q.Id || len(r.Question) != len(q.Question) {
		return protocolError("上游响应与请求不匹配")
	}
	for n := range q.Question {
		if !strings.EqualFold(r.Question[n].Name, q.Question[n].Name) || r.Question[n].Qtype != q.Question[n].Qtype || r.Question[n].Qclass != q.Question[n].Qclass {
			return protocolError("上游问题字段不匹配")
		}
	}
	return nil
}

func (e *Engine) NodeSnapshot() map[string]any { return e.index.Load().nodeSnapshot }

func coversTarget(m *dns.Msg, name string, typ uint16) bool {
	for _, rr := range m.Answer {
		h := rr.Header()
		if h.Class == dns.ClassINET && strings.EqualFold(h.Name, name) && (h.Rrtype == typ || h.Rrtype == dns.TypeCNAME) {
			return true
		}
	}
	for _, rr := range m.Ns {
		if soa, ok := rr.(*dns.SOA); ok && model.Under(name, soa.Hdr.Name) {
			return true
		}
	}
	return false
}
