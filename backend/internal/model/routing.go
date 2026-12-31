// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// Active 不改写业务快照。屏蔽的地址保留在配置和备份中，不参与轮询。
func (g Group) Active() Group {
	filter := func(all, off []string) []string {
		if g.Disabled {
			return nil
		}
		if len(off) == 0 {
			return all
		}
		return slices.DeleteFunc(slices.Clone(all), func(v string) bool { return slices.Contains(off, v) })
	}
	g.Servers = filter(g.Servers, g.DisabledServers)
	g.FallbackServers = filter(g.FallbackServers, g.DisabledFallbackServers)
	g.DisabledServers, g.DisabledFallbackServers = nil, nil
	g.ID, g.Remark = "", ""
	return g
}

func (s *State) clearRoutingMetadata() {
	s.Groups = slices.Clone(s.Groups)
	for i := range s.Groups {
		s.Groups[i].ID = ""
		s.Groups[i].Remark = ""
	}
	s.Forwards = slices.Clone(s.Forwards)
	for i := range s.Forwards {
		r := &s.Forwards[i]
		r.ID, r.Remark, r.CreatedBy = "", "", ""
		r.CreatedAt, r.UpdatedAt = 0, 0
	}
}

// 旧数据在管理视图、审计比较时生成稳定键，读取本身不改变磁盘或复制摘要。
func (s *State) RoutingIDs() {
	s.Groups = slices.Clone(s.Groups)
	for i, g := range s.Groups {
		if g.ID == "" {
			s.Groups[i].ID = "g-" + Hash(g.Name)[:24]
		}
	}
	s.Forwards = slices.Clone(s.Forwards)
	counts := map[[2]string]int{}
	for i, r := range s.Forwards {
		key := [2]string{r.Suffix, r.View}
		counts[key]++
		if r.ID == "" {
			s.Forwards[i].ID = "f-" + Hash([]any{key, counts[key]})[:24]
		}
	}
}

// 老规则未指定 ViewFirst 时维持原有同后缀顺序。新规则与管理员确认调整的规则按视图优先。
func MatchForward(rules []Forward, name, view string) int {
	best := -1
	for i, f := range rules {
		if f.Disabled || f.View != "" && f.View != view || !Under(name, f.Suffix) {
			continue
		}
		if best < 0 || len(f.Suffix) > len(rules[best].Suffix) ||
			(f.Suffix == rules[best].Suffix && rules[best].View == "" && f.View != "" && f.ViewFirst) {
			best = i
		}
	}
	return best
}

func RoutingSuffix(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "." {
		return raw, nil
	}
	if raw == "" || strings.ContainsAny(raw, "*:/@\\") {
		return "", errors.New("请输入不带通配符的域名后缀，匹配所有域名请显式填写 .")
	}
	// AD、SRV 等服务发现使用 _tcp 和 _msdcs 等标签。
	if strings.Contains(raw, "_") {
		labels := strings.Split(strings.TrimSuffix(raw, "."), ".")
		for j, label := range labels {
			rest := strings.TrimLeft(label, "_")
			if rest == "" || strings.Contains(rest, "_") {
				return "", errors.New("服务标签无效")
			}
			part, err := idna.Lookup.ToASCII(rest)
			if err != nil {
				return "", errors.New("服务标签无效")
			}
			labels[j] = label[:len(label)-len(rest)] + part
		}
		name := Name(strings.Join(labels, "."))
		if !ValidName(name) || len(name) > 254 {
			return "", errors.New("域名后缀无效")
		}
		return name, nil
	}
	name, err := idna.Lookup.ToASCII(raw)
	if err != nil || name == "" || name == "." || !ValidName(name) || len(Name(name)) > 254 {
		return "", errors.New("域名后缀无效")
	}
	return Name(name), nil
}

