// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"slices"
	"sort"
)

func haObject(x any) map[string]any { v, _ := x.(map[string]any); return v }
func haText(x any) string           { v, _ := x.(string); return v }
func haNumber(x any) uint64 {
	switch v := x.(type) {
	case float64:
		if v > 0 {
			return uint64(v)
		}
	case uint64:
		return v
	case int:
		if v > 0 {
			return uint64(v)
		}
	}
	return 0
}
func haModern(st map[string]any) bool { return haNumber(st["ha_schema"]) >= 2 }

// 新版只认主节点已确认的成员表，候选节点不计入投票和全组同步。
// 未形成领导权时沿用各节点报告的并集，保守展示未确认成员。
func haMembers(nodes []syncNode, mode, cluster string) ([]string, []string) {
	union := map[string]bool{}
	var confirmed map[string]bool
	var term uint64
	candidates := map[string]bool{}
	retired := map[string]bool{}
	for _, n := range nodes {
		st := n.Status
		if n.Error != "" || st["mode"] != mode || st["cluster_id"] != cluster {
			continue
		}
		if st["retired"] == true {
			retired[n.Name] = true
			continue
		}
		union[n.Name] = true
		members, _ := st["members"].([]any)
		for _, v := range members {
			if id := haText(v); id != "" {
				union[id] = true
			}
		}
		if mode != "raft" || !haModern(st) {
			continue
		}
		ri := haObject(st["raft_info"])
		if !slices.Contains(members, any(n.Name)) && st["master"] != n.Name {
			candidates[n.Name] = true
		}
		if st["master"] != n.Name || ri["state"] != "Leader" || ri["quorum"] != true || haNumber(ri["term"]) < term {
			continue
		}
		known := map[string]bool{}
		rows, _ := ri["members"].([]any)
		for _, m := range rows {
			if id := haText(haObject(m)["id"]); id != "" {
				known[id] = true
			}
		}
		if !known[n.Name] {
			continue
		}
		confirmed, term = known, haNumber(ri["term"])
		entries, _ := ri["candidates"].([]any)
		for _, m := range entries {
			if id := haText(haObject(m)["id"]); id != "" {
				candidates[id] = true
			}
		}
	}
	if confirmed != nil {
		union = confirmed
	} else if len(union) > len(candidates) {
		for name := range candidates {
			delete(union, name)
		}
	}
	for name := range retired {
		delete(union, name)
		delete(candidates, name)
	}
	var names, others []string
	for name := range union {
		names = append(names, name)
	}
	for name := range candidates {
		if !union[name] {
			others = append(others, name)
		}
	}
	sort.Strings(names)
	sort.Strings(others)
	return names, others
}
func haStatusIndex(nodes []syncNode) map[string]syncNode {
	out := make(map[string]syncNode, len(nodes))
	for _, n := range nodes {
		out[n.Name] = n
	}
	return out
}

