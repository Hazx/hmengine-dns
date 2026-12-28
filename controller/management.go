// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type managementGroup struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Anchor   string   `json:"anchor"`
	Mode     string   `json:"mode"`
	Cluster  string   `json:"cluster_id"`
	Members  []string `json:"members"`
	Master   string   `json:"master"`
	ReadNode string   `json:"read_node"`
	ReadOnly bool     `json:"read_only"`
	Reason   string   `json:"reason"`
}

func managementPath(path string) bool {
	switch path {
	case "/api/policies/query", "/api/policies/match", "/api/policies/compare", "/api/policies/check", "/api/policies/preview", "/api/policies/apply", "/api/policies/stats", "/api/views/query", "/api/views/preview", "/api/views/apply", "/api/views/check", "/api/views/match", "/api/views/compare", "/api/zones/query", "/api/zones/preview", "/api/zones/apply", "/api/zones/match", "/api/zones/check", "/api/routing/query", "/api/routing/preview", "/api/routing/apply", "/api/blocks/query", "/api/blocks/match", "/api/blocks/preview", "/api/blocks/apply", "/api/blocks/stats", "/api/common_records/query", "/api/common_records/preview", "/api/common_records/apply", "/api/records/query", "/api/records/preview", "/api/records/apply", "/api/state", "/api/preview", "/api/backup", "/api/backup/preview", "/api/backup/restore":
		return true
	}
	return false
}

func setManagementHeaders(w http.ResponseWriter, group managementGroup) {
	w.Header().Set("X-HM-Management-Key", group.Key)
	w.Header().Set("X-HM-Management-Master", group.Master)
	w.Header().Set("X-HM-Read-Only", strconv.FormatBool(group.ReadOnly))
	w.Header().Set("X-HM-Read-Reason", url.QueryEscape(group.Reason))
}

