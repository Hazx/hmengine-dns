// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/miekg/dns"
)

// 原有字段次序参与旧备份、复制与缓存版本的计算。
type Policy struct {
	Suffix     string   `json:"suffix"`
	View       string   `json:"view,omitempty"`
	Action     string   `json:"action"`
	Value      string   `json:"value,omitempty"`
	ID         string   `json:"id,omitempty"`
	CIDR       string   `json:"cidr,omitempty"`
	Match      string   `json:"match,omitempty"`
	Types      []string `json:"types,omitempty"`
	Addresses  []string `json:"addresses,omitempty"`
	Other      string   `json:"other,omitempty"`
	TTL        *uint32  `json:"ttl,omitempty"`
	Disabled   bool     `json:"disabled,omitempty"`
	ExpiresAt  int64    `json:"expires_at,omitempty"`
	Legacy     bool     `json:"legacy_order,omitempty"`
	Generation uint64   `json:"generation,omitempty"`
	Owner      string   `json:"owner,omitempty"`
	Project    string   `json:"project,omitempty"`
	Remark     string   `json:"remark,omitempty"`
	CreatedBy  string   `json:"created_by,omitempty"`
	CreatedAt  int64    `json:"created_at,omitempty"`
	UpdatedAt  int64    `json:"updated_at,omitempty"`
}

