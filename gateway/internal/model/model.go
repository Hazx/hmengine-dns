// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"net/netip"
	"strings"

	"github.com/miekg/dns"
)

type View struct {
	Name  string   `json:"name"`
	CIDRs []string `json:"cidrs"`
}

func Name(s string) string { return strings.ToLower(dns.Fqdn(strings.TrimSpace(s))) }
func Under(name, zone string) bool {
	return name == zone || strings.HasSuffix(name, "."+zone) || zone == "."
}
func Allowed(cidrs []string, ip netip.Addr) bool {
	if len(cidrs) == 0 {
		return true
	}
	for _, c := range cidrs {
		p, e := netip.ParsePrefix(c)
		if e == nil && p.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}
