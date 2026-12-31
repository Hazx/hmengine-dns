// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"hmengine-dns/backend/internal/model"
)

// 与同值合并使用同一 DNS 规范化规则。同一地址的不同 IPv6 写法也能精确匹配。
func commonReplacement(q commonRequest) (func(string) (string, bool), error) {
	invalid := errors.New("请填写与记录类型相符的完整原值和新值")
	if strings.TrimSpace(q.From) == "" || strings.TrimSpace(q.To) == "" || strings.ContainsAny(q.From+q.To, "\r\n") {
		return nil, invalid
	}
	if !q.Subnet {
		src := model.CommonValueKey(model.CommonRecord{Type: q.Type, Value: q.From})
		dst := model.CommonValueKey(model.CommonRecord{Type: q.Type, Value: q.To})
		if src == "" || dst == "" {
			return nil, invalid
		}
		if src == dst {
			return nil, errors.New("原值和新值的解析结果相同")
		}
		return func(value string) (string, bool) {
			return q.To, model.CommonValueKey(model.CommonRecord{Type: q.Type, Value: value}) == src
		}, nil
	}
	a, ea := netip.ParsePrefix(strings.TrimSpace(q.From))
	b, eb := netip.ParsePrefix(strings.TrimSpace(q.To))
	if ea != nil || eb != nil || a.Bits() != b.Bits() || a.Addr().BitLen() != b.Addr().BitLen() ||
		!(q.Type == "A" && a.Addr().Is4() || q.Type == "AAAA" && a.Addr().Is6()) {
		return nil, errors.New("网段迁移仅支持 A 或 AAAA 记录，两端必须为相同地址族、相同前缀长度的 CIDR 网段")
	}
	if a.Masked() != a || b.Masked() != b {
		return nil, errors.New("请输入网络地址，主机位必须为 0")
	}
	if a == b {
		return nil, errors.New("原网段与目标网段不能相同")
	}
	// As16 在 IPv4 的高 96 位填入 IPv4 映射前缀，两个网络相同，只需替换差异位。
	from, to := a.Addr().As16(), b.Addr().As16()
	return func(value string) (string, bool) {
		ip, e := netip.ParseAddr(strings.TrimSpace(value))
		if e != nil || !a.Contains(ip) {
			return "", false
		}
		addr := ip.As16()
		for i := range addr {
			addr[i] ^= from[i] ^ to[i]
		}
		next := netip.AddrFrom16(addr)
		if ip.Is4() {
			next = next.Unmap()
		}
		return next.String(), true
	}, nil
}

func replaceCommon(s *model.State, q commonRequest, p *commonPreview, positions map[string]int) error {
	ids := recordSelection(q.IDs)
	if q.All && len(q.IDs) != 0 || !q.All && (len(ids) == 0 || len(ids) != len(q.IDs) || ids[""]) {
		return errors.New("请明确选择替换范围")
	}
	for id := range ids {
		if _, ok := positions[id]; !ok {
			return errors.New("所选常用记录已不存在，请重新选择")
		}
	}
	replace, err := commonReplacement(q)
	if err != nil {
		return err
	}
	for i := range s.CommonRecords {
		c := &s.CommonRecords[i]
		if c.Type != q.Type || !q.All && !ids[c.ID] {
			continue
		}
		if value, ok := replace(c.Value); ok {
			c.Value = value
		}
	}
	p.Hold = true
	return nil
}

func commonKeyCache() func(string, string) string {
	keys := map[[2]string]string{}
	return func(kind, value string) string {
		k := [2]string{kind, value}
		if key, ok := keys[k]; ok {
			return key
		}
		key := model.CommonValueKey(model.CommonRecord{Type: kind, Value: value})
		keys[k] = key
		return key
	}
}

