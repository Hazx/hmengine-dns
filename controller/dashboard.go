// Copyright (c) 2026-2027 Hazx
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
				line := chartSamples(samples[first:last], kind, limit, step)
				if last > first && step > 0 && to.Sub(samples[last-1].Time) >= 2*step {
					line.Current = nil
				}
				series[node.Name] = line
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
	// 相邻输出点之间只要有缺采就断线，即使缺采点本身未被选中。
	type candidate struct {
		chartPoint
		segment int
	}
	segment, previous := 0, 0
	emit := func(p candidate) {
		p.Break = previous != p.segment
		out.Points = append(out.Points, p.chartPoint)
		previous = p.segment
	}
	pair := len(samples) > size && size >= 2 && (kind == "qps" || kind == "quality")
	// 奇数预算先保留起点，剩余预算按完整的高低点对分配。
	anchor := 0
	if pair {
		anchor = size % 2
	}
	for i := 0; i < size; {
		n := 1
		first, end := i*len(samples)/size, (i+1)*len(samples)/size
		// 总览的两个趋势图按时间先后保留桶内高低点。命中率仍按请求量加权。
		if i < anchor {
			end = 1
		} else if pair {
			n = 2
			first = anchor + (i-anchor)*(len(samples)-anchor)/(size-anchor)
			end = anchor + (i+n-anchor)*(len(samples)-anchor)/(size-anchor)
		}
		i += n
		point := candidate{chartPoint: chartPoint{Time: samples[first].Time.UnixMilli(), Missing: true}, segment: segment}
		low := point
		validCount := 0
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
				segment++
			}
			if !valid || w <= 0 {
				segment++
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
			validCount++
			value := candidate{chartPoint{Time: s.Time.UnixMilli(), Value: v}, segment}
			if point.Missing || kind == "hit" || v > point.Value {
				point = value
			}
			if n == 2 && (low.Missing || v <= low.Value) {
				low = value
			}
		}
		if weights > 0 {
			point.Value = sum / weights
		}
		if n == 2 {
			if validCount < 2 {
				// 桶内只有一个有效点或全部缺失，另一端保留缺采标记。
				low = candidate{chartPoint: chartPoint{Time: samples[first].Time.UnixMilli(), Missing: true}, segment: previous}
				if low.Time == point.Time {
					low.Time = samples[end-1].Time.UnixMilli()
					low.segment = segment
				}
			}
			if low.Time < point.Time {
				point, low = low, point
			}
			emit(point)
			point = low
		}
		emit(point)
	}
	if weight > 0 {
		avg := total / weight
		out.Average = &avg
	}
	return out
}