func (p Policy) Active(now int64) bool { return !p.Disabled && (p.ExpiresAt == 0 || p.ExpiresAt > now) }
func (p Policy) Wire() Policy {
	p.Owner, p.Project, p.Remark, p.CreatedBy = "", "", "", ""
	p.CreatedAt, p.UpdatedAt = 0, 0
	return p
}
func (p Policy) Mode() string {
	if p.CIDR != "" {
		return "source"
	}
	if p.Match == "" {
		return "suffix"
	}
	return p.Match
}
func (p Policy) Label() string {
	switch p.Mode() {
	case "source":
		return p.CIDR
	case "default":
		return "默认动作"
	case "sub":
		return "*." + p.Suffix
	case "suffix":
		return "**." + p.Suffix
	}
	return p.Suffix
}
func (p Policy) Seconds(now int64) uint32 {
	ttl := uint32(30)
	if p.Action == "address" {
		ttl = 60
	}
	if p.TTL != nil {
		ttl = *p.TTL
	}
	if p.ExpiresAt > 0 {
		ttl = uint32(min(int64(ttl), max(int64(0), p.ExpiresAt-now)))
	}
	return ttl
}
func (p Policy) IPs() []string {
	if len(p.Addresses) > 0 {
		return p.Addresses
	}
	if p.Value != "" && p.Action == "address" {
		return []string{p.Value}
	}
	return nil
}
func accessDigest(x any) string {
	raw, _ := json.Marshal(x)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

type AccessSnapshot struct {
	Schema  int      `json:"schema"`
	Default string   `json:"default"`
	Sources []Policy `json:"sources,omitempty"`
	Rules   []Policy `json:"rules,omitempty"`
	Views   []View   `json:"views,omitempty"`
}

func (s AccessSnapshot) Version() string { return accessDigest(s) }

type AccessMark struct {
	ID         string `json:"id,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Action     string `json:"action,omitempty"`
}

func (p *Policy) Mark(action string) AccessMark {
	if p == nil {
		return AccessMark{Action: action}
	}
	return AccessMark{p.ID, p.Generation, action}
}

type policyKey struct {
	suffix, view string
	mode         string
}
type AccessIndex struct {
	defaultAction string
	sources       map[netip.Prefix]*Policy
	v4, v6        []int
	views         *ViewIndex
	domain        map[policyKey][]*Policy
	ranks         map[*Policy]int
	deadlines     []int64
}

func (s AccessSnapshot) Compile() (*AccessIndex, error) {
	if s.Schema != 1 || s.Default != "allow" && s.Default != "refuse" {
		return nil, errors.New("访问策略快照格式或默认动作无效")
	}
	views, e := CompileViews(s.Views)
	if e != nil {
		return nil, e
	}
	a := &AccessIndex{defaultAction: s.Default, views: views, sources: map[netip.Prefix]*Policy{}, domain: map[policyKey][]*Policy{}, ranks: map[*Policy]int{}}
	for i := range s.Sources {
		p := &s.Sources[i]
		prefix, err := netip.ParsePrefix(p.CIDR)
		if err != nil || p.Action != "allow" && p.Action != "refuse" {
			return nil, errors.New("来源规则无效")
		}
		if p.Disabled {
			continue
		}
		if p.ExpiresAt > 0 {
			a.deadlines = append(a.deadlines, p.ExpiresAt)
		}
		prefix = prefix.Masked()
		if a.sources[prefix] != nil {
			continue
		}
		a.sources[prefix] = p
		lengths := &a.v6
		if prefix.Addr().Is4() {
			lengths = &a.v4
		}
		if !slices.Contains(*lengths, prefix.Bits()) {
			*lengths = append(*lengths, prefix.Bits())
		}
	}
	slices.Sort(a.v4)
	slices.Reverse(a.v4)
	slices.Sort(a.v6)
	slices.Reverse(a.v6)
	for i := range s.Rules {
		p := &s.Rules[i]
		if p.Disabled {
			continue
		}
		if p.ExpiresAt > 0 {
			a.deadlines = append(a.deadlines, p.ExpiresAt)
		}
		switch p.Action {
		case "allow", "refuse", "nxdomain", "nodata", "address", "forward":
		default:
			return nil, errors.New("域名策略动作无效")
		}
		key := policyKey{p.Suffix, p.View, p.Mode()}
		a.domain[key] = append(a.domain[key], p)
		a.ranks[p] = i
	}
	slices.Sort(a.deadlines)
	a.deadlines = slices.Compact(a.deadlines)
	return a, nil
}
func (a *AccessIndex) Epoch(now int64) int {
	if a == nil {
		return 0
	}
	n, _ := slices.BinarySearch(a.deadlines, now+1)
	return n
}
func (a *AccessIndex) NextExpiry(now int64) int64 {
	if a == nil {
		return 0
	}
	n := a.Epoch(now)
	if n < len(a.deadlines) {
		return a.deadlines[n]
	}
	return 0
}
func (a *AccessIndex) View(ip netip.Addr) string {
	if a == nil {
		return ""
	}
	return a.views.Match(ip)
}
func (a *AccessIndex) Source(ip netip.Addr, now int64) (bool, *Policy) {
	if a == nil || !ip.IsValid() {
		return false, nil
	}
	ip = ip.Unmap()
	lengths := a.v6
	if ip.Is4() {
		lengths = a.v4
	}
	for _, n := range lengths {
		if rule := a.sources[netip.PrefixFrom(ip, n).Masked()]; rule != nil && rule.Active(now) {
			return rule.Action == "allow", rule
		}
	}
	return a.defaultAction == "allow", nil
}
func (p *Policy) Applies(typ uint16) bool {
	return len(p.Types) == 0 || slices.Contains(p.Types, dns.TypeToString[typ])
}

// 按 DNS 标签遍历。旧同范围规则保留先后次序，新规则按匹配方式、视图、查询类型细分。
func (a *AccessIndex) Domain(name, view string, typ uint16, now int64) *Policy {
	if a == nil {
		return nil
	}
	best := func(suffix, mode string) *Policy {
		var pick *Policy
		for i, scope := range [2]string{view, ""} {
			if i == 1 && view == "" {
				break
			}
			var candidate *Policy
			for _, r := range a.domain[policyKey{suffix, scope, mode}] {
				if !r.Active(now) || !r.Applies(typ) {
					continue
				}
				if candidate == nil || len(candidate.Types) == 0 && len(r.Types) > 0 {
					candidate = r
				}
				if len(candidate.Types) > 0 {
					break
				}
			}
			if candidate != nil && (pick == nil || candidate.Legacy && pick.Legacy && a.ranks[candidate] < a.ranks[pick]) {
				pick = candidate
			}
		}
		return pick
	}
	name = Name(name)
	for suffix := name; ; {
		mode := "sub"
		if suffix == name {
			mode = "exact"
		}
		if p := best(suffix, mode); p != nil {
			return p
		}
		if p := best(suffix, "suffix"); p != nil {
			return p
		}
		if suffix == "." {
			break
		}
		_, suffix, _ = strings.Cut(suffix, ".")
		if suffix == "" {
			suffix = "."
		}
	}
	return best(".", "default")
}
func (p *Policy) Effect(typ uint16) string {
	if p == nil {
		return ""
	}
	if p.Action != "address" {
		return p.Action
	}
	for _, s := range p.IPs() {
		ip, err := netip.ParseAddr(s)
		if err == nil && (typ == dns.TypeA && ip.Is4() || typ == dns.TypeAAAA && ip.Is6()) {
			return "address"
		}
	}
	if p.Other != "" {
		return p.Other
	}
	return "nodata"
}

// 仅构造终止解析的应答。放行和指定上游继续经过本地记录、权威区域及强制解析。
func (p *Policy) Reply(q *dns.Msg, serial uint64, now int64) *dns.Msg {
	if p == nil || len(q.Question) != 1 {
		return nil
	}
	question := q.Question[0]
	effect := p.Effect(question.Qtype)
	if effect == "allow" || effect == "forward" || effect == "" {
		return nil
	}
	m := new(dns.Msg)
	m.SetReply(q)
	m.RecursionAvailable = true
	ttl := p.Seconds(now)
	switch effect {
	case "refuse":
		m.Rcode = dns.RcodeRefused
	case "nxdomain", "nodata":
		if effect == "nxdomain" {
			m.Rcode = dns.RcodeNameError
		}
		if p.Action == "address" && p.Legacy {
			return m
		}
		m.Ns = []dns.RR{&dns.SOA{Hdr: dns.RR_Header{Name: question.Name, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: ttl}, Ns: "ns.invalid.", Mbox: "hostmaster.invalid.", Serial: uint32(serial), Refresh: 3600, Retry: 600, Expire: 86400, Minttl: ttl}}
	case "address":
		for _, s := range p.IPs() {
			addr, err := netip.ParseAddr(s)
			if err != nil {
				continue
			}
			h := dns.RR_Header{Name: question.Name, Rrtype: question.Qtype, Class: dns.ClassINET, Ttl: ttl}
			if question.Qtype == dns.TypeA && addr.Is4() {
				m.Answer = append(m.Answer, &dns.A{Hdr: h, A: net.IP(addr.AsSlice())})
			}
			if question.Qtype == dns.TypeAAAA && addr.Is6() {
				m.Answer = append(m.Answer, &dns.AAAA{Hdr: h, AAAA: net.IP(addr.AsSlice())})
			}
		}
	}
	return m
}

// 只沿响应问题对应的 CNAME 链前进，不能根据无关的附加记录判定。
func (a *AccessIndex) Alias(q, m *dns.Msg, view string, now int64) *Policy {
	if a == nil || m == nil || len(q.Question) != 1 {
		return nil
	}
	current := Name(q.Question[0].Name)
	for hop := 0; hop < 16; hop++ {
		target := ""
		for _, rr := range m.Answer {
			if c, ok := rr.(*dns.CNAME); ok && Name(c.Hdr.Name) == current {
				target = Name(c.Target)
				break
			}
		}
		if target == "" || target == current {
			return nil
		}
		p := a.Domain(target, view, q.Question[0].Qtype, now)
		if p != nil {
			switch p.Effect(q.Question[0].Qtype) {
			case "refuse", "nxdomain", "nodata", "address":
				return p
			}
		}
		current = target
	}
	return nil
}

type AccessReceipt struct {
	HardUntil  int64  `json:"valid_until,omitempty"`
	CacheStamp string `json:"stamp,omitempty"`
	Group      string `json:"group,omitempty"`
	Order      string `json:"order,omitempty"`
	Owner      string `json:"owner,omitempty"`
	SetID      string `json:"set_id,omitempty"`

	Version string     `json:"version"`
	Epoch   int        `json:"epoch"`
	Hit     AccessMark `json:"hit"`
}

func (a *AccessIndex) CapTTL(m *dns.Msg, now int64) {
	deadline := a.NextExpiry(now)
	if deadline == 0 || m == nil {
		return
	}
	for _, set := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range set {
			h := rr.Header()
			if h.Rrtype != dns.TypeOPT && int64(h.Ttl) > deadline-now {
				h.Ttl = uint32(deadline - now)
			}
		}
	}
}
