// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net/http"
	"sort"
	"time"

	"hmengine-dns/controller/internal/platform"
)

type chartPoint struct {
	Time    int64   `json:"t"`
	Value   float64 `json:"v,omitempty"`
	Missing bool    `json:"missing,omitempty"`
	Break   bool    `json:"break_before,omitempty"`
}
type chartSeries struct {
	Points   []chartPoint `json:"points"`
	Current  *float64     `json:"current"`
	Average  *float64     `json:"average"`
	Peak     *float64     `json:"peak"`
	PeakTime int64        `json:"peak_time"`
}

func (c *Controller) dashboardResponse(w http.ResponseWriter, r *http.Request, to time.Time, duration time.Duration, limit int) {
	from := to.Add(-duration)
	report, quality, minutes := c.windowStats(from, to, limit)
	charts := map[string]map[string]chartSeries{"qps": {}}
	if r.URL.Query().Get("overview") != "1" {
		charts["hit"] = map[string]chartSeries{}
		charts["latency"] = map[string]chartSeries{}
	}
	for _, group := range [][]platform.Node{c.Config.Backends, c.Config.Gateways} {
		for _, node := range group {
			if r.Context().Err() != nil {
				return
			}
			c.metricsMu.RLock()
			samples := c.history[node.Name]
			c.metricsMu.RUnlock()
			step := c.Config.Interval
			if duration > c.Config.Retention {
				samples = minutes[node.Name]
				step = max(step, time.Minute)
			}
			first := sort.Search(len(samples), func(i int) bool { return !samples[i].Time.Before(from) })
			last := sort.Search(len(samples), func(i int) bool { return samples[i].Time.After(to) })
			for kind, series := range charts {
				if kind == "hit" && c.isBackend(node.Name) {
					continue
				}
				series[node.Name] = chartSamples(samples[first:last], kind, limit, step)
			}
		}
	}
	charts["quality"] = quality
	platform.JSON(w, 200, map[string]any{"report": report, "charts": charts, "from": from, "to": to, "window_ms": duration.Milliseconds(), "interval_ms": c.Config.Interval.Milliseconds(), "retention_ms": c.Config.Retention.Milliseconds()})
}

// 统计在降采样之前计算。QPS 按时长加权，命中率按请求量加权，延迟取各有效区间 P95 上界的均值。
func chartSamples(samples []Sample, kind string, limit int, interval time.Duration) chartSeries {
	size := min(len(samples), limit)
	out := chartSeries{Points: make([]chartPoint, 0, size)}
	var total, weight, peak, current float64
	gap := false
	for i := 0; i < size; i++ {
		first, end := i*len(samples)/size, (i+1)*len(samples)/size
		point := chartPoint{Time: samples[first].Time.UnixMilli(), Missing: true}
		var sum, weights float64
		for k := first; k < end; k++ {
			s := &samples[k]
			v, w := s.QPS, s.elapsed
			valid := s.Error == "" && !s.RateMissing
			switch kind {
			case "hit":
				if s.HitPercent == nil {
					valid = false
				} else {
					v, w = *s.HitPercent, s.requests
				}
			case "latency":
				if s.P95 == nil {
					valid = false
				} else {
					v, w = *s.P95, 1
				}
			}
			if k > 0 && interval > 0 && s.Time.Sub(samples[k-1].Time) >= 2*interval {
				gap = true
			}
			if !valid || w <= 0 {
				gap = true
				continue
			}
			total += v * w
			weight += w
			if out.Peak == nil || v > peak {
				peak = v
				out.Peak = &peak
				out.PeakTime = s.Time.UnixMilli()
			}
			if k == len(samples)-1 {
				current = v
				out.Current = &current
			}
			if kind == "hit" {
				sum += v * w
				weights += w
			}
			if point.Missing || kind == "hit" || v > point.Value {
				point.Time = s.Time.UnixMilli()
				point.Value = v
				point.Missing = false
				point.Break = point.Break || gap
				gap = false
			}
		}
		if weights > 0 {
			point.Value = sum / weights
		}
		out.Points = append(out.Points, point)
	}
	if weight > 0 {
		avg := total / weight
		out.Average = &avg
	}
	return out
}
