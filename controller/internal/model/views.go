// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"unicode"
)

func ViewKey(v View) string {
	if v.ID != "" {
		return v.ID
	}
	if v.Name == "" {
		return ""
	}
	return "v-" + Hash(v.Name)[:24]
}
func (s State) ViewID(name string) string {
	for _, v := range s.Views {
		if v.Name == name {
			return ViewKey(v)
		}
	}
	return ""
}

// 旧快照只含 name 和 cidrs，字段顺序也参与网关的版本核验。
func ActiveViews(views []View) []View {
	if views == nil {
		return nil
	}
	out := make([]View, 0, len(views))
	for _, v := range views {
		if !v.Disabled {
			out = append(out, View{Name: v.Name, CIDRs: v.CIDRs})
		}
	}
	return out
}

type ViewSnapshot struct {
	View
	Priority int `json:"priority"`
}

func ViewSnapshots(views []View) []ViewSnapshot {
	out := make([]ViewSnapshot, 0, len(views))
	for i, v := range views {
		v.ID = ViewKey(v)
		out = append(out, ViewSnapshot{v, i + 1})
	}
	return out
}
func ViewName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	switch strings.ToLower(name) {
	case "", "默认", "全部", "所有视图", "默认视图", "全部视图", "default", "@default", "@deleted":
		return "", errors.New("视图名称为空或与系统保留名称冲突")
	}
	if len(name) > 128 || strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return "", errors.New("名称不能超过 128 字节，不能含斜杠、控制字符或不可见格式字符")
	}
	return name, nil
}
func ViewPrefix(raw string) (netip.Prefix, error) {
	input := strings.TrimSpace(raw)
	if ip, e := netip.ParseAddr(input); e == nil && ip.Zone() == "" {
		ip = ip.Unmap()
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	p, err := netip.ParsePrefix(input)
	if err != nil || p.Addr().Is4In6() {
		return netip.Prefix{}, errors.New("请填写有效的 IPv4、IPv6 或 CIDR 网段，映射地址段请改用 IPv4")
	}
	return p, nil
}
func NormalizeView(v *View) ([]string, error) {
	name, err := ViewName(v.Name)
	if err != nil {
		return nil, err
	}
	v.Name = name
	if !v.Disabled && len(v.CIDRs) == 0 {
		return nil, errors.New("启用视图至少需要一个来源网段")
	}
	if len(v.Owner) > 4096 || len(v.Project) > 4096 || len(v.Remark) > 4096 {
		return nil, errors.New("负责人、项目或备注超过 4096 字节")
	}
	seen := map[netip.Prefix]int{}
	notes := []string{}
	v.CIDRs = slices.Clone(v.CIDRs)
	for i, s := range v.CIDRs {
		p, e := ViewPrefix(s)
		if e != nil {
			return nil, fmt.Errorf("视图 %s 第 %d 行：%w", name, i+1, e)
		}
		if p != p.Masked() {
			notes = append(notes, fmt.Sprintf("%s · 第 %d 行 %s 实际覆盖 %s，请确认范围", name, i+1, s, p.Masked()))
		}
		p = p.Masked()
		if first := seen[p]; first != 0 {
			return nil, fmt.Errorf("%s 第 %d 行与第 %d 行网段重复", name, i+1, first)
		}
		seen[p] = i + 1
		v.CIDRs[i] = p.String()
	}
	return notes, nil
}