// 返回用于重复检测的键。保留原始 DoH 路径和查询串的大小写及顺序。
func RoutingAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "#\r\n\t ") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("地址格式无效")
	}
	host := strings.ToLower(u.Hostname())
	ip, ipErr := netip.ParseAddr(host)
	if ipErr == nil {
		ip = ip.Unmap()
		if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
			return "", errors.New("不支持该目标 IP")
		}
		host = ip.String()
		if ip.Is6() && !strings.HasPrefix(u.Host, "[") {
			return "", errors.New("IPv6 地址请加方括号")
		}
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else if u.Scheme == "tls" || u.Scheme == "https" {
		ascii, e := idna.Lookup.ToASCII(host)
		if e != nil || ascii != host || !ValidName(host) || host == "." {
			return "", errors.New("服务器域名无效，请使用 ASCII 域名")
		}
	} else {
		return "", errors.New("UDP、TCP 需要有效 IP 地址")
	}
	port := u.Port()
	if port == "" && u.Scheme == "https" {
		port = "443"
	}
	n, e := strconv.ParseUint(port, 10, 16)
	if e != nil || n == 0 {
		return "", errors.New("端口须为 1 至 65535")
	}
	u.Host = host + ":" + strconv.Itoa(int(n))
	switch u.Scheme {
	case "udp", "tcp", "tls":
		if u.Path != "" || u.ForceQuery {
			return "", errors.New("此协议不接受路径或空查询参数")
		}
		if u.RawQuery != "" {
			q, e := url.ParseQuery(u.RawQuery)
			if u.Scheme != "tls" || e != nil || len(q) != 1 || len(q["server_name"]) != 1 || q.Get("server_name") == "" {
				return "", errors.New("仅 DoT 支持单个 server_name 参数")
			}
			server, err := RoutingSuffix(q.Get("server_name"))
			if err != nil || server == "." || strings.Contains(server, "_") {
				return "", errors.New("证书名称无效")
			}
			u.RawQuery = "server_name=" + server
		}
	case "https":
		if u.Path == "" {
			u.Path = "/"
		}
	default:
		return "", errors.New("支持 udp、tcp、tls、https 协议")
	}
	return u.String(), nil
}

func (g Group) CheckEndpoints() error {
	if strings.TrimSpace(g.Name) == "" || g.Name != strings.TrimSpace(g.Name) || len(g.Name) > 128 || strings.IndexFunc(g.Name, unicode.IsControl) >= 0 {
		return errors.New("上游组名称为空、过长或含多余空白或控制字符")
	}
	if len(g.Servers) < 1 || len(g.Servers) > 32 || len(g.FallbackServers) > 32 {
		return errors.New("首选需要 1 至 32 个地址，备用最多 32 个")
	}
	for _, tier := range []struct {
		label    string
		all, off []string
	}{{"首选", g.Servers, g.DisabledServers}, {"备用", g.FallbackServers, g.DisabledFallbackServers}} {
		seen := map[string]int{}
		for i, address := range tier.all {
			key, err := RoutingAddress(address)
			if err != nil {
				return fmt.Errorf("%s第 %d 行：%w", tier.label, i+1, err)
			}
			if n := seen[key]; n != 0 {
				return fmt.Errorf("%s第 %d 行与第 %d 行重复", tier.label, i+1, n)
			}
			seen[key] = i + 1
		}
		for i, a := range tier.off {
			if !slices.Contains(tier.all, a) || slices.Contains(tier.off[:i], a) {
				return fmt.Errorf("%s停用列表含重复或不存在的地址", tier.label)
			}
		}
	}
	if len(g.Servers) == len(g.DisabledServers) {
		return errors.New("请至少保留一个启用的首选地址")
	}
	return nil
}

func (s State) validateRoutingFields() error {
	disabled := map[string]bool{}
	ids := map[string]bool{}
	check := func(id, remark string) error {
		if len(remark) > 4096 || len(id) > 128 || id != "" && ids[id] {
			return errors.New("组或规则的标识重复、过长或备注超过 4096 字节")
		}
		if id != "" {
			ids[id] = true
		}
		return nil
	}
	for _, g := range s.Groups {
		if err := check(g.ID, g.Remark); err != nil {
			return err
		}
		if g.Disabled && g.Name == "default" {
			return errors.New("default 上游组不能停用")
		}
		if g.ID != "" || g.Disabled || len(g.DisabledServers)+len(g.DisabledFallbackServers) > 0 {
			if err := g.CheckEndpoints(); err != nil {
				return fmt.Errorf("上游组 %s：%w", g.Name, err)
			}
		}
		disabled[g.Name] = g.Disabled
	}
	seen := map[[2]string]bool{}
	for _, r := range s.Forwards {
		if err := check(r.ID, r.Remark); err != nil {
			return err
		}
		if disabled[r.Group] && !r.Disabled {
			return fmt.Errorf("转发规则 %s 引用了已停用的 %s 组", r.Suffix, r.Group)
		}
		key := [2]string{r.Suffix, r.View}
		if managed, ok := seen[key]; ok && (managed || r.ID != "") {
			return fmt.Errorf("同一视图重复配置后缀 %s", r.Suffix)
		}
		seen[key] = r.ID != ""
	}
	return nil
}
