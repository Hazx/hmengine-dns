// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/miekg/dns"
)

func (s State) SourceAction() string {
	if s.SourceDefault != "" {
		return s.SourceDefault
	}
	if len(s.AllowedCIDRs) > 0 {
		return "refuse"
	}
	return "allow"
}
func (s State) Sources() []Policy {
	if s.SourceDefault != "" {
		return AccessIDs(s.SourceRules)
	}
	var rows []Policy
	seen := map[string]bool{}
	for _, raw := range s.AllowedCIDRs {
		p, e := netip.ParsePrefix(raw)
		if e == nil {
			raw = p.Masked().String()
		}
		if seen[raw] {
			continue
		}
		seen[raw] = true
		rows = append(rows, Policy{CIDR: raw, Match: "source", Action: "allow"})
	}
	return AccessIDs(rows)
}
func AccessIDs(rules []Policy) []Policy {
	out := slices.Clone(rules)
	occurrences := map[[3]string]int{}
	for i, p := range out {
		if p.ID != "" {
			continue
		}
		k := [3]string{p.CIDR, p.Suffix, p.View}
		occurrences[k]++
		out[i].ID = "policy-" + Hash([]any{k, occurrences[k]})[:24]
		if p.CIDR == "" {
			out[i].Legacy = true
		}
	}
	return out
}
func (s State) AccessSnapshot() AccessSnapshot {
	snapshot := AccessSnapshot{Schema: 1, Default: s.SourceAction(), Views: ActiveViews(s.Views)}
	for _, p := range s.Sources() {
		if !p.Disabled {
			snapshot.Sources = append(snapshot.Sources, p.Wire())
		}
	}
	for _, p := range AccessIDs(s.Policies) {
		if !p.Disabled {
			snapshot.Rules = append(snapshot.Rules, p.Wire())
		}
	}
	return snapshot
}
func (s *State) clearAccessMetadata() {
	clean := func(list []Policy) []Policy {
		result := slices.Clone(list)
		for i, p := range result {
			p = p.Wire()
			p.ID = ""
			p.Generation = 0
			if p.Legacy && p.Match == "" {
				p.Legacy = false
			}
			result[i] = p
		}
		return result
	}
	s.Policies = clean(s.Policies)
	s.SourceRules = clean(s.SourceRules)
	// 仅补充旧允许列表的管理字段时维持原解析摘要。
	if s.SourceDefault != "" {
		legacy := s.SourceDefault == "allow" && len(s.SourceRules) == 0 || s.SourceDefault == "refuse" && len(s.SourceRules) > 0
		var cidrs []string
		for _, p := range s.SourceRules {
			if p.Disabled || p.Action != "allow" || p.ExpiresAt != 0 {
				legacy = false
				break
			}
			cidrs = append(cidrs, p.CIDR)
		}
		if legacy {
			s.AllowedCIDRs = cidrs
			s.SourceDefault = ""
			s.SourceRules = nil
		}
	}
}

func (p *Policy) NormalizeAccess(source bool) ([]string, error) {
	var notes []string
	if len(p.Owner) > 4096 || len(p.Project) > 4096 || len(p.Remark) > 4096 || p.ExpiresAt < 0 || p.ExpiresAt > 253402300799 {
		return nil, errors.New("管理字段过长或到期时间无效")
	}
	if source {
		if p.Action != "allow" && p.Action != "refuse" {
			return nil, errors.New("来源动作仅支持允许或拒绝")
		}
		prefix, e := ViewPrefix(p.CIDR)
		if e != nil {
			return nil, e
		}
		if prefix != prefix.Masked() {
			notes = append(notes, "网段 "+p.CIDR+" 实际覆盖 "+prefix.Masked().String()+"，请确认范围")
		}
		p.CIDR = prefix.Masked().String()
		p.Match = "source"
		p.Suffix = ""
		p.View = ""
		p.Value = ""
		p.Addresses = nil
		p.Other = ""
		p.Types = nil
		p.TTL = nil
		p.Legacy = false
		return notes, nil
	}
	p.CIDR = ""
	if p.Match == "default" {
		if p.Action != "allow" && p.Action != "refuse" && p.Action != "nxdomain" {
			return nil, errors.New("域名默认策略仅支持允许、拒绝或不存在")
		}
		p.Suffix = "."
		p.Types = nil
		p.ExpiresAt = 0
		p.Disabled = false
	} else {
		s := strings.TrimSpace(p.Suffix)
		if strings.HasPrefix(s, "**.") {
			p.Match = "suffix"
			s = s[3:]
		} else if strings.HasPrefix(s, "*.") {
			p.Match = "sub"
			s = s[2:]
		}
		if p.Match == "" {
			p.Match = "suffix"
		}
		if !slices.Contains([]string{"suffix", "exact", "sub"}, p.Match) {
			return nil, errors.New("域名匹配方式无效")
		}
		name, err := RoutingSuffix(s)
		if err != nil || name == "." {
			return nil, errors.New("请填写有效域名，全局动作请在默认策略中设置")
		}
		p.Suffix = name
	}
	p.Types = slices.Clone(p.Types)
	for j, typ := range p.Types {
		typ = strings.ToUpper(strings.TrimSpace(typ))
		if !supportedType(typ) {
			return nil, fmt.Errorf("不支持的记录类型 %s", typ)
		}
		p.Types[j] = typ
	}
	slices.Sort(p.Types)
	p.Types = slices.Compact(p.Types)
	if len(p.Types) > 0 && p.Action == "nxdomain" {
		return nil, errors.New("NXDOMAIN 表示整个名称不存在，指定类型时请选择返回空答案")
	}
	if p.TTL != nil && *p.TTL > 86400 {
		return nil, errors.New("响应 TTL 须为 0 至 86400 秒")
	}
	switch p.Action {
	case "address":
		addresses := p.IPs()
		if len(addresses) == 0 || len(addresses) > 32 {
			return nil, errors.New("请填写 1 至 32 个返回地址")
		}
		p.Addresses = nil
		for i, raw := range addresses {
			ip, e := netip.ParseAddr(strings.TrimSpace(raw))
			if e != nil || ip.Zone() != "" || ip.IsMulticast() {
				return nil, fmt.Errorf("第 %d 个返回地址无效", i+1)
			}
			v := ip.Unmap().String()
			if !slices.Contains(p.Addresses, v) {
				p.Addresses = append(p.Addresses, v)
			}
		}
		p.Value = ""
		if p.Other == "" {
			p.Other = "nodata"
		}
		if !slices.Contains([]string{"allow", "nodata", "refuse"}, p.Other) {
			return nil, errors.New("其他类型处理方式无效")
		}
		if len(p.Types) > 0 && !slices.ContainsFunc(p.Types, func(t string) bool { return p.Effect(dns.StringToType[t]) == "address" }) {
			return nil, errors.New("所选类型与返回地址的地址族不匹配")
		}
	case "forward":
		if p.Value == "" {
			return nil, errors.New("请选择上游组")
		}
	case "allow", "refuse", "nxdomain", "nodata":
		p.Value = ""
	default:
		return nil, errors.New("策略动作无效")
	}
	if p.Action != "address" {
		p.Addresses = nil
		p.Other = ""
	}
	if p.Action != "address" && p.Action != "nodata" && p.Action != "nxdomain" {
		p.TTL = nil
	}
	return notes, nil
}

