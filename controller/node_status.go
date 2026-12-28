// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

type resourcePoint struct {
	Time   int64          `json:"time"`
	Values map[string]any `json:"values"`
}

func (c *Controller) collectControllerResources() {
	v := resourcePoint{time.Now().UnixMilli(), platform.Resources()}
	c.metricsMu.Lock()
	defer c.metricsMu.Unlock()
	size := max(1, min(10000, int(c.Config.Retention/c.Config.Interval)))
	if len(c.nodeOps.local) >= size {
		c.nodeOps.local = c.nodeOps.local[len(c.nodeOps.local)-size+1:]
	}
	c.nodeOps.local = append(c.nodeOps.local, v)
}
func (c *Controller) nodeTrendData(w http.ResponseWriter, r *http.Request, _ session) {
	node := r.URL.Query().Get("node")
	minutes, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
	if minutes <= 0 || minutes > 1440 {
		minutes = 60
	}
	now := time.Now()
	cut := now.Add(-time.Duration(minutes) * time.Minute).UnixMilli()
	var rows []resourcePoint
	c.metricsMu.RLock()
	if node == "" {
		rows = slices.Clone(c.nodeOps.local)
	} else {
		for _, s := range c.history[node] {
			if s.Time.UnixMilli() < cut {
				continue
			}
			v, _ := s.Metrics["resources"].(map[string]any)
			if s.Error != "" {
				v = nil
			}
			rows = append(rows, resourcePoint{s.Time.UnixMilli(), v})
		}
	}
	c.metricsMu.RUnlock()
	rows = slices.DeleteFunc(rows, func(p resourcePoint) bool { return p.Time < cut })
	// 等距保留首尾和中间采样点，限制跨网络的历史明细。
	if len(rows) > 600 {
		compact := make([]resourcePoint, 0, 601)
		for i := 0; i < 600; i++ {
			compact = append(compact, rows[i*(len(rows)-1)/599])
		}
		rows = compact
	}
	out := map[string]any{"samples": rows, "interval_ms": c.Config.Interval.Milliseconds(), "now": now.UnixMilli()}
	if node == "" {
		out["resources"] = platform.Resources()
		out["build_id"] = platform.ProgramDigest()
		out["version"] = Version
	}
	platform.JSON(w, 200, out)
}
func (c *Controller) nodeSummary(w http.ResponseWriter, r *http.Request, _ session) {
	now := time.Now()
	latest := map[string]Sample{}
	success := map[string]time.Time{}
	c.metricsMu.RLock()
	for name, h := range c.history {
		if len(h) == 0 {
			continue
		}
		latest[name] = h[len(h)-1]
		for j := len(h) - 1; j >= 0; j-- {
			if h[j].Error == "" && h[j].Status != nil {
				success[name] = h[j].Time
				break
			}
		}
	}
	c.metricsMu.RUnlock()
	out := map[string]any{"latest": latest, "now": now.Unix(), "last_success": success, "interval_ms": c.Config.Interval.Milliseconds(), "controller_version": Version}
	if r.URL.Query().Get("fresh") == "1" {
		m := &c.nodeOps
		m.refresh.Lock()
		if time.Since(m.freshAt) > 500*time.Millisecond {
			m.fresh = c.liveNodes(r.Context())
			m.freshAt = time.Now()
		}
		out["live"] = m.fresh
		out["live_at"] = m.freshAt
		m.refresh.Unlock()
	}
	platform.JSON(w, 200, out)
}
func (c *Controller) startSwitch(name string, raw []byte, user session, confirmed string) (nodeOutcome, error) {
	var q struct {
		ID, Target string
		Force      bool
	}
	if !c.isBackend(name) || json.Unmarshal(raw, &q) != nil || q.ID == "" || len(q.ID) > 128 || q.Target != "" && q.Target != name {
		return nodeOutcome{}, errors.New("主备切换目标无效")
	}
	confirmed, _ = url.PathUnescape(confirmed)
	if q.Force && (q.Target == "" || confirmed != q.Target) {
		return nodeOutcome{}, errors.New("强制覆盖时请核对主节点名称")
	}
	row := nodeOutcome{IP: user.Remote, High: true, ID: q.ID, Name: name, Actor: user.User, Time: time.Now().UnixMilli(), Action: "switch", Result: "running", Details: "主备角色交接"}
	if q.Force {
		row.Details = "强制覆盖 · 保留 " + q.Target
	}
	if c.journal != nil {
		if old, e := c.nodeOutcome(row.ID); e == nil {
			if old.Name != name || old.Actor != row.Actor || old.Action != "switch" {
				return row, errors.New("操作 ID 已被占用")
			}
			return old, nil
		}
		if e := c.nodeLog(row); e != nil {
			return row, e
		}
	}
	return row, nil
}
