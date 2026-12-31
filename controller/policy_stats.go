// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"hmengine-dns/controller/internal/model"
	"net/url"
	"strconv"
	"sync"
	"time"
)

type policyProbe struct {
	Minutes int
	ID      string
	Sync    bool
}
type policyNode struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Failure  string `json:"failure,omitempty"`
	Version  string `json:"version,omitempty"`
	Schema   int    `json:"schema"`
	Revision uint64 `json:"revision"`
	Checked  int64  `json:"checked"`
	Online   bool   `json:"online"`
}
type policyReport struct {
	Backends []policyNode      `json:"backends"`
	Gateways []json.RawMessage `json:"gateways"`
	Ready    bool              `json:"ready"`
}

func needsPolicySchema(path string, body []byte) bool {
	if path == "/api/policies/apply" {
		return true
	}
	if path != "/api/backup/restore" {
		return false
	}
	var v struct{ Backup model.Backup }
	if json.Unmarshal(body, &v) != nil {
		return true
	}
	if v.Backup.State.SourceDefault != "" {
		return true
	}
	for _, p := range v.Backup.State.Policies {
		if p.ID != "" {
			return true
		}
	}
	return false
}

// 兼容性只检查协议能力。写入不等待备节点或网关切换到新策略版本。
func (c *Controller) policyReport(ctx context.Context, group managementGroup, q policyProbe, force bool) policyReport {
	v := c.synchronizationSnapshot(ctx, force)
	report := policyReport{Ready: len(group.Members) > 0, Gateways: make([]json.RawMessage, len(c.Config.Gateways))}
	for _, name := range group.Members {
		x := policyNode{Name: name, Kind: "backend", Checked: v.Time.Unix(), Failure: "未取得节点状态"}
		for _, n := range v.Nodes {
			if n.Name != name || n.Error != "" || !sameManagementGroup(group, n) {
				continue
			}
			x.Online = true
			x.Failure = ""
			x.Version, _ = n.Status["policy_version"].(string)
			rev, _ := n.Status["revision"].(float64)
			x.Revision = uint64(rev)
			schema, _ := n.Status["policy_schema"].(float64)
			x.Schema = int(schema)
		}
		if x.Schema != 1 {
			report.Ready = false
		}
		report.Backends = append(report.Backends, x)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	path := "/api/policies/stats?cluster_id=" + url.QueryEscape(group.Cluster) + "&minutes=" + strconv.Itoa(q.Minutes) + "&id=" + url.QueryEscape(q.ID)
	if q.Sync {
		path += "&sync=1"
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	var mu sync.Mutex
	budget := 12 << 20
	for i, node := range c.Config.Gateways {
		wg.Add(1)
		go func() {
			defer wg.Done()
			failed, _ := json.Marshal(map[string]any{"gateway": node.Name, "failure": "未取得网关策略状态", "unavailable": true})
			report.Gateways[i] = failed
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			code, raw, e := c.call(ctx, node, "GET", path, nil, nil)
			var header struct {
				Schema  int
				Gateway string
				Cluster string `json:"cluster_id"`
			}
			if e != nil || code != 200 || json.Unmarshal(raw, &header) != nil || header.Schema != 1 || header.Gateway != node.Name || header.Cluster != group.Cluster {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if len(raw) <= budget {
				budget -= len(raw)
				report.Gateways[i] = raw
			}
		}()
	}
	wg.Wait()
	for _, raw := range report.Gateways {
		var v struct{ Schema int }
		if json.Unmarshal(raw, &v) != nil || v.Schema != 1 {
			report.Ready = false
		}
	}
	return report
}
