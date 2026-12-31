// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
)

type queryACL struct {
	revision uint64
	prefixes []netip.Prefix
}

type heartbeatACL struct {
	Digest   string   `json:"policy_digest,omitempty"`
	Revision *uint64  `json:"revision"`
	CIDRs    []string `json:"allowed_cidrs"`
}

func (h *heartbeatACL) parse() (*queryACL, error) {
	if h == nil || h.Revision == nil || h.CIDRs == nil {
		return nil, fmt.Errorf("心跳缺少 DNS 来源网段规则或版本")
	}
	acl := &queryACL{revision: *h.Revision, prefixes: make([]netip.Prefix, 0, len(h.CIDRs))}
	for _, cidr := range h.CIDRs {
		prefix, err := netip.ParsePrefix(cidr)
		if err != nil {
			return nil, fmt.Errorf("心跳包含无效的 DNS 来源网段: %w", err)
		}
		acl.prefixes = append(acl.prefixes, prefix.Masked())
	}
	slices.SortFunc(acl.prefixes, func(a, b netip.Prefix) int {
		if order := a.Addr().Compare(b.Addr()); order != 0 {
			return order
		}
		return cmp.Compare(a.Bits(), b.Bits())
	})
	acl.prefixes = slices.Compact(acl.prefixes)
	return acl, nil
}

func (a *queryACL) allows(source netip.Addr) bool {
	if a == nil || !source.IsValid() {
		return false
	}
	if len(a.prefixes) == 0 {
		return true
	}
	for _, prefix := range a.prefixes {
		if prefix.Contains(source) {
			return true
		}
	}
	return false
}

// installACL 由心跳在持有写锁时调用。较新的规则同时保护同一集群其他节点的缓存。
func (g *Gateway) installACL(cluster string, reported *queryACL) (*queryACL, error) {
	effective := reported
	for _, member := range g.health {
		if member.Cluster != cluster || member.acl == nil {
			continue
		}
		if member.acl.revision > effective.revision {
			effective = member.acl
		} else if member.acl.revision == reported.revision && !slices.Equal(member.acl.prefixes, reported.prefixes) {
			return nil, fmt.Errorf("同一集群的 DNS 来源规则版本相同但内容不同")
		}
	}
	for i := range g.health {
		if g.health[i].Cluster == cluster {
			g.health[i].acl = effective
		}
	}
	return effective, nil
}
