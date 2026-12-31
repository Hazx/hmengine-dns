// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

type zoneIssue struct {
	Level  string `json:"level"`
	Kind   string `json:"kind"`
	Zone   string `json:"zone"`
	View   string `json:"view"`
	Target string `json:"target"`
	Text   string `json:"text"`
	Record string `json:"record,omitempty"`
}

func recordActive(r model.Record, now int64) bool {
	return !r.Disabled && (r.ExpiresAt == 0 || r.ExpiresAt > now)
}

func parentSuffix(name string) string {
	if name == "." {
		return ""
	}
	_, parent, _ := strings.Cut(name, ".")
	if parent == "" {
		return "."
	}
	return parent
}

func reverseName(r model.Record) string {
	if r.Type != "A" && r.Type != "AAAA" {
		return ""
	}
	ip, e := netip.ParseAddr(r.Value)
	if e != nil || ip.Is4In6() || ip.Is4() != (r.Type == "A") {
		return ""
	}
	n, _ := dns.ReverseAddr(ip.String())
	return n
}

func recordSets(s model.State, now int64) map[[2]string][]model.Record {
	sets := map[[2]string][]model.Record{}
	for _, r := range s.Records {
		if recordActive(r, now) {
			k := [2]string{r.View, r.Name}
			sets[k] = append(sets[k], r)
		}
	}
	return sets
}
func effectiveSet(sets map[[2]string][]model.Record, view, name string) []model.Record {
	if rows := sets[[2]string{view, name}]; len(rows) > 0 {
		return rows
	}
	return sets[[2]string{"", name}]
}