// 管理路由、同步提示和告警使用同一判断。读取优先选择数据完整的较新副本。
func haAuthority(g *managementGroup, byName map[string]syncNode) {
	g.Master, g.ReadNode, g.ReadOnly, g.Reason = "", "", true, "没有可用后端，无法读取公共配置"
	if g.Mode == "unknown" {
		g.Reason = "无法确认后端所属管理对象，请检查节点连接"
		return
	}
	leaders := map[string]bool{}
	var term uint64
	var mismatch bool
	var best uint64
	for _, name := range g.Members {
		n := byName[name]
		st := n.Status
		if n.Error != "" || st == nil || st["retired"] == true {
			continue
		}
		if !sameManagementGroup(*g, n) || haText(st["name"]) != "" && st["name"] != name {
			mismatch = true
			continue
		}
		ri := haObject(st["raft_info"])
		if st["storage_healthy"] != false && ri["recovering"] != true && (g.ReadNode == "" || haNumber(st["revision"]) > best) {
			g.ReadNode = name
			best = haNumber(st["revision"])
		}
		master := haText(st["master"])
		switch g.Mode {
		case "standalone":
			master = name
		case "pair":
			if primary := haText(haObject(st["ha"])["primary"]); primary != "" {
				master = primary
			}
		case "raft":
			current := haNumber(ri["term"])
			if current < term {
				continue
			}
			if current > term {
				clear(leaders)
				term = current
			}
		}
		if master != "" {
			leaders[master] = true
		}
	}
	if mismatch {
		g.Reason = "后端归属发生变化，请核对节点配置"
		return
	}
	if g.ReadNode != "" {
		g.Reason = "主节点不可用，当前仅查看可用节点的数据"
	}
	if len(leaders) > 1 {
		g.Reason = "主节点身份尚未确认，当前仅允许查看数据"
		return
	}
	for name := range leaders {
		g.Master = name
	}
	if g.Master == "" || !containsMember(g.Members, g.Master) {
		return
	}
	n := byName[g.Master]
	st := n.Status
	if n.Error != "" || st == nil || st["retired"] == true || !sameManagementGroup(*g, n) {
		return
	}
	if st["storage_healthy"] == false {
		g.Reason = "主节点业务存储异常"
		return
	}
	ri := haObject(st["raft_info"])
	if g.Mode == "raft" && (st["master"] != n.Name || haModern(st) && (ri["state"] != "Leader" || ri["quorum"] != true || haNumber(ri["term"]) != term || ri["recovering"] == true)) {
		g.Reason = "等待主节点确认当前任期和多数派"
		return
	}
	g.ReadNode = g.Master
	if g.Mode == "pair" {
		ha := haObject(st["ha"])
		if ha["read_only"] != false || ha["connected"] == false || ha["sync"] == "conflict" || ha["sync"] == "switching" || ha["protected"] == true {
			g.Reason = haText(ha["reason"])
			if g.Reason == "" {
				g.Reason = "主节点处于只读状态"
			}
			return
		}
	}
	if haModern(st) && g.Mode == "pair" {
		a := haObject(st["ha"])
		for _, name := range g.Members {
			peer := byName[name]
			if peer.Error != "" || name == n.Name || !haModern(peer.Status) {
				continue
			}
			b := haObject(peer.Status["ha"])
			if a["identity"] != b["identity"] || a["generation"] != b["generation"] || b["sync"] == "conflict" || b["sync"] == "switching" || peer.Status["writable"] == true || st["revision"] == peer.Status["revision"] && (st["data_hash"] != peer.Status["data_hash"] || a["receipt_hash"] != b["receipt_hash"]) {
				g.Reason = "主备角色、交接状态或提交历史不一致"
				return
			}
		}
	}
	if haModern(st) && st["writable"] != true {
		g.Reason = haText(st["write_reason"])
		if g.Reason == "" {
			g.Reason = "未获得主节点写入确认"
		}
		return
	}
	g.ReadOnly = false
	g.Reason = ""
}

func haPublication(st map[string]any) bool {
	if !haModern(st) {
		return true
	}
	rev, ok := st["published_revision"].(float64)
	return ok && st["revision"] == rev && haText(st["load_error"]) == "" && haObject(st["raft_info"])["recovering"] != true
}