func (s State) validateAccess(views map[string]bool) error {
	if s.SourceDefault != "" && s.SourceDefault != "allow" && s.SourceDefault != "refuse" {
		return errors.New("来源默认策略无效")
	}
	if s.SourceDefault == "" && len(s.SourceRules) > 0 || s.SourceDefault != "" && len(s.AllowedCIDRs) > 0 {
		return errors.New("来源控制存在两套不相容的配置")
	}
	ids := map[string]bool{}
	keys := map[[4]string]bool{}
	groups := map[string]Group{}
	for _, g := range s.Groups {
		groups[g.Name] = g
	}
	for _, rules := range [][]Policy{s.SourceRules, s.Policies} {
		for i := range rules {
			p := &rules[i]
			src := p.CIDR != ""
			if !src && strings.TrimSpace(p.Suffix) == "" {
				return errors.New("策略域名不能为空")
			}
			if !src {
				p.Suffix = Name(p.Suffix)
			}
			if p.ID != "" {
				if p.Legacy && (src || p.Match != "" || len(p.Addresses) != 0 || len(p.Types) != 0 || p.Other != "" || p.TTL != nil) {
					return errors.New("旧域名策略不能携带新版匹配参数")
				}
				if ids[p.ID] || p.ID == "source-default" || strings.HasPrefix(p.ID, "@") || strings.ContainsAny(p.ID, "\r\n\x00") || len(p.ID) > 128 || p.CreatedAt < 0 || p.UpdatedAt < 0 || len(p.Owner) > 4096 || len(p.Project) > 4096 || len(p.Remark) > 4096 || p.ExpiresAt < 0 || p.ExpiresAt > 253402300799 {
					return errors.New("访问策略 ID 重复或字段无效")
				}
				ids[p.ID] = true
				if !p.Legacy {
					copy := *p
					if _, err := copy.NormalizeAccess(src); err != nil {
						return err
					}
					if Hash(copy) != Hash(*p) {
						return errors.New("策略格式未规范化，请重新预览")
					}
				}
			} else if src || p.Legacy || p.TTL != nil || p.Other != "" || p.Match != "" || len(p.Types) > 0 || len(p.Addresses) > 0 || p.Disabled || p.ExpiresAt != 0 {
				return errors.New("新版策略需要独立标识")
			}
			if !src && (!ValidName(p.Suffix) || !views[p.View]) {
				return errors.New("策略域名或视图无效")
			}
			if p.ID == "" || p.Legacy && p.Match == "" {
				switch p.Action {
				case "allow", "refuse", "nxdomain":
				case "address":
					if _, e := netip.ParseAddr(p.Value); e != nil {
						return e
					}
				default:
					return errors.New("旧策略动作无效")
				}
			}
			if p.Action == "forward" {
				g, ok := groups[p.Value]
				if !ok || g.Disabled && !p.Disabled {
					return fmt.Errorf("策略 %s 引用的上游组不存在或已停用", p.Suffix)
				}
			}
			if p.ID != "" && !p.Legacy {
				types := p.Types
				if len(types) == 0 {
					types = []string{"*"}
				}
				for _, typ := range types {
					key := [4]string{p.CIDR + p.Suffix, p.Mode(), p.View, typ}
					if keys[key] {
						return fmt.Errorf("同一范围存在重复策略：%s · %s", p.Label(), typ)
					}
					keys[key] = true
				}
			}
		}
	}
	for _, r := range s.SourceRules {
		if r.CIDR == "" {
			return errors.New("来源规则缺少网段")
		}
	}
	for _, r := range s.Policies {
		if r.CIDR != "" {
			return errors.New("域名策略不能携带来源网段")
		}
	}
	return nil
}