// 只报告配置中能够证明的关系。没有权威区的外部名称不作不存在判断。
func zoneChecks(s model.State, now int64, full bool) []zoneIssue {
	out := []zoneIssue{}
	idx := model.IndexZones(s.Zones)
	sets := recordSets(s, now)
	add := func(z *model.Zone, r model.Record, level, kind, reason string) {
		issue := zoneIssue{Level: level, Kind: kind, Zone: model.ZoneKey(*z), View: z.View, Target: z.Name, Text: reason}
		if r.ID != "" {
			issue.Target = r.Name
			issue.Record = r.ID
		}
		out = append(out, issue)
	}
	byName := map[string][]*model.Zone{}
	nonempty := map[*model.Zone]bool{}
	for i := range s.Zones {
		z := &s.Zones[i]
		if z.Disabled {
			continue
		}
		if full {
			if idx[[2]string{z.View, z.Name}] != z {
				add(z, model.Record{}, "error", "重复区域", "同一视图下仅允许一个同名区域")
			}
			if z.Name == "." {
				add(z, model.Record{}, "high", "根域", "接管全部未命中更具体区域的查询")
			} else if _, err := model.ZoneName(z.Name); err != nil {
				add(z, model.Record{}, "error", "名称", err.Error())
			}
			if parent := idx.Match(parentSuffix(z.Name), z.View); parent != nil {
				add(z, model.Record{}, "warn", "嵌套区域", "父区域 "+parent.Name+"，优先匹配当前子区域")
			}
			if other := idx[[2]string{"", z.Name}]; z.View != "" && other != nil {
				add(z, model.Record{}, "warn", "视图重叠", "本视图优先于同名的所有视图区域")
			}
			if z.View == "" {
				for _, v := range s.Views {
					if p := idx.Match(parentSuffix(z.Name), v.Name); p != nil && p.View != "" {
						add(z, model.Record{}, "warn", "视图重叠", "在 "+v.Name+" 中优先于 "+p.Name)
						break
					}
				}
			}
		}
		byName[z.Name] = append(byName[z.Name], z)
		var ns []string
		for _, r := range effectiveSet(sets, z.View, z.Name) {
			if r.Type == "NS" {
				ns = append(ns, model.Name(r.Value))
			}
		}
		if len(ns) > 0 && len(z.NS) > 0 {
			add(z, model.Record{}, "error", "NS 冲突", "已有手动 NS，请只保留一处定义")
		}
		if full {
			if len(ns) == 0 {
				ns = z.NS
			}
			if len(ns) == 0 {
				add(z, model.Record{}, "warn", "缺少 NS", "未配置有效的名称服务器")
			}
			for _, n := range ns {
				if idx.Match(n, z.View) == nil {
					continue
				}
				if !slices.ContainsFunc(effectiveSet(sets, z.View, n), func(r model.Record) bool { return r.Type == "A" || r.Type == "AAAA" }) {
					add(z, model.Record{}, "warn", "NS 目标", "请检查名称服务器 "+n+" 的地址记录")
				}
			}
			// 空区域不计停用、到期记录。子区域记录按最长后缀另计。
			for _, r := range effectiveSet(sets, z.View, z.Name) {
				if r.Type == "SOA" {
					add(z, r, "info", "手动 SOA", "区域正查及负应答沿用此 SOA")
				}
			}
		}
	}
	soaCount := map[[2]string]int{}
	for _, r := range s.Records {
		if !recordActive(r, now) {
			continue
		}
		z := idx.Match(r.Name, r.View)
		if z == nil {
			continue
		}
		nonempty[z] = true
		if r.Type == "CNAME" && r.Name == z.Name {
			add(z, r, "error", "顶点冲突", "区域顶点不能使用 CNAME")
		}
		if r.Type == "SOA" {
			key := [2]string{r.View, r.Name}
			soaCount[key]++
			if z.Name != r.Name {
				add(z, r, "error", "非顶点 SOA", "SOA 只能配置在区域顶点")
			}
			if soaCount[key] > 1 {
				add(z, r, "error", "多个 SOA", "同一视图的区域顶点只能有一份有效 SOA")
			}
			if z.Name == r.Name && z.SOA != nil {
				add(z, r, "error", "SOA 冲突", "请沿用手动 SOA 或移除原记录后配置区域参数")
			}
		}
		if !full {
			continue
		}
		if r.Type == "CNAME" {
			target := model.Name(r.Value)
			if other := idx.Match(target, r.View); other != nil && other != z && len(effectiveSet(sets, r.View, target)) == 0 {
				add(z, r, "warn", "跨区 CNAME", "目标 "+target+" 缺少精确记录，请核对通配与解析结果")
			}
		}
		if r.Type == "PTR" {
			if !slices.ContainsFunc(effectiveSet(sets, r.View, model.Name(r.Value)), func(v model.Record) bool { return reverseName(v) == r.Name }) {
				add(z, r, "warn", "正反向不一致", "未找到与 "+r.Value+" 对应的有效正向地址")
			}
		} else if name := reverseName(r); name != "" && idx.Match(name, r.View) != nil {
			if !slices.ContainsFunc(effectiveSet(sets, r.View, name), func(v model.Record) bool { return v.Type == "PTR" && model.Name(v.Value) == r.Name }) {
				add(z, r, "warn", "缺少 PTR", r.Value+" 未反向指回当前名称")
			}
		}
	}
	// 指定视图的区域也会使用没有被同名记录覆盖的默认记录。
	for i := range s.Zones {
		z := &s.Zones[i]
		if z.Disabled {
			continue
		}
		if z.View != "" && len(sets[[2]string{z.View, z.Name}]) == 0 {
			for _, r := range sets[[2]string{"", z.Name}] {
				if r.Type == "CNAME" {
					add(z, r, "error", "顶点冲突", "继承的 CNAME 与区域顶点冲突")
				}
				if r.Type == "SOA" && z.SOA != nil {
					add(z, r, "error", "SOA 冲突", "继承的手动 SOA 与区域参数冲突")
				}
				nonempty[z] = true
			}
		}
		if !full {
			continue
		}
		if !nonempty[z] && z.View != "" {
			for key := range sets {
				if key[0] == "" && idx.Match(key[1], z.View) == z {
					nonempty[z] = true
					break
				}
			}
		}
		if !nonempty[z] && len(z.NS) == 0 {
			add(z, model.Record{}, "warn", "空区域", "无有效直属记录，未命中名称由本地响应")
		}
		for p := parentSuffix(z.Name); p != ""; p = parentSuffix(p) {
			for _, r := range effectiveSet(sets, z.View, "*."+p) {
				add(z, r, "warn", "通配范围", "当前区域会隔开父级通配记录 "+r.Name)
				break
			}
			if idx.Match(p, z.View) != nil {
				break
			}
		}
	}
	if full {
		for _, f := range s.Forwards {
			if f.Disabled {
				continue
			}
			for p := f.Suffix; p != ""; p = parentSuffix(p) {
				for _, z := range byName[p] {
					if z.View == "" || f.View == "" || z.View == f.View {
						add(z, model.Record{}, "warn", "转发遮挡", fmt.Sprintf("%s → %s 的区内缺失项不会转发", f.Suffix, f.Group))
					}
				}
			}
		}
	}
	return out
}

// 允许旧配置原样运行，新增或扩大冲突必须先纠正。
func validateZoneDelta(old, next model.State, now int64) error {
	if len(next.Zones) == 0 {
		return nil
	}
	known := map[zoneIssue]bool{}
	for _, issue := range zoneChecks(old, now, false) {
		if issue.Level == "error" {
			known[issue] = true
		}
	}
	for _, issue := range zoneChecks(next, now, false) {
		if issue.Level == "error" && !known[issue] {
			return fmt.Errorf("%s · %s：%s", issue.Target, issue.Kind, issue.Text)
		}
	}
	return nil
}

func compatibleView(a, b string) bool { return a == "" || b == "" || a == b }
func overlapsZone(name, view string, z model.Zone) bool {
	return compatibleView(view, z.View) && (model.Under(name, z.Name) || model.Under(z.Name, name))
}
func zoneType(z model.Zone) string {
	if strings.HasSuffix(z.Name, ".in-addr.arpa.") {
		return "ipv4"
	}
	if strings.HasSuffix(z.Name, ".ip6.arpa.") {
		return "ipv6"
	}
	return "forward"
}