// 在 Normalize 展开关联前按候选值检查。一次列全冲突，且停用名单必须与提交时的冲突完全一致。
func commonConflicts(old, next model.State, q commonRequest, p *commonPreview, now int64) error {
	// 第一次仅找出可能出现新重复值的记录集。改备注等操作不需要重新解析所有 RR。
	candidates := make(map[string]*model.CommonRecord, len(next.CommonRecords))
	for i := range next.CommonRecords {
		c := &next.CommonRecords[i]
		candidates[c.ID] = c
	}
	type rrset struct{ name, view, kind string }
	type collision struct {
		index []int
		live  int
	}
	type setKey struct {
		set   rrset
		value string
	}
	groups := map[setKey]*collision{}
	relevant := map[rrset]bool{}
	key := commonKeyCache()
	touched := map[int]string{}
	for i, v := range next.Records {
		if v.Disabled || v.CommonRecordID == "" {
			continue
		}
		c := candidates[v.CommonRecordID]
		if c == nil || !strings.EqualFold(c.Type, v.Type) {
			continue
		}
		if old.Records[i].Value == c.Value && old.Records[i].CommonRecordID == v.CommonRecordID {
			continue
		}
		normalized := key(v.Type, c.Value)
		if normalized == "" {
			continue
		}
		set := rrset{v.Name, v.View, v.Type}
		relevant[set] = true
		groups[setKey{set, normalized}] = &collision{}
		touched[i] = normalized
	}
	if len(touched) == 0 {
		if len(q.DisableExpired) > 0 {
			return errors.New("没有需要停用的过期冲突记录")
		}
		return nil
	}
	for i, v := range next.Records {
		set := rrset{v.Name, v.View, v.Type}
		if v.Disabled || !relevant[set] {
			continue
		}
		norm := touched[i]
		if norm == "" {
			norm = key(v.Type, v.Value)
		}
		g := groups[setKey{set, norm}]
		if g == nil {
			continue
		}
		g.index = append(g.index, i)
		if v.ExpiresAt == 0 || v.ExpiresAt > now {
			g.live++
		}
	}
	live, expired := map[string]bool{}, map[string]bool{}
	for _, g := range groups {
		if len(g.index) < 2 {
			continue
		}
		// 全组均过期时保留一项，优先保留本次改值的关联记录。
		keep := -1
		if g.live == 0 {
			for _, i := range g.index {
				if touched[i] != "" {
					keep = i
					break
				}
			}
		}
		for _, i := range g.index {
			r := next.Records[i]
			if r.ExpiresAt > 0 && r.ExpiresAt <= now {
				if i != keep {
					expired[r.ID] = true
				}
			} else if g.live > 1 {
				live[r.ID] = true
			}
		}
	}
	for _, r := range old.Records {
		if live[r.ID] {
			p.Conflicts = append(p.Conflicts, r)
		}
		if expired[r.ID] {
			p.ExpiredConflicts = append(p.ExpiredConflicts, r)
		}
	}
	if len(live) > 0 {
		p.Blocked = true
		msg := fmt.Sprintf("变更后有 %d 条有效域名记录的解析值重复，请先处理有效冲突。", len(live))
		p.Warnings = append(p.Warnings, msg)
		return errors.New(msg)
	}
	if len(q.DisableExpired) == 0 {
		if len(expired) > 0 {
			p.Blocked = true
			p.Warnings = append(p.Warnings, fmt.Sprintf("有 %d 条已到期记录与新值冲突，请先续期处理或确认同时停用。", len(expired)))
		}
		return nil
	}
	selected := recordSelection(q.DisableExpired)
	if len(expired) != len(selected) || len(q.DisableExpired) != len(selected) {
		return errors.New("过期冲突范围已变化，请重新核对")
	}
	for id := range selected {
		if !expired[id] {
			return errors.New("只能停用本次发生冲突的已到期记录")
		}
	}
	for i := range next.Records {
		if selected[next.Records[i].ID] {
			next.Records[i].Disabled = true
		}
	}
	p.Hold = true
	p.DisabledExpired = p.ExpiredConflicts
	p.ExpiredConflicts = nil
	p.Warnings = append(p.Warnings, fmt.Sprintf("将同时停用 %d 条发生冲突的已到期记录。", len(expired)))
	return nil
}
