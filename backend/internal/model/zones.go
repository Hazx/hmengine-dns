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

type ZoneSOA struct {
	Server   string `json:"server,omitempty"`
	Mailbox  string `json:"mailbox,omitempty"`
	Refresh  uint32 `json:"refresh"`
	Retry    uint32 `json:"retry"`
	Expire   uint32 `json:"expire"`
	Negative uint32 `json:"negative"`
}

// 管理读取时为旧区域补齐稳定标识，禁止因读取而迁移复制快照。
func ZoneKey(z Zone) string {
	if z.ID != "" {
		return z.ID
	}
	return "z-" + Hash([2]string{z.View, z.Name})[:24]
}
func ZoneIDs(zones []Zone) []Zone {
	out := slices.Clone(zones)
	for i, z := range out {
		out[i].ID = ZoneKey(z)
	}
	return out
}
func (s *State) clearZoneMetadata() {
	zones := slices.Clone(s.Zones)
	for i, z := range zones {
		zones[i] = Zone{Name: z.Name, View: z.View, Disabled: z.Disabled, SOA: z.SOA, NS: z.NS}
	}
	s.Zones = zones
}

type ZoneIndex map[[2]string]*Zone

func IndexZones(zones []Zone) ZoneIndex {
	out := ZoneIndex{}
	for i, z := range zones {
		if !z.Disabled {
			out[[2]string{z.View, z.Name}] = &zones[i]
		}
	}
	return out
}

// 按 DNS 标签逐级回退。同一名称先找当前视图，再找适用于所有视图的区域。
func (idx ZoneIndex) Match(name, view string) *Zone {
	for name != "" {
		if z := idx[[2]string{view, name}]; z != nil {
			return z
		}
		if view != "" {
			if z := idx[[2]string{"", name}]; z != nil {
				return z
			}
		}
		if name == "." {
			break
		}
		_, name, _ = strings.Cut(name, ".")
		if name == "" {
			name = "."
		}
	}
	return nil
}

func ZoneName(raw string) (string, error) {
	name, err := RoutingSuffix(raw)
	if err != nil || name == "." {
		return "", errors.New("请输入有效区域名称，不允许根域、空白或通配符")
	}
	if _, err := netip.ParseAddr(strings.TrimSuffix(name, ".")); err == nil {
		return "", errors.New("请使用域名，反向区域请填写 CIDR")
	}
	if Under(name, "in-addr.arpa.") || Under(name, "ip6.arpa.") {
		if _, err := ZoneNetwork(name); err != nil {
			return "", err
		}
	}
	return name, nil
}

func ReverseZone(raw string) (string, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(raw))
	if err != nil || p.Bits() == 0 || p.Addr().Is4In6() {
		return "", errors.New("请填写有效的 IPv4 或 IPv6 网段，不支持 /0")
	}
	if p != p.Masked() {
		return "", fmt.Errorf("请使用网络地址 %s", p.Masked())
	}
	unit, suffix := 4, "ip6.arpa."
	if p.Addr().Is4() {
		unit, suffix = 8, "in-addr.arpa."
	}
	if p.Bits()%unit != 0 {
		return "", fmt.Errorf("此网段无法直接生成单个反向区域，前缀长度须为 %d 的倍数，不能扩大范围", unit)
	}
	items := []string{}
	for _, b := range p.Addr().AsSlice() {
		if unit == 8 {
			items = append(items, fmt.Sprint(b))
		} else {
			items = append(items, fmt.Sprintf("%x", b>>4), fmt.Sprintf("%x", b&15))
		}
	}
	items = items[:p.Bits()/unit]
	slices.Reverse(items)
	return strings.Join(items, ".") + "." + suffix, nil
}

// 对已规范化的地址树反推原网段，用于表单回显及反向记录核对。
func ZoneNetwork(name string) (string, error) {
	v4 := strings.HasSuffix(name, ".in-addr.arpa.")
	suffix, unit := ".ip6.arpa.", 4
	if v4 {
		suffix, unit = ".in-addr.arpa.", 8
	}
	invalid := errors.New("反向区域格式无效，请使用标准 IP 网段生成区域名")
	if !strings.HasSuffix(name, suffix) {
		return "", invalid
	}
	parts := strings.Split(strings.TrimSuffix(name, suffix), ".")
	if v4 && len(parts) > 4 || !v4 && len(parts) > 32 {
		return "", invalid
	}
	slices.Reverse(parts)
	var addr string
	if v4 {
		addr = strings.Join(parts, ".") + strings.Repeat(".0", 4-len(parts))
	} else {
		for _, p := range parts {
			if len(p) != 1 || !strings.Contains("0123456789abcdef", p) {
				return "", invalid
			}
		}
		raw := strings.Join(parts, "") + strings.Repeat("0", 32-len(parts))
		for i := 0; i < 32; i += 4 {
			if i > 0 {
				addr += ":"
			}
			addr += raw[i : i+4]
		}
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return "", invalid
	}
	return netip.PrefixFrom(ip, len(parts)*unit).String(), nil
}

func (z Zone) ValidateSettings() error {
	if len(z.ID) > 128 || len(z.Owner) > 4096 || len(z.Project) > 4096 || len(z.Remark) > 4096 || len(z.NS) > 32 || z.CreatedAt < 0 || z.UpdatedAt < 0 {
		return errors.New("区域管理字段或 NS 数量无效")
	}
	host := func(name string) bool {
		if name == "" || strings.ContainsAny(name, "_*@") {
			return false
		}
		n, err := RoutingSuffix(name)
		_, ip := netip.ParseAddr(strings.TrimSuffix(name, "."))
		return err == nil && n != "." && ip != nil && n == name
	}
	seen := map[string]bool{}
	for _, ns := range z.NS {
		if !host(ns) || seen[ns] {
			return errors.New("NS 请填写不重复的完整名称服务器域名")
		}
		seen[ns] = true
	}
	if v := z.SOA; v != nil {
		if (v.Server != "" && !host(v.Server)) || (v.Mailbox != "" && !host(v.Mailbox)) || v.Refresh == 0 || v.Retry == 0 || v.Expire <= v.Refresh || v.Negative > 86400 {
			return errors.New("请检查 SOA 主机、邮箱及时间，过期时间须大于刷新时间，负缓存 TTL 不超过 86400 秒")
		}
	}
	return nil
}

func (z Zone) Authority(serial uint64) *dns.SOA {
	v := ZoneSOA{Refresh: 3600, Retry: 600, Expire: 86400, Negative: 30}
	if z.SOA != nil {
		v = *z.SOA
	}
	host := func(label string) string {
		if z.Name != "." && len(z.Name)+len(label)+1 <= 254 {
			return label + "." + z.Name
		}
		return label + ".invalid."
	}
	if v.Server == "" {
		v.Server = host("ns1")
		if len(z.NS) > 0 {
			v.Server = z.NS[0]
		}
	}
	if v.Mailbox == "" {
		v.Mailbox = host("hostmaster")
	}
	return &dns.SOA{Hdr: dns.RR_Header{Name: z.Name, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: v.Negative}, Ns: v.Server, Mbox: v.Mailbox, Serial: uint32(serial), Refresh: v.Refresh, Retry: v.Retry, Expire: v.Expire, Minttl: v.Negative}
}
