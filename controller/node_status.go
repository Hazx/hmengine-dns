// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"

	"hmengine-dns/controller/internal/platform"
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
		out["live"], out["live_at"] = c.refreshNodes(r.Context())
	}
	platform.JSON(w, 200, out)
}

type liveSample struct {
	done       chan struct{}
	generation uint64
}

func (c *Controller) refreshNodes(ctx context.Context) (map[string]map[string]any, time.Time) {
	m := &c.nodeOps
	for ctx.Err() == nil {
		m.refresh.Lock()
		if !m.freshAt.IsZero() && time.Since(m.freshAt) < 500*time.Millisecond {
			data, at := m.fresh, m.freshAt
			m.refresh.Unlock()
			return data, at
		}
		doing := m.flight
		if doing == nil {
			doing = &liveSample{done: make(chan struct{}), generation: m.refreshGen}
			m.flight = doing
			go func() {
				work, stop := context.WithTimeout(context.Background(), c.Config.RPC.ReadTimeout)
				defer stop()
				data := c.liveNodes(work)
				m.refresh.Lock()
				if doing.generation == m.refreshGen {
					m.fresh = data
					m.freshAt = time.Now()
				}
				m.flight = nil
				close(doing.done)
				m.refresh.Unlock()
			}()
		}
		m.refresh.Unlock()
		select {
		case <-ctx.Done():
			return nil, time.Time{}
		case <-doing.done:
		}
	}
	return nil, time.Time{}
}
