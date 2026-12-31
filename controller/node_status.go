// Copyright (c) 2026-2027 Hazx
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
	Break  bool           `json:"break_before,omitempty"`
}

type nodeTrendStats struct {
	Metric   string   `json:"metric"`
	Current  *float64 `json:"current"`
	Average  *float64 `json:"average"`
	Peak     *float64 `json:"peak"`
	PeakTime int64    `json:"peak_time"`
	Minimum  *float64 `json:"minimum"`
	MinTime  int64    `json:"min_time"`
	Stale    bool     `json:"stale"`
}

type nodeReading struct {
	at            int64
	value, weight float64 // 零权重表示缺采，零读数仍可有效。
	keep, gap     bool
}

// 对完整时段计算统计。只压缩绘图点，每个时间桶保留极值和一个缺采点。
// 同一桶内有多段缺采时，未保留的断点顺延到下一个输出点，不能跨缺口连线。
func summarizeNodeTrend(metric string, points []nodeReading, now, interval int64) nodeTrendStats {
	const limit = 600
	const buckets = (limit - 2) / 3
	out := nodeTrendStats{Metric: metric}
	if len(points) == 0 {
		return out
	}
	last := len(points) - 1
	out.Stale = interval > 0 && now-points[last].at >= 2*interval
	span := max(1, points[last].at-points[0].at+1)
	var total, weight, peak, low float64
	var minIdx, maxIdx, missing int
	bucket := int64(-1)
	flush := func() {
		for _, i := range []int{minIdx, maxIdx, missing} {
			if i >= 0 {
				points[i].keep = true
			}
		}
	}
	for i := range points {
		p := &points[i]
		p.keep = len(points) <= limit || i == 0 || i == last
		p.gap = i > 0 && interval > 0 && p.at-points[i-1].at >= 2*interval
		if b := (p.at - points[0].at) * buckets / span; b != bucket {
			if i > 0 {
				flush()
			}
			bucket, minIdx, maxIdx, missing = b, -1, -1, -1
		}
		if p.weight <= 0 {
			if missing < 0 {
				missing = i
			}
			continue
		}
		if minIdx < 0 || p.value < points[minIdx].value {
			minIdx = i
		}
		if maxIdx < 0 || p.value > points[maxIdx].value {
			maxIdx = i
		}
		if weight == 0 || p.value > peak {
			peak, out.PeakTime = p.value, p.at
		}
		if weight == 0 || p.value < low {
			low, out.MinTime = p.value, p.at
		}
		total += p.value * p.weight
		weight += p.weight
		if i == last && !out.Stale {
			current := p.value
			out.Current = &current
		}
	}
	flush()
	if weight > 0 {
		avg := total / weight
		out.Average, out.Peak, out.Minimum = &avg, &peak, &low
	}
	gap := false
	for i := range points {
		p := &points[i]
		gap = gap || p.gap
		if p.keep {
			p.gap = gap
			gap = false
		}
		if p.weight <= 0 {
			gap = true
		}
	}
	return out
}

func (c *Controller) collectControllerResources() {
	v := resourcePoint{Time: time.Now().UnixMilli(), Values: platform.Resources()}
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
			rows = append(rows, resourcePoint{Time: s.Time.UnixMilli(), Values: v})
		}
	}
	c.metricsMu.RUnlock()
	rows = slices.DeleteFunc(rows, func(p resourcePoint) bool { return p.Time < cut })
	metric := r.URL.Query().Get("metric")
	switch metric {
	case "cpu_percent", "rss_bytes", "heap_bytes", "goroutines", "gc_p95_us", "fd_count":
	default:
		metric = "heap_bytes"
	}
	points := make([]nodeReading, len(rows))
	for i, p := range rows {
		points[i].at = p.Time
		switch v := p.Values[metric].(type) {
		case float64, int, uint64, int64:
			points[i].value, points[i].weight = commNum(v), 1
		}
	}
	stats := summarizeNodeTrend(metric, points, now.UnixMilli(), c.Config.Interval.Milliseconds())
	samples := rows[:0]
	for i, p := range points {
		if p.keep {
			rows[i].Break = p.gap
			samples = append(samples, rows[i])
		}
	}
	out := map[string]any{"samples": samples, "stats": stats, "interval_ms": c.Config.Interval.Milliseconds(), "now": now.UnixMilli()}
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
