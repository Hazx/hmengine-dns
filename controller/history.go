// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"hmengine-dns/controller/internal/platform"
)

// 已发布的 Sample、内部映射和事件不再修改；快照复制切片后可在锁外编码。
func (c *Controller) historyResponse(w http.ResponseWriter, r *http.Request, _ session) {
	c.metricsMu.RLock()
	history := make(map[string][]Sample, len(c.history))
	for node, samples := range c.history {
		history[node] = append([]Sample(nil), samples...)
	}
	events := append([]map[string]any(nil), c.events...)
	c.metricsMu.RUnlock()
	platform.JSON(w, http.StatusOK, map[string]any{"history": history, "events": events})
}

func (c *Controller) summaryResponse(w http.ResponseWriter, r *http.Request, _ session) {
	c.metricsMu.RLock()
	latest := make(map[string]Sample, len(c.history))
	for node, samples := range c.history {
		if len(samples) > 0 {
			latest[node] = samples[len(samples)-1]
		}
	}
	start := max(0, len(c.events)-10)
	events := append([]map[string]any{}, c.events[start:]...)
	alerts := make([]activeAlert, 0, len(c.alerts))
	for key, value := range c.alerts {
		alerts = append(alerts, activeAlert{alertKey: key, Value: value, Incident: c.incidents[key]})
	}
	c.metricsMu.RUnlock()
	sort.Slice(alerts, func(i, j int) bool {
		if alerts[i].Node == alerts[j].Node && alerts[i].Kind == alerts[j].Kind {
			return alerts[i].Source.ID < alerts[j].Source.ID
		}
		if alerts[i].Node == alerts[j].Node {
			return alerts[i].Kind < alerts[j].Kind
		}
		return alerts[i].Node < alerts[j].Node
	})
	platform.JSON(w, http.StatusOK, map[string]any{"now": time.Now().Unix(), "interval_ms": c.Config.Interval.Milliseconds(), "latest": latest, "events": events, "alerts": alerts, "cache_window": c.cacheWindowSummary(latest, time.Now()), "backup": c.backupSummary()})
}

type trendPoint struct {
	Time  time.Time `json:"time"`
	QPS   float64   `json:"qps"`
	Error string    `json:"error,omitempty"`
	Break bool      `json:"break_before,omitempty"`
}

func (c *Controller) trendResponse(w http.ResponseWriter, r *http.Request, _ session) {
	query := r.URL.Query()
	node := query.Get("node")
	all := query.Get("all") == "1"
	if query.Has("all") && (!all || query.Has("node")) {
		http.Error(w, "请指定 node 或 all=1", http.StatusBadRequest)
		return
	}
	if _, exists := c.node(node); !all && !exists {
		http.Error(w, "节点不存在", http.StatusNotFound)
		return
	}
	limit := 600
	if raw := query.Get("points"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 2 || value > 1200 {
			http.Error(w, "points 必须为 2 至 1200 的整数", http.StatusBadRequest)
			return
		}
		limit = value
	}
	to := time.Now()
	if raw := query.Get("to"); raw != "" {
		value, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			http.Error(w, "to 必须为 RFC3339 时间", http.StatusBadRequest)
			return
		}
		to = value
	}
	from := to.Add(-c.Config.Retention)
	if raw := query.Get("from"); raw != "" {
		value, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			http.Error(w, "from 必须为 RFC3339 时间", http.StatusBadRequest)
			return
		}
		from = value
	}
	if from.After(to) {
		http.Error(w, "from 不能晚于 to", http.StatusBadRequest)
		return
	}
	if query.Has("window") {
		if !all || query.Has("from") || query.Has("to") {
			http.Error(w, "window 仅支持全部节点的实时趋势", 400)
			return
		}
		duration, err := time.ParseDuration(query.Get("window"))
		if err != nil || duration <= 0 {
			http.Error(w, "无效的时间范围", 400)
			return
		}
		// 总览可用分钟汇总扩展到最近一天，原趋势接口保留原始采样窗口。
		if query.Get("overview") == "1" {
			duration = min(duration, 24*time.Hour)
		} else {
			duration = min(duration, c.Config.Retention)
		}
		c.dashboardResponse(w, r, to, duration, limit)
		return
	}
	if all {
		series := make(map[string][]trendPoint)
		for _, group := range [][]platform.Node{c.Config.Backends, c.Config.Gateways} {
			for _, n := range group {
				if r.Context().Err() != nil {
					return
				}
				series[n.Name], _ = c.nodeTrend(n.Name, from, to, limit)
			}
		}
		platform.JSON(w, http.StatusOK, map[string]any{"series": series, "interval_ms": c.Config.Interval.Milliseconds(), "from": from, "to": to})
		return
	}
	points, total := c.nodeTrend(node, from, to, limit)
	platform.JSON(w, http.StatusOK, map[string]any{"node": node, "points": points, "total": total, "downsampled": total > limit, "from": from, "to": to})
}

func (c *Controller) nodeTrend(node string, from, to time.Time, limit int) ([]trendPoint, int) {
	// CollectOnce 每轮发布新切片，已发布的历史只读，过滤和降采样均在锁外完成。
	c.metricsMu.RLock()
	snapshot := c.history[node]
	c.metricsMu.RUnlock()
	filtered := make([]trendPoint, 0, len(snapshot))
	for _, sample := range snapshot {
		if !sample.Time.Before(from) && !sample.Time.After(to) {
			point := trendPoint{Time: sample.Time, QPS: sample.QPS, Error: sample.Error}
			if n := len(filtered); n > 0 && c.Config.Interval > 0 {
				point.Break = sample.Time.Sub(filtered[n-1].Time) >= 2*c.Config.Interval
			}
			filtered = append(filtered, point)
		}
	}
	return sampleTrend(filtered, limit), len(filtered)
}

// 等宽采样桶优先保留异常，否则选择桶内 QPS 峰值。异常桶使折线中断。
func sampleTrend(points []trendPoint, limit int) []trendPoint {
	if len(points) <= limit {
		return points
	}
	result := make([]trendPoint, 0, limit)
	previous := -1
	for index := 0; index < limit; index++ {
		start, end := index*len(points)/limit, (index+1)*len(points)/limit
		selected := start
		for i := start + 1; i < end; i++ {
			if points[selected].Error == "" && (points[i].Error != "" || points[i].QPS > points[selected].QPS) {
				selected = i
			}
		}
		// 只传播两代表点之间的真实空档，不能把降采样后的时间间隔当成漏采。
		point := points[selected]
		for _, skipped := range points[previous+1 : selected] {
			point.Break = point.Break || skipped.Break
		}
		result = append(result, point)
		previous = selected
	}
	return result
}
