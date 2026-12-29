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
		if node.Error != "" || node.Status == nil || node.Status["retired"] == true {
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
			var candidates []string
			members, candidates = haMembers(view.Nodes, mode, cluster)
			for oldKey, old := range c.managementKnown {
				if old.Mode == "unknown" && containsMember(candidates, old.Anchor) {
					delete(c.managementKnown, oldKey)
				}
			}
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
			if old.Mode == "unknown" && (containsMember(members, old.Anchor) || byName[old.Anchor].Status["retired"] == true || haModern(byName[old.Anchor].Status) && byName[old.Anchor].Status["mode"] == "raft") {
				delete(c.managementKnown, oldKey)
			}
		}
		c.managementKnown[key] = managementGroup{Key: key, Label: label, Anchor: anchor, Mode: mode, Cluster: cluster, Members: members}
	}
	for _, node := range c.Config.Backends {
		known := false
		for _, g := range view.Groups {
			if containsMember(g.Candidates, node.Name) {
				known = true
				break
			}
		}
		for _, group := range c.managementKnown {
			if containsMember(group.Members, node.Name) {
				known = true
				break
			}
		}
		if !known {
			// 只作为候选登记的 Raft 实例不形成新的管理对象。
			st := byName[node.Name].Status
			if st["mode"] == "raft" && haModern(st) {
				continue
			}
			key := model.Hash([]string{"unknown", node.Name})
			c.managementKnown[key] = managementGroup{Key: key, Label: node.Name, Anchor: node.Name, Mode: "unknown", Members: []string{node.Name}}
		}
	}
	groups := make([]managementGroup, 0, len(c.managementKnown))
	for _, identity := range c.managementKnown {
		group := identity
		haAuthority(&group, byName)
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
