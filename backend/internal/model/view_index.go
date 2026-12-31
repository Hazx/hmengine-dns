// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"net/netip"
	"slices"
)

// 同一地址族只检查实际出现过的前缀长度；不同长度命中时仍由配置位置决定优先级。
type viewHit struct {
	name  string
	order int
}
type ViewIndex struct {
	byPrefix map[netip.Prefix]viewHit
	v4, v6   []int
}

func CompileViews(views []View) (*ViewIndex, error) {
	idx := &ViewIndex{byPrefix: make(map[netip.Prefix]viewHit)}
	for position, v := range views {
		for _, raw := range v.CIDRs {
			p, err := netip.ParsePrefix(raw)
			if err != nil {
				return nil, err
			}
			p = p.Masked()
			if _, exists := idx.byPrefix[p]; exists {
				continue
			}
			idx.byPrefix[p] = viewHit{v.Name, position}
			sizes := &idx.v6
			if p.Addr().Is4() {
				sizes = &idx.v4
			}
			if !slices.Contains(*sizes, p.Bits()) {
				*sizes = append(*sizes, p.Bits())
			}
		}
	}
	return idx, nil
}

func (idx *ViewIndex) Match(ip netip.Addr) string {
	if idx == nil || !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap()
	sizes := idx.v6
	if ip.Is4() {
		sizes = idx.v4
	}
	var best viewHit
	for _, bits := range sizes {
		prefix := netip.PrefixFrom(ip, bits).Masked()
		if v, ok := idx.byPrefix[prefix]; ok && (best.name == "" || v.order < best.order) {
			best = v
			if best.order == 0 {
				break
			}
		}
	}
	return best.name
}
