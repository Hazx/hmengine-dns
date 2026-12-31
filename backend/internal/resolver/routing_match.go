// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/diagnostic"
	"hmengine-dns/backend/internal/model"
)

func (i *Index) installZones(zones []model.Zone) {
	i.zones = model.IndexZones(zones)
	for _, z := range zones {
		if z.Disabled {
			continue
		}
		i.names[z.View+"/"+z.Name] = true
	}
}
func (i *Index) zone(name, view string) string {
	if z := i.zones.Match(name, view); z != nil {
		return z.Name
	}
	return ""
}
func (i *Index) negativeSOA(z *model.Zone, view string, now int64, receipt *model.AccessReceipt) *dns.SOA {
	entries, _ := i.lookupAt(view, z.Name, now, receipt)
	for _, item := range entries {
		if rr, ok := item.rr.(*dns.SOA); ok && (item.expires == 0 || item.expires > now) {
			receipt.Limit(item.expires)
			answer := *rr
			answer.Hdr.Ttl = min(answer.Hdr.Ttl, answer.Minttl)
			if item.expires > 0 && int64(answer.Hdr.Ttl) > item.expires-now {
				answer.Hdr.Ttl = uint32(item.expires - now)
			}
			return &answer
		}
	}
	return z.Authority(i.State.DNSRevision)
}

func (i *Index) forwardGroup(name, view string) string {
	return i.matchGroup(name, view)
}

type routeCandidate struct {
	Suffix   string `json:"suffix"`
	View     string `json:"view"`
	Group    string `json:"group"`
	Selected bool   `json:"selected"`
}
type routeMatch struct {
	detail     *diagnostic.Result
	live       bool
	Access     model.AccessMark `json:"access"`
	TTL        *uint32          `json:"ttl,omitempty"`
	Answers    []string         `json:"answers,omitempty"`
	Origin     string           `json:"origin,omitempty"`
	Zone       string           `json:"zone,omitempty"`
	Force      bool             `json:"force,omitempty"`
	Blocked    bool             `json:"blocked,omitempty"`
	Policy     string           `json:"policy,omitempty"`
	Name       string           `json:"name"`
	Type       string           `json:"type"`
	Source     string           `json:"source"`
	View       string           `json:"view"`
	Steps      []string         `json:"steps"`
	Candidates []routeCandidate `json:"candidates"`
	Group      string           `json:"group"`
	Result     string           `json:"result"`
}

func (trace *routeMatch) step(format string, args ...any) {
	trace.Steps = append(trace.Steps, fmt.Sprintf(format, args...))
}
func (trace *routeMatch) forward(i *Index, name, view string) {
	match := model.MatchForward(i.State.Forwards, name, view)
	trace.Group = "default"
	if trace.detail == nil {
		for n, f := range i.State.Forwards {
			if f.Disabled || f.View != "" && f.View != view || !model.Under(name, f.Suffix) {
				continue
			}
			trace.Candidates = append(trace.Candidates, routeCandidate{f.Suffix, f.View, f.Group, n == match})
		}
	}
	if match >= 0 {
		rule := i.State.Forwards[match]
		trace.Group = rule.Group
		if trace.detail != nil {
			if rule.ID == "" {
				state := i.State
				state.RoutingIDs()
				rule.ID = state.Forwards[match].ID
			}
			trace.detail.Link("routing", rule.ID, rule.Suffix)
		}
		trace.step("命中条件转发 %s · %s", rule.Suffix, rule.Group)
	} else {
		trace.step("未命中条件转发，使用默认上游组")
	}
	trace.Result = "转发至上游组 " + trace.Group
}

func routingQuestion(name, qtype string) (*dns.Msg, error) {
	// 上游的 DNS 报文与控制器录入的后缀统一使用 ASCII。保留 SRV 下划线标签。
	input := strings.TrimSpace(name)
	n, err := model.RoutingSuffix(input)
	if err != nil || !model.ValidName(n) || len(n) > 254 {
		return nil, errors.New("请输入有效的查询域名")
	}
	typ := strings.ToUpper(strings.TrimSpace(qtype))
	switch typ {
	case "A", "AAAA", "TXT", "CNAME", "MX", "SRV", "NS", "SOA", "PTR":
	default:
		return nil, errors.New("不支持的查询类型")
	}
	q := new(dns.Msg).SetQuestion(n, dns.StringToType[typ])
	if _, err := q.Pack(); err != nil {
		return nil, errors.New("查询域名格式无效")
	}
	return q, nil
}

// 预览只调整上游和转发配置。记录、区域和屏蔽规则仍引用同一份不可变切片时，
// 复用已编译索引。遇到尚未应用到内存的快照时按传入数据构建索引。
func sameTable[T any](a, b []T) bool { return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0]) }

func (e *Engine) matchIndex(s model.State) *Index {
	if i := e.index.Load(); i != nil && i.State.Revision == s.Revision &&
		sameTable(i.State.Records, s.Records) && sameTable(i.State.Zones, s.Zones) &&
		sameTable(i.State.Blocks, s.Blocks) && sameTable(i.State.Views, s.Views) {
		acl, _ := s.AccessSnapshot().Compile()
		return &Index{State: s, Blocks: i.Blocks, records: i.records, names: i.names, until: i.until, zones: i.zones, access: acl}
	}
	return &buildRecordGraph(s, time.Now().Unix(), false).index
}

