// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

type forwardAlert struct {
	P95          *float64 `json:"p95_ms,omitempty"`
	Overflow     *float64 `json:"over_ms,omitempty"`
	Samples      int      `json:"samples"`
	SlowFailures int      `json:"slow_failures,omitempty"`
	CriticalMS   float64  `json:"critical_ms,omitempty"`
	Backends     []string `json:"backends,omitempty"`
}

// 仅统计下界达到阈值的开区间，粗粒度桶跨越阈值时不据此升级告警。
func aboveLimit(bounds, current, prev []float64, limit float64) float64 {
	if len(current) != len(bounds)+1 || prev != nil && len(prev) != len(current) {
		return 0
	}
	var slow float64
	for i, v := range current {
		if prev != nil {
			v -= prev[i]
		}
		if v < 0 {
			return 0
		}
		if i > 0 && bounds[i-1] >= limit {
			slow += v
		}
	}
	return slow
}

func (c *Controller) observeForward(node string, state *pathState, current, prev pathSample, total float64) {
	cfg := &c.Config
	upper, overflow := current.quantile(prev.latencyHistogram, total)
	value := forwardAlert{P95: upper, Overflow: overflow, Samples: int(total)}
	// P95 超限等价于超过 5% 的样本落入慢桶。转发总数包括合并等待者，不按后端尝试次数计数。
	exceeds := func(ms float64) bool { return aboveLimit(current.bounds, current.counts, prev.counts, ms)*20 > total }
	high := exceeds(cfg.ForwardLatency)
	if total >= float64(cfg.ForwardMinSamples) && exceeds(cfg.ForwardCritical) {
		state.criticalPeriods = min(state.criticalPeriods+1, cfg.ForwardCriticalConsecutive)
	} else {
		state.criticalPeriods = 0
	}
	// 失败与严重延迟必须来自同一次请求，不能直接拼接节点总错误率与周期 P95。
	if len(prev.failedCounts) > 0 {
		value.SlowFailures = int(aboveLimit(current.bounds, current.failedCounts, prev.failedCounts, cfg.ForwardCritical))
	}
	if value.SlowFailures > 0 {
		value.CriticalMS = cfg.ForwardCritical
		for backend, counts := range current.servfailCounts {
			if aboveLimit(current.bounds, counts, prev.servfailCounts[backend], cfg.ForwardCritical) > 0 {
				value.Backends = append(value.Backends, backend)
			}
		}
		slices.Sort(value.Backends)
	}
	critical := value.SlowFailures > 0 || state.criticalPeriods >= cfg.ForwardCriticalConsecutive
	c.advance(node, pathSource{Path: "forward"}, &state.latency, "forward_latency", high || critical, critical, value)
}

// 每轮采集结束后只标记有失败转发证据的关联事件。原始事件及各自的恢复状态仍独立保留。
func (c *Controller) linkForwardEvents(round time.Time) {
	errorsByNode := make(map[string]int)
	var triggers []int
	for i := len(c.events) - 1; i >= 0; i-- {
		event := c.events[i]
		at, ok := event["time"].(time.Time)
		if !ok || at.Before(round) {
			break
		}
		switch event["kind"] {
		case "dns_error_rate":
			errorsByNode[event["node"].(string)] = i
		case "forward_latency_critical":
			if v, ok := event["value"].(forwardAlert); ok && v.SlowFailures > 0 {
				triggers = append(triggers, i)
			}
		}
	}
	for _, index := range triggers {
		event := c.events[index]
		node := event["node"].(string)
		value := event["value"].(forwardAlert)
		group := []int{index}
		for _, member := range append([]string{node}, value.Backends...) {
			if i, ok := errorsByNode[member]; ok {
				group = append(group, i)
				delete(errorsByNode, member)
			}
		}
		if len(group) < 2 {
			continue
		}
		if c.incidents == nil {
			c.incidents = make(map[alertKey]string)
		}
		id := fmt.Sprintf("%d/%s", round.UnixNano(), node)
		for _, i := range group {
			// 只读 API 可能已经取得原事件的快照。
			item := maps.Clone(c.events[i])
			item["incident"] = id
			c.events[i] = item
			if j := c.journal; j != nil {
				// 待写队列还包含停止监测等内部操作，不能按最近事件的下标定位。
				for at := len(j.pending) - 1; at >= 0; at-- {
					row := j.pending[at]
					if row["time"] == item["time"] && row["node"] == item["node"] && row["kind"] == item["kind"] && row["retired"] != true {
						j.pending[at] = item
						break
					}
				}
			}
			src, _ := item["source"].(pathSource)
			key := alertKey{Node: item["node"].(string), Kind: item["kind"].(string), Source: src}
			if _, active := c.alerts[key]; active {
				c.incidents[key] = id
			}
		}
	}
}
