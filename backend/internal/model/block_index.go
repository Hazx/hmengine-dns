// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// 下发给网关的快照只含解析必需字段。
type BlockRule struct {
	Name       string `json:"name"`
	View       string `json:"view,omitempty"`
	ID         string `json:"id,omitempty"`
	Action     string `json:"action,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	// 仅在 CNAME 命中时由匹配函数填入，快照不包含实际查询名称。
	Matched string `json:"matched,omitempty"`
}
type BlockPolicy struct {
	Rules []BlockRule `json:"rules"`
	Views []View      `json:"views,omitempty"`
}

func (p BlockPolicy) Version() string {
	if len(p.Rules) == 0 {
		return "none"
	}
	raw, _ := json.Marshal(p)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

type blockKey struct {
	view, suffix string
	kind         byte
}
type BlockIndex struct {
	bySuffix map[blockKey]BlockRule
	views    *ViewIndex
}

func (p BlockPolicy) Compile() (*BlockIndex, error) {
	if len(p.Rules) == 0 {
		return nil, nil
	}
	index := &BlockIndex{bySuffix: make(map[blockKey]BlockRule, len(p.Rules))}
	views, err := CompileViews(p.Views)
	if err != nil {
		return nil, err
	}
	index.views = views
	for _, r := range p.Rules {
		key := blockKey{view: r.View, suffix: r.Name}
		if strings.HasPrefix(r.Name, "**.") {
			key.kind = 2
			key.suffix = r.Name[3:]
		} else if strings.HasPrefix(r.Name, "*.") {
			key.kind = 1
			key.suffix = r.Name[2:]
		}
		if (r.Action != "" && r.Action != "block" && r.Action != "allow") || (r.Action == "allow" && key.kind != 0) || r.Matched != "" || r.ExpiresAt < 0 {
			return nil, errors.New("屏蔽规则动作或有效期无效")
		}
		if _, exists := index.bySuffix[key]; exists {
			return nil, errors.New("重复的域名屏蔽规则")
		}
		index.bySuffix[key] = r
	}
	return index, nil
}
func (b *BlockIndex) View(ip netip.Addr) string {
	if b == nil {
		return ""
	}
	return b.views.Match(ip)
}

// 查询和管理预览共用一个遍历顺序。更具体的名称、匹配方式优先，
// 同一模式先查指定视图，再查所有视图。返回 false 时停止遍历。
func (b *BlockIndex) walk(raw, view string, visit func(BlockRule) bool) {
	if b == nil {
		return
	}
	name := Name(raw)
	for suffix := name; suffix != "."; {
		kind := byte(0)
		if suffix != name {
			kind = 1
		}
		for _, k := range [2]byte{kind, 2} {
			if view != "" {
				if r, ok := b.bySuffix[blockKey{view, suffix, k}]; ok && !visit(r) {
					return
				}
			}
			if r, ok := b.bySuffix[blockKey{"", suffix, k}]; ok && !visit(r) {
				return
			}
		}
		n, end := dns.NextLabel(suffix, 0)
		if end || n <= 0 || n >= len(suffix) {
			return
		}
		suffix = suffix[n:]
	}
}

func (b *BlockIndex) Candidates(name, view string) []BlockRule {
	var out []BlockRule
	b.walk(name, view, func(rule BlockRule) bool {
		out = append(out, rule)
		return true
	})
	return out
}

// Decide 在每次查询时判断到期。网关离线、长时间不刷新快照时也能生效。
func (b *BlockIndex) Decide(name, view string, now int64) *BlockRule {
	var winner *BlockRule
	b.walk(name, view, func(rule BlockRule) bool {
		if rule.ExpiresAt > 0 && rule.ExpiresAt <= now {
			return true
		}
		winner = &rule
		return false
	})
	return winner
}

func (b *BlockIndex) Match(raw, view string) *BlockRule {
	if b == nil {
		return nil
	}
	if r := b.Decide(raw, view, time.Now().Unix()); r != nil && r.Action != "allow" {
		return r
	}
	return nil
}

// 一条精确例外只放行该名称。每一跳都需单独判断，有屏蔽时以首个被屏蔽目标为准。
func (b *BlockIndex) DecideAliases(m *dns.Msg, view string, now int64) *BlockRule {
	return b.DecideAliasesFor(m, view, now, nil)
}

// 多跳临时例外分别约束 TTL，不能只使用用于命中统计的第一条规则。
func (b *BlockIndex) DecideAliasesFor(m *dns.Msg, view string, now int64, receipt *AccessReceipt) *BlockRule {
	var permitted *BlockRule
	if b == nil || m == nil || len(m.Question) != 1 {
		return nil
	}
	name := Name(m.Question[0].Name)
	for range 16 {
		next := ""
		for _, rr := range m.Answer {
			if alias, ok := rr.(*dns.CNAME); ok && Name(alias.Hdr.Name) == name {
				next = Name(alias.Target)
				break
			}
		}
		if next == "" || next == name {
			break
		}
		if hit := b.Decide(next, view, now); hit != nil {
			receipt.Limit(hit.ExpiresAt)
			hit.Matched = next
			if hit.Action != "allow" {
				return hit
			}
			if permitted == nil {
				permitted = hit
			}
		}
		name = next
	}
	return permitted
}

func (b *BlockIndex) MatchAliases(m *dns.Msg, view string) *BlockRule {
	if b == nil || m == nil {
		return nil
	}
	if hit := b.DecideAliases(m, view, time.Now().Unix()); hit != nil && hit.Action != "allow" {
		return hit
	}
	return nil
}

func BlockedReply(q *dns.Msg) *dns.Msg {
	return (&AccessReceipt{}).BlockedReply(q)
}

// 只调整本地合成的 SOA。权威区及上游 SOA 的字段不随临时规则改写。
func (r *AccessReceipt) BlockedReply(q *dns.Msg) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(q, dns.RcodeNameError)
	m.RecursionAvailable = true
	ttl := uint32(30)
	if r.HardUntil != 0 {
		ttl = uint32(min(int64(ttl), max(int64(0), r.HardUntil-time.Now().Unix())))
	}
	m.Ns = []dns.RR{&dns.SOA{
		Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: ttl},
		Ns:  "ns.invalid.", Mbox: "hostmaster.invalid.", Serial: 1, Refresh: 3600, Retry: 600, Expire: 86400, Minttl: ttl,
	}}
	return m
}

// NewBlockPolicy 不包含备注、归属等管理信息。保留过期规则使网关和后端按同一时刻判定。
func NewBlockPolicy(s State) BlockPolicy {
	var p BlockPolicy
	for _, b := range s.Blocks {
		if !b.Disabled {
			p.Rules = append(p.Rules, BlockRule{ID: b.ID, Name: b.Name, View: b.View, Action: b.Action, ExpiresAt: b.ExpiresAt, Generation: b.Generation})
		}
	}
	if len(p.Rules) > 0 {
		p.Views = ActiveViews(s.Views)
	}
	return p
}