func haSynchronization(g *syncGroup, byName map[string]syncNode) {
	if g.Mode != "pair" && g.Mode != "raft" {
		return
	}
	m := managementGroup{Mode: g.Mode, Cluster: g.ID, Members: g.Nodes}
	haAuthority(&m, byName)
	g.Master = m.Master
	g.Writable = !m.ReadOnly
	g.Reason = m.Reason
	modern := 0
	var term, generation, leaderTerm uint64
	var confirmedLeader, identity string
	var firstPair map[string]any
	for _, name := range g.Nodes {
		x := byName[name]
		if x.Error != "" || x.Status == nil {
			continue
		}
		st := x.Status
		if !haModern(st) {
			continue
		}
		modern++
		if !haPublication(st) && g.State == "synced" {
			g.State = "syncing"
		}

		if g.Mode == "pair" {
			a := haObject(st["ha"])
			if firstPair == nil {
				firstPair = st
			} else if firstPair["revision"] == st["revision"] && (firstPair["data_hash"] != st["data_hash"] || haObject(firstPair["ha"])["receipt_hash"] != a["receipt_hash"]) {
				g.State = "conflict"
			}
			if a["sync"] == "conflict" {
				g.State = "conflict"
			}
			current := haNumber(a["generation"])
			id := haText(a["identity"])
			if identity != "" && id != identity {
				g.State = "conflict"
			}
			if generation != 0 && current != generation && g.State == "synced" {
				g.State = "checking"
			}
			generation, identity = current, id
			continue
		}
		ri := haObject(st["raft_info"])
		t := haNumber(ri["term"])
		if g.State == "synced" && (t == 0 || term != 0 && t != term || haNumber(ri["commit_index"]) > haNumber(ri["applied_index"]) || st["master"] != m.Master) {
			g.State = "checking"
		}
		if ri["state"] == "Leader" && t == leaderTerm && confirmedLeader != "" && confirmedLeader != name {
			g.State = "conflict"
		}
		if ri["state"] == "Leader" {
			confirmedLeader = name
			leaderTerm = t
		}
		term = t
	}
	g.Modern = modern == len(g.Nodes) && modern > 0
	if modern > 0 && g.State == "synced" && (m.Master == "" || g.Mode == "raft" && haObject(byName[m.Master].Status["raft_info"])["quorum"] != true) {
		g.State = "checking"
	}
}

// 维护只暂停 DNS。按后续主机确实下线的最坏情况估算多数派和剩余可用性。
func (c *Controller) haImpact(states map[string]map[string]any, targets []string) ([]string, bool) {
	var notes []string
	risk := false
	seen := map[string]bool{}
	for _, target := range targets {
		st := states[target]
		mode, id := haText(st["mode"]), haText(st["cluster_id"])
		if !haModern(st) || (mode != "pair" && mode != "raft") || seen[id] {
			continue
		}
		seen[id] = true
		var nodes []syncNode
		for _, cfg := range c.Config.Backends {
			nodes = append(nodes, syncNode{Name: cfg.Name, Status: states[cfg.Name]})
		}
		members, _ := haMembers(nodes, mode, id)
		identity := managementGroup{Mode: mode, Members: members, Cluster: id}
		haAuthority(&identity, haStatusIndex(nodes))
		if identity.ReadOnly {
			notes = append(notes, id+" · 当前不可写，"+identity.Reason)
			risk = true
		}
		if mode == "pair" {
			a := haObject(st["ha"])
			notes = append(notes, fmt.Sprintf("%s · 主节点 %s，停止任一主备进程后管理只读。待同步 %d 条，交接阶段 %s", id, identity.Master, haNumber(a["pending"]), defaultPhase(a)))
			risk = true
		} else {
			r := haObject(states[identity.Master]["raft_info"])
			if r == nil {
				r = haObject(st["raft_info"])
			}
			count := 0
			entries, _ := r["members"].([]any)
			for _, member := range entries {
				row := haObject(member)
				name := haText(row["id"])
				other := states[name]
				if row["voter"] == true && !slices.Contains(targets, name) && other["storage_healthy"] == true && other["cluster_id"] == id && haObject(other["raft_info"])["recovering"] != true {
					count++
				}
			}
			needed := haNumber(r["required"])
			note := fmt.Sprintf("%s · 目标停机后预计剩余 %d 个可联系投票节点，多数派要求 %d", id, count, needed)
			if needed == 0 || uint64(count) < needed {
				note += " · 可能失去多数派"
				risk = true
			}
			if slices.Contains(targets, identity.Master) {
				note += " · 建议先转移领导权"
				risk = true
			}
			notes = append(notes, note)
		}
		for _, n := range members {
			member := states[n]
			if member == nil || member["data_hash"] != st["data_hash"] || !haPublication(member) || member["revision"] != st["revision"] {
				risk = true
				notes = append(notes, id+" · "+n+" 的同步或解析发布未确认")
			}
		}
	}
	sort.Strings(notes)
	return notes, risk
}
func defaultPhase(a map[string]any) string {
	phase := haText(a["phase"])
	if phase == "" || phase == "done" {
		return "无进行中任务"
	}
	return phase
}