func (c *Controller) managementOptions(view synchronizationView) []managementGroup {
	c.managementMu.Lock()
	defer c.managementMu.Unlock()
	if c.managementKnown == nil {
		c.managementKnown = map[string]managementGroup{}
	}
	byName := map[string]syncNode{}
	for _, node := range view.Nodes {
		byName[node.Name] = node
	}
	for _, node := range view.Nodes {
		if node.Error != "" || node.Status == nil {
			continue
		}
		mode, _ := node.Status["mode"].(string)
		cluster, _ := node.Status["cluster_id"].(string)
		if mode == "" {
			mode = "standalone"
		}
		if mode != "standalone" && mode != "pair" && mode != "raft" {
			continue
		}
		key := model.Hash([]string{mode, cluster})
		members := []string{node.Name}
		label := cluster
		if mode == "standalone" {
			key = model.Hash([]string{mode, node.Name})
			label = node.Name
		} else {
			memberSet := map[string]bool{node.Name: true}
			for _, candidate := range view.Nodes {
				if candidate.Error != "" || candidate.Status["mode"] != mode || candidate.Status["cluster_id"] != cluster {
					continue
				}
				memberSet[candidate.Name] = true
				if list, ok := candidate.Status["members"].([]any); ok {
					for _, value := range list {
						if name, ok := value.(string); ok {
							memberSet[name] = true
						}
					}
				}
			}
			members = nil
			for name := range memberSet {
				members = append(members, name)
			}
			sort.Strings(members)
		}
		if label == "" {
			label = node.Name
		}
		if mode == "pair" {
			label += " · 主备"
		}
		if mode == "raft" {
			label += " · Raft"
		}
		anchor := node.Name
		for _, name := range members {
			if c.isBackend(name) {
				anchor = name
				break
			}
		}
		for oldKey, old := range c.managementKnown {
			if old.Mode == "unknown" && containsMember(members, old.Anchor) {
				delete(c.managementKnown, oldKey)
			}
		}
		c.managementKnown[key] = managementGroup{Key: key, Label: label, Anchor: anchor, Mode: mode, Cluster: cluster, Members: members}
	}
	for _, node := range c.Config.Backends {
		known := false
		for _, group := range c.managementKnown {
			if containsMember(group.Members, node.Name) {
				known = true
				break
			}
		}
		if !known {
			key := model.Hash([]string{"unknown", node.Name})
			c.managementKnown[key] = managementGroup{Key: key, Label: node.Name, Anchor: node.Name, Mode: "unknown", Members: []string{node.Name}}
		}
	}
	groups := make([]managementGroup, 0, len(c.managementKnown))
	for _, identity := range c.managementKnown {
		group := identity
		group.Master = ""
		group.ReadNode = ""
		group.ReadOnly = true
		group.Reason = "没有可用后端，无法读取公共配置"
		masters := map[string]bool{}
		for _, name := range group.Members {
			node := byName[name]
			if node.Error != "" || node.Status == nil {
				continue
			}
			if !sameManagementGroup(group, node) {
				group.Reason = "后端归属发生变化，请核对节点配置"
				continue
			}
			if group.ReadNode == "" {
				group.ReadNode = name
			}
			master, _ := node.Status["master"].(string)
			if group.Mode == "standalone" {
				master = name
			}
			if group.Mode == "pair" {
				ha, _ := node.Status["ha"].(map[string]any)
				master, _ = ha["primary"].(string)
			}
			if master != "" {
				masters[master] = true
			}
		}
		if len(masters) == 1 {
			for master := range masters {
				group.Master = master
			}
		}
		if group.ReadNode != "" {
			group.Reason = "主节点不可用，当前仅查看可用节点的数据"
		}
		if len(masters) > 1 {
			group.Reason = "主节点身份尚未确认，当前仅允许查看数据"
		}
		if group.Master != "" && containsMember(group.Members, group.Master) {
			node := byName[group.Master]
			if node.Error == "" && node.Status != nil && sameManagementGroup(group, node) {
				group.ReadNode = group.Master
				group.ReadOnly = false
				group.Reason = ""
				if group.Mode == "pair" {
					ha, _ := node.Status["ha"].(map[string]any)
					readOnly, ok := ha["read_only"].(bool)
					if !ok || readOnly {
						group.ReadOnly = true
						group.Reason, _ = ha["reason"].(string)
						if group.Reason == "" {
							group.Reason = "后端当前只读"
						}
					}
				}
				if healthy, ok := node.Status["storage_healthy"].(bool); ok && !healthy {
					group.ReadOnly = true
					group.Reason = "主节点业务存储异常"
				}
			}
		}
		if group.Mode == "unknown" {
			group.ReadOnly = true
			group.Reason = "无法确认后端所属管理对象，请检查节点连接"
		}
		groups = append(groups, group)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Label == groups[j].Label {
			return groups[i].Key < groups[j].Key
		}
		return groups[i].Label < groups[j].Label
	})
	return groups
}

func containsMember(members []string, name string) bool {
	for _, member := range members {
		if member == name {
			return true
		}
	}
	return false
}

func sameManagementGroup(group managementGroup, node syncNode) bool {
	mode, _ := node.Status["mode"].(string)
	if mode == "" {
		mode = "standalone"
	}
	if group.Mode == "standalone" {
		return mode == "standalone" && node.Name == group.Anchor
	}
	return mode == group.Mode && node.Status["cluster_id"] == group.Cluster
}

func (c *Controller) managementTarget(ctx context.Context, anchor string, write bool, key string) (managementGroup, platform.Node, error) {
	if !c.isBackend(anchor) {
		return managementGroup{}, platform.Node{}, errors.New("请选择已纳管的后端管理对象")
	}
	groups := c.managementOptions(c.synchronizationSnapshot(ctx, write))
	for _, group := range groups {
		if !containsMember(group.Members, anchor) || key != "" && key != group.Key {
			continue
		}
		if write && group.ReadOnly {
			return group, platform.Node{}, errors.New(group.Reason)
		}
		target := group.ReadNode
		if write {
			target = group.Master
		}
		if target == "" {
			return group, platform.Node{}, errors.New(group.Reason)
		}
		node, ok := c.node(target)
		if !ok || !c.isBackend(target) || !containsMember(group.Members, node.Name) {
			return group, platform.Node{}, errors.New("主节点未在当前管理对象中纳管")
		}
		return group, node, nil
	}
	return managementGroup{}, platform.Node{}, errors.New("管理对象不可用，请刷新后重试")
}
