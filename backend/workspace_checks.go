// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"time"

	"hmengine-dns/backend/internal/model"
)

// 只核对静态配置，不向 DNS 或外部服务器发探测请求。
func (x *workIndex) check(ctx context.Context, now int64) map[string]any {
	s := x.state
	var buckets [3][]workItem
	issues := []workItem{}
	totals := map[string]int{}
	add := func(kind, id, level, text string) {
		switch level {
		case "critical", "error":
			level = "error"
		case "warning", "warn":
			level = "warn"
		default:
			level = "info"
		}
		totals[level]++
		priority := map[string]int{"error": 0, "warn": 1, "info": 2}[level]
		if len(buckets[priority]) >= 1500 {
			return
		}
		v := workItem{Kind: kind, Page: kind, ID: id, Title: id}
		if i, ok := x.by[kind+"/"+id]; ok {
			v = x.rows[i]
		}
		if v.Page == "source_rules" {
			v.Page = "policies"
		}
		v.Level = level
		v.Detail = workShort(text)
		v.Subtitle = ""
		buckets[priority] = append(buckets[priority], v)
	}
	used := map[string]int{"default": 1}
	common := map[string]model.CommonRecord{}
	for _, r := range s.CommonRecords {
		common[r.ID] = r
	}
	seen := map[[4]string]bool{}
	owners := map[[2]string]string{}
	for i, r := range s.Records {
		if i%128 == 0 && ctx.Err() != nil {
			return nil
		}
		if r.CommonRecordID != "" {
			if c, ok := common[r.CommonRecordID]; !ok || c.Type != r.Type || c.Value != r.Value {
				add("records", r.ID, "error", "常用记录失效或类型、展开值不一致")
			}
		}
		if r.ExpiresAt > 0 && r.ExpiresAt <= now {
			add("records", r.ID, "info", "记录已到期")
			continue
		}
		if r.Disabled {
			continue
		}
		key := [4]string{r.Name, r.View, r.Type, r.Value}
		owner := [2]string{r.Name, r.View}
		if seen[key] {
			add("records", r.ID, "warn", "同名、同视图、同类型和同值的重复记录")
		}
		seen[key] = true
		if a := owners[owner]; a != "" && (a == "CNAME" || r.Type == "CNAME") {
			add("records", r.ID, "error", "CNAME 与同视图内其他生效记录冲突")
		}
		owners[owner] = r.Type
		if x.blocks != nil {
			if rule := x.blocks.Decide(r.Name, r.View, now); rule != nil && rule.Action != "allow" {
				add("records", r.ID, "warn", "当前记录名称被规则 "+rule.Name+" 屏蔽")
			}
		}
	}
	for _, v := range s.CommonRecords {
		i := x.by["common_records/"+v.ID]
		if len(x.links[i]) == 0 {
			add("common_records", v.ID, "info", "未被域名记录引用")
		} else if v.Disabled {
			add("common_records", v.ID, "info", "已停用，现有引用仍有效")
		}
	}
	analysis := analyzeBlocks(&s, now)
	for _, v := range s.Blocks {
		if v.ExpiresAt > 0 && v.ExpiresAt <= now {
			add("blocks", v.ID, "info", "规则已到期")
		}
		switch analysis.coverage[v.ID] {
		case "covered":
			add("blocks", v.ID, "info", "已被范围更大的规则覆盖")
		case "orphan":
			add("blocks", v.ID, "warn", "例外规则缺少对应的屏蔽规则")
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	for _, v := range zoneChecks(s, now, true) {
		add("zones", v.Zone, v.Level, v.Kind+" · "+v.Text)
	}
	if ctx.Err() != nil {
		return nil
	}
	views := map[string]string{}
	for _, v := range s.Views {
		views[v.Name] = v.ID
		if v.ID == "" {
			views[v.Name] = model.ViewKey(v)
		}
	}
	for _, v := range checkViews(s, now) {
		id := views[v.View]
		if id == "" {
			id = v.View
		}
		add("views", id, v.Level, v.Kind+" · "+v.Text)
	}
	if ctx.Err() != nil {
		return nil
	}
	for _, p := range checkPolicies(s, now) {
		kind := "policies"
		if _, ok := x.by["source_rules/"+p.ID]; ok {
			kind = "source_rules"
		}
		add(kind, p.ID, p.Level, p.Kind+" · "+p.Detail)
	}
	enabled := map[string]bool{}
	for _, g := range s.Groups {
		a := g.Active()
		enabled[g.Name] = len(a.Servers)+len(a.FallbackServers) > 0
		if !g.Disabled && !enabled[g.Name] {
			add("groups", g.ID, "error", "没有已启用的上游地址")
		}
		for _, pool := range [][]string{a.Servers, a.FallbackServers} {
			for _, raw := range pool {
				u, e := url.Parse(raw)
				if e != nil {
					continue
				}
				host, port, err := net.SplitHostPort(u.Host)
				if err != nil {
					continue
				}
				ip, err := netip.ParseAddr(host)
				if err == nil && ip.IsLoopback() && port == "53" {
					add("groups", g.ID, "warn", "上游指向本机 53 端口，请核对是否形成转发循环")
				}
			}
		}
	}
	for _, p := range s.Policies {
		if p.Action == "forward" {
			used[p.Value]++
			if p.Active(now) && !enabled[p.Value] {
				add("policies", p.ID, "error", "当前访问策略转发目标不可用")
			}
		}
	}
	for _, f := range s.Forwards {
		used[f.Group]++
		if !f.Disabled && !enabled[f.Group] {
			add("forwards", f.ID, "error", "目标上游组缺失、停用或没有可用地址")
		}
	}
	for _, g := range s.Groups {
		if used[g.Name] == 0 {
			add("groups", g.ID, "info", "没有条件转发引用该组")
		}
	}
	for _, bucket := range buckets {
		issues = append(issues, bucket[:min(len(bucket), 1500-len(issues))]...)
	}
	for i := range issues {
		if issues[i].Page == "groups" || issues[i].Page == "forwards" {
			issues[i].Page = "routing"
		}
	}
	return map[string]any{"revision": s.Revision, "dns_revision": s.DNSRevision, "time": time.Now().Unix(), "counts": totals, "items": issues, "total": totals["error"] + totals["warn"] + totals["info"], "objects": len(x.rows)}
}
