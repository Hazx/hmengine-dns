// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"sync"
	"time"

	"hmengine-dns/controller/internal/platform"
)

type syncNode struct {
	Name   string         `json:"name"`
	Status map[string]any `json:"status,omitempty"`
	Error  string         `json:"error,omitempty"`
}
type syncGroup struct {
	Master     string   `json:"master,omitempty"`
	Writable   bool     `json:"writable"`
	Reason     string   `json:"reason,omitempty"`
	Modern     bool     `json:"modern"`
	Candidates []string `json:"candidates,omitempty"`
	ID         string   `json:"id"`
	Mode       string   `json:"mode"`
	Nodes      []string `json:"nodes"`
	State      string   `json:"state"`
	Revision   uint64   `json:"revision"`
}
type synchronizationView struct {
	Time       time.Time         `json:"time"`
	Interval   int64             `json:"interval_ms"`
	Nodes      []syncNode        `json:"nodes"`
	Groups     []syncGroup       `json:"groups"`
	Management []managementGroup `json:"management"`
}

func (c *Controller) synchronization(w http.ResponseWriter, r *http.Request, _ session) {
	view := c.synchronizationSnapshot(r.Context(), false)
	view.Management = c.managementOptions(view)
	platform.JSON(w, 200, view)
}

func (c *Controller) synchronizationSnapshot(parent context.Context, force bool) synchronizationView {
	for {
		if parent.Err() != nil {
			return synchronizationView{Time: time.Now(), Interval: c.Config.SyncInterval.Milliseconds()}
		}
		c.syncMu.Lock()
		version := c.syncVersion.Load()
		if !force && !c.syncAt.IsZero() && time.Since(c.syncAt) < c.Config.SyncInterval && c.syncSampleVersion == version {
			view := c.syncView
			c.syncMu.Unlock()
			return view
		}
		flight := c.syncFlight
		if flight == nil {
			flight = &syncSample{done: make(chan struct{}), version: version}
			c.syncFlight = flight
			go c.sampleBackends(flight)
		}
		c.syncMu.Unlock()
		select {
		case <-parent.Done():
			return synchronizationView{Time: time.Now(), Interval: c.Config.SyncInterval.Milliseconds()}
		case <-flight.done:
			if flight.version == c.syncVersion.Load() {
				return flight.view
			}
		}
	}
}

type syncSample struct {
	version uint64
	done    chan struct{}
	view    synchronizationView
}

// 请求取消只停止自己的等待，公共采样的生命周期由独立超时约束。
func (c *Controller) sampleBackends(flight *syncSample) {
	ctx, cancel := context.WithTimeout(context.Background(), c.Config.SyncTimeout)
	defer cancel()
	view := synchronizationView{Time: time.Now(), Interval: c.Config.SyncInterval.Milliseconds(), Nodes: make([]syncNode, len(c.Config.Backends))}
	var workers sync.WaitGroup
	slots := make(chan struct{}, 16)
	for i, node := range c.Config.Backends {
		workers.Add(1)
		go func(i int, node platform.Node) {
			defer workers.Done()
			value := syncNode{Name: node.Name}
			defer func() { view.Nodes[i] = value }()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				value.Error = ctx.Err().Error()
				return
			}
			code, raw, err := c.call(ctx, node, "GET", "/api/status", nil, nil)
			if err != nil {
				value.Error = err.Error()
				return
			}
			if code != 200 {
				value.Error = fmt.Sprintf("节点状态接口返回 %d", code)
				return
			}
			if err = json.Unmarshal(raw, &value.Status); err != nil {
				value.Error = err.Error()
				return
			}
			if e := c.checkIdentity(node.Name, value.Status); e != nil {
				value.Error = e.Error()
				value.Status = nil
			}
		}(i, node)
	}
	workers.Wait()
	view.Groups = groupSynchronization(view.Nodes)
	c.syncMu.Lock()
	flight.view = view
	c.syncAt = time.Now()
	c.syncView = view
	c.syncSampleVersion = flight.version
	c.syncFlight = nil
	close(flight.done)
	c.syncMu.Unlock()
}
func groupSynchronization(nodes []syncNode) []syncGroup {
	byName := map[string]syncNode{}
	for _, node := range nodes {
		byName[node.Name] = node
	}
	groups := []syncGroup{}
	seen := map[string]bool{}
	for _, node := range nodes {
		if node.Error != "" || node.Status == nil || node.Status["retired"] == true {
			continue
		}
		mode, _ := node.Status["mode"].(string)
		cluster, _ := node.Status["cluster_id"].(string)
		if mode == "" {
			mode = "standalone"
		}
		key := mode + ":" + cluster
		if mode == "standalone" {
			key += "/" + node.Name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		members := []string{node.Name}
		var candidates []string
		if mode != "standalone" {
			members, candidates = haMembers(nodes, mode, cluster)
		}
		group := syncGroup{ID: cluster, Mode: mode, Nodes: members, Candidates: candidates, State: "synced"}
		var hash string
		for _, name := range members {
			value, ok := byName[name]
			if !ok || value.Status == nil && value.Error == "" {
				group.State = "unknown"
				break
			}
			if value.Error != "" {
				group.State = "offline"
				break
			}
			if value.Status["cluster_id"] != cluster || value.Status["mode"] != mode {
				group.State = "conflict"
				break
			}
			digest, _ := value.Status["data_hash"].(string)
			revision, _ := value.Status["revision"].(float64)
			if hash == "" {
				hash = digest
				group.Revision = uint64(revision)
			} else if digest != hash || uint64(revision) != group.Revision {
				group.State = "syncing"
			}
			if digest == "" {
				group.State = "unknown"
				break
			}
			if mode == "raft" && value.Status["master"] == "" {
				group.State = "checking"
			}
			if ha, ok := value.Status["ha"].(map[string]any); ok {
				state, _ := ha["sync"].(string)
				switch state {
				case "offline":
					group.State = "offline"
				case "conflict":
					group.State = "conflict"
				case "error":
					group.State = "error"
				case "switching", "checking":
					group.State = "checking"
				case "syncing":
					if group.State == "synced" {
						group.State = "syncing"
					}
				}
				if group.State == "offline" || group.State == "conflict" || group.State == "error" {
					break
				}
			}
		}
		haSynchronization(&group, byName)
		groups = append(groups, group)
	}
	known := map[string]bool{}
	for _, g := range groups {
		for _, name := range g.Nodes {
			known[name] = true
		}
		for _, name := range g.Candidates {
			known[name] = true
		}
	}
	for _, node := range nodes {
		if known[node.Name] || node.Status["retired"] == true {
			continue
		}
		if node.Error != "" || node.Status == nil {
			state := "unknown"
			if node.Error != "" {
				state = "offline"
			}
			groups = append(groups, syncGroup{ID: node.Name, Nodes: []string{node.Name}, State: state})
		}
	}
	return groups
}
