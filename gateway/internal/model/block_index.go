// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"strings"

	"github.com/miekg/dns"
)

// 下发给网关的快照只含解析必需字段。
type BlockRule struct {
	Name string `json:"name"`
	View string `json:"view,omitempty"`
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
type blockView struct {
	prefix netip.Prefix
	name   string
}
type BlockIndex struct {
	bySuffix map[blockKey]BlockRule
	views    []blockView
}

func (p BlockPolicy) Compile() (*BlockIndex, error) {
	if len(p.Rules) == 0 {
		return nil, nil
	}
	index := &BlockIndex{bySuffix: make(map[blockKey]BlockRule, len(p.Rules))}
	for _, v := range p.Views {
		for _, cidr := range v.CIDRs {
			prefix, err := netip.ParsePrefix(cidr)
			if err != nil {
				return nil, err
			}
			index.views = append(index.views, blockView{prefix, v.Name})
		}
	}
	for _, r := range p.Rules {
		key := blockKey{view: r.View, suffix: r.Name}
		if strings.HasPrefix(r.Name, "**.") {
			key.kind = 2
			key.suffix = r.Name[3:]
		} else if strings.HasPrefix(r.Name, "*.") {
			key.kind = 1
			key.suffix = r.Name[2:]
		}
		index.bySuffix[key] = r
	}
	return index, nil
}
func (b *BlockIndex) View(ip netip.Addr) string {
	if b != nil {
		for _, v := range b.views {
			if v.prefix.Contains(ip.Unmap()) {
				return v.name
			}
		}
	}
	return ""
}

// 同层先查指定视图再查默认视图。逐级取父域名，查询开销仅随标签层数增长。
func (b *BlockIndex) Match(raw, view string) *BlockRule {
	if b == nil {
		return nil
	}
	name := Name(raw)
	for suffix := name; suffix != "."; {
		kind := byte(0)
		if suffix != name {
			kind = 1
		}
		for _, scope := range [2]string{view, ""} {
			if r, ok := b.bySuffix[blockKey{scope, suffix, kind}]; ok {
				return &r
			}
			if r, ok := b.bySuffix[blockKey{scope, suffix, 2}]; ok {
				return &r
			}
			if scope == "" {
				break
			}
		}
		n, end := dns.NextLabel(suffix, 0)
		if end || n <= 0 || n >= len(suffix) {
			break
		}
		suffix = suffix[n:]
	}
	return nil
}
func (b *BlockIndex) MatchAliases(m *dns.Msg, view string) *BlockRule {
	if b != nil && m != nil {
		for _, rr := range m.Answer {
			if alias, ok := rr.(*dns.CNAME); ok {
				if hit := b.Match(alias.Target, view); hit != nil {
					return hit
				}
			}
		}
	}
	return nil
}

func BlockedReply(q *dns.Msg) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(q, dns.RcodeNameError)
	m.RecursionAvailable = true
	m.Ns = []dns.RR{&dns.SOA{
		Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 30},
		Ns:  "ns.invalid.", Mbox: "hostmaster.invalid.", Serial: 1, Refresh: 3600, Retry: 600, Expire: 86400, Minttl: 30,
	}}
	return m
}