// RoutingMatch 使用传入的业务快照（可含草稿）和真实解析的本地分支，在将要转发时停止。
// 不接触线上查询的缓存、合并队列、请求计数及轮询位置。
func (e *Engine) RoutingMatch(s model.State, name, qtype, source string) (any, error) {
	q, err := routingQuestion(name, qtype)
	if err != nil {
		return nil, err
	}
	trace := &routeMatch{Name: q.Question[0].Name, Type: dns.TypeToString[q.Question[0].Qtype], Source: strings.TrimSpace(source), Candidates: []routeCandidate{}}
	var receipt model.AccessReceipt
	if trace.Source != "" {
		addr, err := netip.ParseAddr(trace.Source)
		if err != nil || addr.Zone() != "" {
			return nil, errors.New("模拟来源必须为有效 IP 地址")
		}
		acl, _ := s.AccessSnapshot().Compile()
		allowed, rule := acl.Source(addr, time.Now().Unix())
		if !allowed {
			trace.Result = "来源网段拒绝查询（REFUSED）"
			trace.step("来源 %s 不在允许查询的网段内", trace.Source)
			return trace, nil
		}
		if rule != nil {
			receipt.Limit(rule.ExpiresAt)
		}
		trace.View = model.SelectView(s, addr)
		trace.step("来源网段允许查询")
	} else {
		trace.step("未模拟客户端 IP，跳过来源限制，使用默认视图")
	}
	return e.traceView(e.matchIndex(s), q, trace, &receipt)
}

// 多视图对比共用单次读取的解析快照。和解析处理共用本地决策，在访问上游前停止。
func (e *Engine) PreviewViews(s model.State, name, qtype string, names []string) ([]any, error) {
	q, err := routingQuestion(name, qtype)
	if err != nil {
		return nil, err
	}
	idx := e.matchIndex(s)
	out := make([]any, 0, len(names))
	for _, view := range names {
		trace := &routeMatch{Name: q.Question[0].Name, Type: dns.TypeToString[q.Question[0].Qtype], View: view, Candidates: []routeCandidate{}}
		value, err := e.traceView(idx, q, trace, &model.AccessReceipt{})
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

func (e *Engine) traceView(i *Index, q *dns.Msg, trace *routeMatch, receipt *model.AccessReceipt) (any, error) {
	trace.step("查询视图 · %s", displayView(trace.View))
	block := func(hit *model.BlockRule, label string) {
		trace.Blocked = true
		trace.Result = label + "命中屏蔽规则 " + hit.Name + "（NXDOMAIN）"
		trace.step("%s命中域名屏蔽规则 %s", label, hit.Name)
		reply := receipt.BlockedReply(q)
		Cap(reply, receipt.HardUntil)
		ttl := TTL(reply)
		trace.TTL = &ttl
	}
	if hit := i.Blocks.Decide(trace.Name, trace.View, time.Now().Unix()); hit != nil {
		receipt.Limit(hit.ExpiresAt)
		if hit.Action != "allow" {
			block(hit, "")
			return trace, nil
		}
	}
	trace.step("未命中域名屏蔽")
	var forwarded bool
	r, err := e.resolve(context.Background(), i, q, trace.View, &forwarded, trace, &trace.Access, receipt)
	if err != nil {
		return nil, err
	}
	if !forwarded && trace.Access.Action == "forward" {
		trace.Access = model.AccessMark{}
		trace.step("本地已确定结果，不转发")
	}
	if forwarded {
		return trace, nil
	}
	now := time.Now().Unix()
	if hit := i.Blocks.DecideAliasesFor(r, trace.View, now, receipt); hit != nil && hit.Action != "allow" {
		block(hit, "别名")
	} else {
		if alias := i.access.AliasFor(q, r, trace.View, now, receipt); alias != nil {
			trace.Access = alias.Mark(alias.Effect(q.Question[0].Qtype))
			trace.step("别名命中访问策略 %s", alias.Label())
			r = alias.Reply(q, i.State.DNSRevision, now)
		}
		UniformTTL(r)
		Cap(r, receipt.HardUntil)
		if len(r.Answer)+len(r.Ns) > 0 {
			ttl := TTL(r)
			trace.TTL = &ttl
		}
		for _, rr := range r.Answer {
			fields := strings.SplitN(rr.String(), "\t", 5)
			value := rr.String()
			if len(fields) == 5 {
				value = fields[4]
			}
			trace.Answers = append(trace.Answers, dns.TypeToString[rr.Header().Rrtype]+" "+value)
		}
		kind := dns.RcodeToString[r.Rcode]
		if r.Rcode == dns.RcodeSuccess {
			found := false
			for _, rr := range r.Answer {
				if rr.Header().Rrtype == q.Question[0].Qtype {
					found = true
					break
				}
			}
			if !found {
				kind += " · NODATA"
			}
		}
		trace.Result = "本地响应 " + kind + "，不转发"
	}
	return trace, nil
}
