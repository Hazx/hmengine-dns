// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// nil 代表旧版状态，保留原始序列化形式，避免改变存量备份及主备复制摘要。
type BootstrapList []string

func DefaultBootstrap() BootstrapList {
	return BootstrapList{"udp://223.5.5.5:53", "udp://119.29.29.29:53"}
}

func (s State) EffectiveBootstrap() BootstrapList {
	if s.BootstrapDNS == nil {
		return DefaultBootstrap()
	}
	return s.BootstrapDNS
}

func (b *BootstrapList) UnmarshalJSON(raw []byte) error {
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	if len(list) == 0 {
		return errors.New("引导 DNS 不能为空")
	}
	*b = list
	return nil
}

func (s *State) normalizeBootstrap() error {
	if s.BootstrapDNS == nil {
		return nil
	}
	if len(s.BootstrapDNS) == 0 || len(s.BootstrapDNS) > 32 {
		return errors.New("引导 DNS 需要 1 至 32 个地址")
	}
	result := make(BootstrapList, len(s.BootstrapDNS))
	seen := map[string]bool{}
	for i, raw := range s.BootstrapDNS {
		raw = strings.TrimSpace(raw)
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "udp" && u.Scheme != "tcp") || u.User != nil || u.Path != "" || strings.ContainsAny(raw, "?#%") || strings.HasSuffix(u.Host, ":") {
			return fmt.Errorf("引导 DNS 第 %d 行应为 udp://IP:端口 或 tcp://IP:端口", i+1)
		}
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || (ip.Is6() && !strings.HasPrefix(u.Host, "[")) {
			return fmt.Errorf("引导 DNS 第 %d 行必须使用有效 IP，IPv6 请加方括号", i+1)
		}
		port := uint64(53)
		if u.Port() != "" {
			port, err = strconv.ParseUint(u.Port(), 10, 16)
		}
		if err != nil || port == 0 {
			return fmt.Errorf("引导 DNS 第 %d 行端口无效", i+1)
		}
		address := u.Scheme + "://" + netip.AddrPortFrom(ip.Unmap(), uint16(port)).String()
		if seen[address] {
			return fmt.Errorf("引导 DNS 第 %d 行地址重复", i+1)
		}
		result[i] = address
		seen[address] = true
	}
	s.BootstrapDNS = result
	return nil
}
