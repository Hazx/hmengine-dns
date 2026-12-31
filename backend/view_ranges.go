// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
)

type viewRange struct {
	Start   string `json:"start"`
	End     string `json:"end"`
	Count   uint64 `json:"count,omitempty"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Allowed bool   `json:"allowed"`
}
type viewNetwork struct {
	CIDR   string      `json:"cidr"`
	Start  string      `json:"start"`
	End    string      `json:"end"`
	Count  uint64      `json:"count,omitempty"`
	Status string      `json:"status"`
	Ranges []viewRange `json:"ranges,omitempty"`
}
type viewIssue struct {
	Level  string `json:"level"`
	Kind   string `json:"kind"`
	View   string `json:"view"`
	CIDR   string `json:"cidr,omitempty"`
	Text   string `json:"text"`
	Target string `json:"target,omitempty"`
}
type segment struct {
	first, last   netip.Addr
	before, after string
	allowed       bool
}

func endIP(p netip.Prefix) netip.Addr {
	val := p.Addr().As16()
	for bit := 0; bit < p.Addr().BitLen()-p.Bits(); bit++ {
		val[15-bit/8] |= 1 << uint(bit%8)
	}
	if p.Addr().Is4() {
		return netip.AddrFrom4([4]byte(val[12:]))
	}
	return netip.AddrFrom16(val)
}
func ipv4Count(lo, hi netip.Addr) uint64 {
	if !lo.Is4() {
		return 0
	}
	number := func(ip netip.Addr) uint64 {
		b := ip.As4()
		return uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])
	}
	return number(hi) - number(lo) + 1
}
func (s segment) row() viewRange {
	return viewRange{s.first.String(), s.last.String(), ipv4Count(s.first, s.last), s.before, s.after, s.allowed}
}

// 仅用视图及来源策略的起止边界切分地址空间，不枚举客户端地址。IPv6 同样精确处理。
func viewSegments(old, next model.State) []segment {
	prev, _ := model.CompileViews(model.ActiveViews(old.Views))
	curr, _ := model.CompileViews(model.ActiveViews(next.Views))
	allowed, _ := next.AccessSnapshot().Compile()
	now := time.Now().Unix()
	var accessNets []string
	for _, p := range next.Sources() {
		if p.Active(now) {
			accessNets = append(accessNets, p.CIDR)
		}
	}
	var cuts []netip.Addr
	for _, views := range [][]model.View{old.Views, next.Views, {{CIDRs: accessNets}}} {
		for _, v := range views {
			for _, raw := range v.CIDRs {
				p, e := netip.ParsePrefix(raw)
				if e != nil {
					continue
				}
				p = p.Masked()
				cuts = append(cuts, p.Addr())
				if after := endIP(p).Next(); after.IsValid() {
					cuts = append(cuts, after)
				}
			}
		}
	}
	slices.SortFunc(cuts, netip.Addr.Compare)
	cuts = slices.Compact(cuts)
	var result []segment
	for j, lo := range cuts {
		hi := endIP(netip.PrefixFrom(lo, 0))
		if j+1 < len(cuts) && cuts[j+1].BitLen() == lo.BitLen() {
			hi = cuts[j+1].Prev()
		}
		ok, _ := allowed.Source(lo, now)
		part := segment{lo, hi, prev.Match(lo), curr.Match(lo), ok}
		if len(result) > 0 {
			last := &result[len(result)-1]
			if last.last.Next() == lo && last.allowed == part.allowed && last.before == part.before && last.after == part.after {
				last.last = hi
				continue
			}
		}
		result = append(result, part)
	}
	return result
}

func viewNetworks(s model.State, pieces []segment, detail string) (map[string][]viewNetwork, []viewIssue) {
	networks := map[string][]viewNetwork{}
	issues := []viewIssue{}
	identical := map[netip.Prefix]string{}
	names := map[string]string{}
	for _, v := range s.Views {
		warn := func(level, kind, cidr, text string) {
			issues = append(issues, viewIssue{level, kind, v.Name, cidr, text, ""})
		}
		short := strings.TrimSpace(v.Name)
		if _, err := model.ViewName(v.Name); err != nil || short != v.Name {
			warn("error", "名称异常", "", "请核对保留名称、空白或特殊字符")
		}
		k := strings.ToLower(short)
		if prev, ok := names[k]; ok {
			warn("error", "名称重复", "", "与「"+prev+"」易混淆")
		}
		names[k] = v.Name
		if len(v.CIDRs) == 0 && !v.Disabled {
			warn("error", "来源为空", "", "启用时需要有效来源网段")
		}
		own := map[netip.Prefix]bool{}
		for _, raw := range v.CIDRs {
			if p, e := netip.ParsePrefix(raw); e == nil {
				own[p.Masked()] = true
			}
		}
		total, reachable, active := 0, 0, 0
		for _, raw := range v.CIDRs {
			p, e := netip.ParsePrefix(raw)
			if e != nil || p.Addr().Is4In6() {
				warn("error", "无效网段", raw, "请改用标准 IPv4 或 IPv6 网段")
				continue
			}
			if p != p.Masked() {
				warn("warn", "网络地址", raw, "实际范围为 "+p.Masked().String())
			}
			p = p.Masked()
			if prior, ok := identical[p]; ok {
				warn("error", "重复网段", raw, "与「"+prior+"」的网段重复")
			} else {
				identical[p] = v.Name
			}
			for j := p.Bits() - 1; j >= 0; j-- {
				larger := netip.PrefixFrom(p.Addr(), j).Masked()
				if own[larger] {
					warn("warn", "冗余子网", raw, "本视图已有 "+larger.String())
					break
				}
			}
			if p.Bits() == 0 {
				warn("high", "全网段", raw, "会接管本地址族中尚未分配的全部允许来源")
			}
			lo, hi := p.Addr(), endIP(p)
			row := viewNetwork{CIDR: raw, Start: lo.String(), End: hi.String(), Count: ipv4Count(lo, hi)}
			winning, shadow, denied := false, false, false
			var other []string
			start, _ := slices.BinarySearchFunc(pieces, lo, func(x segment, a netip.Addr) int { return x.last.Compare(a) })
			for i := start; i < len(pieces) && pieces[i].first.Compare(hi) <= 0; i++ {
				part := pieces[i]
				if !part.allowed {
					denied = true
				} else if part.after == v.Name {
					winning = true
				} else {
					shadow = true
					if len(other) < 6 && !slices.Contains(other, part.after) {
						other = append(other, part.after)
					}
				}
				if detail == v.Name {
					if part.first.Compare(lo) < 0 {
						part.first = lo
					}
					if hi.Compare(part.last) < 0 {
						part.last = hi
					}
					row.Ranges = append(row.Ranges, part.row())
				}
			}
			total++
			if winning || shadow {
				reachable++
			}
			if winning {
				active++
			}
			switch {
			case v.Disabled:
				row.Status = "停用"
			case !winning && !shadow:
				row.Status = "来源受限"
				warn("warn", "来源受限", raw, "与允许查询的来源网段没有交集")
			case !winning:
				row.Status = "完全遮挡"
				warn("high", "完全遮挡", raw, "允许范围已被前序视图覆盖："+strings.Join(other, "、"))
			case shadow:
				row.Status = "部分遮挡"
				warn("warn", "部分遮挡", raw, "部分客户端优先匹配 "+strings.Join(other, "、"))
			case denied:
				row.Status = "部分允许"
			default:
				row.Status = "生效"
			}
			if !v.Disabled && denied && (winning || shadow) {
				warn("warn", "部分来源受限", raw, "部分地址不在允许查询的来源网段内")
			}
			networks[v.Name] = append(networks[v.Name], row)
		}
		if total > 0 && reachable > 0 && active == 0 && !v.Disabled {
			warn("high", "视图不可达", "", "全部允许网段均被在先的视图覆盖")
		}
	}
	return networks, issues
}

// 包含关系形成顺序约束。使用稳定拓扑排序；环意味着需要先拆分交叉的多网段视图。
func suggestedViews(views []model.View) ([]string, error) {
	owners := map[netip.Prefix]int{}
	for i, v := range views {
		if !v.Disabled {
			for _, raw := range v.CIDRs {
				p, e := netip.ParsePrefix(raw)
				if e != nil {
					return nil, e
				}
				p = p.Masked()
				if j, found := owners[p]; found && j != i {
					return nil, fmt.Errorf("%s 同时属于多个视图，请先处理重复网段", p)
				}
				owners[p] = i
			}
		}
	}
	edges := make([]map[int]bool, len(views))
	indegree := make([]int, len(views))
	for p, i := range owners {
		for j := p.Bits() - 1; j >= 0; j-- {
			larger, ok := owners[netip.PrefixFrom(p.Addr(), j).Masked()]
			if !ok || larger == i {
				continue
			}
			if edges[i] == nil {
				edges[i] = map[int]bool{}
			}
			if !edges[i][larger] {
				indegree[larger]++
				edges[i][larger] = true
			}
		}
	}
	order := []string{}
	for len(order) < len(views) {
		i := slices.Index(indegree, 0)
		if i < 0 {
			return nil, fmt.Errorf("多个视图的网段互相包含，单靠排序无法解决，请先拆分或调整网段")
		}
		order = append(order, model.ViewKey(views[i]))
		indegree[i] = -1
		for j := range edges[i] {
			indegree[j]--
		}
	}
	return order, nil
}

// 诊断只预填确实会命中该视图的来源。范围被遮挡或被来源规则拒绝时不伪造样例。
func sampleSources(segments []segment) map[string]string {
	out := map[string]string{}
	for _, part := range segments {
		if !part.allowed || part.after == "" || out[part.after] != "" {
			continue
		}
		ip := part.first
		if ip != part.last {
			ip = ip.Next()
		}
		if ip.IsValid() && !ip.IsUnspecified() && !ip.IsMulticast() {
			out[part.after] = ip.String()
		}
	}
	return out
}
