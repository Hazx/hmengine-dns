// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/backend/internal/model"
)

// 每个配置地址保留统计；停用项不参与拨号、引导刷新或告警采集。
func (e *Engine) buildRouting(i, old *Index) {
	i.upstreams = make(map[string]*upstreamGroup, len(i.State.Groups))
	i.groupCounters = make(map[string]*forwardCounter, len(i.State.Groups))
	i.counters = make(map[endpoint]*upstreamCounter)
	i.disabled = make(map[endpoint]bool)
	i.bootstrap = e.newBootstrap(i, old)
	for _, g := range i.State.Groups {
		var stat *forwardCounter
		if old != nil {
			stat = old.groupCounters[g.Name]
		}
		if stat == nil {
			stat = &forwardCounter{since: time.Now().Unix()}
		}
		i.groupCounters[g.Name] = stat
		for _, a := range g.Servers {
			i.counter(old, g.Name, "primary", a)
			if g.Disabled || slices.Contains(g.DisabledServers, a) {
				i.disabled[endpoint{g.Name, "primary", a}] = true
			}
		}
		for _, a := range g.FallbackServers {
			i.counter(old, g.Name, "fallback", a)
			if g.Disabled || slices.Contains(g.DisabledFallbackServers, a) {
				i.disabled[endpoint{g.Name, "fallback", a}] = true
			}
		}
		if g.Disabled {
			continue
		}
		active := g.Active()
		group := &upstreamGroup{config: active, bootstrap: i.bootstrap, monitor: stat}
		for _, a := range active.Servers {
			group.primaryStats = append(group.primaryStats, i.counters[endpoint{g.Name, "primary", a}])
		}
		for _, a := range active.FallbackServers {
			group.fallbackStats = append(group.fallbackStats, i.counters[endpoint{g.Name, "fallback", a}])
		}
		if old != nil {
			if prev := old.upstreams[g.Name]; prev != nil {
				before := prev.config
				if slices.Equal(before.Servers, active.Servers) && slices.Equal(before.FallbackServers, active.FallbackServers) {
					if prev.bootstrap == i.bootstrap && before.PrimaryTimeout == active.PrimaryTimeout && before.ServerTimeout == active.ServerTimeout && before.FallbackServerTimeout == active.FallbackServerTimeout {
						i.upstreams[g.Name] = prev
						continue
					}
					group.primary.Store(prev.primary.Load())
					group.fallback.Store(prev.fallback.Load())
				}
			}
		}
		i.upstreams[g.Name] = group
	}
}

// 每台后端按实际占用并发槽的转发计算请求和最终结果，合并等待者单独计数。
type forwardTotals struct {
	Requests     uint64 `json:"requests"`
	Attempts     uint64 `json:"attempts"`
	Retries      uint64 `json:"retries"`
	FallbackUses uint64 `json:"fallback_uses"`
	Recovered    uint64 `json:"recovered"`
	Failures     uint64 `json:"failures"`
	DurationUS   uint64 `json:"duration_us"`
}
type forwardMinute struct {
	minute int64
	forwardTotals
}
type forwardCounter struct {
	mu    sync.Mutex
	since int64
	slots map[int64]*forwardMinute
}

func (c *forwardCounter) observe(start time.Time, log forwardingLog, err error) {
	if c == nil {
		return
	}
	now := time.Now()
	minute := now.Unix() / 60
	slot := minute % windowMinutes
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.slots == nil {
		c.slots = make(map[int64]*forwardMinute)
	}
	m := c.slots[slot]
	if m == nil || m.minute != minute {
		m = &forwardMinute{minute: minute}
		c.slots[slot] = m
	}
	m.Requests++
	m.DurationUS += uint64(now.Sub(start).Microseconds())
	m.Attempts += log.attempts
	if log.attempts > 0 {
		m.Retries += log.attempts - 1
	}
	if log.fallback {
		m.FallbackUses++
		if err == nil {
			m.Recovered++
		}
	}
	if err != nil {
		m.Failures++
	}
}

type groupSnapshot struct {
	Group string `json:"group"`
	Since int64  `json:"since"`
	forwardTotals
}

func (c *forwardCounter) snapshot(group string, start, end int64) groupSnapshot {
	stats := groupSnapshot{Group: group, Since: max(start*60, c.since)}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.slots {
		if m.minute < start || m.minute > end {
			continue
		}
		stats.Requests += m.Requests
		stats.Attempts += m.Attempts
		stats.Retries += m.Retries
		stats.FallbackUses += m.FallbackUses
		stats.Recovered += m.Recovered
		stats.Failures += m.Failures
		stats.DurationUS += m.DurationUS
	}
	return stats
}

type pressureMinute struct {
	minute           int64
	peak             atomic.Int64
	rejected, merged atomic.Uint64
}
type upstreamPressure struct {
	window [windowMinutes]atomic.Pointer[pressureMinute]
}
type pressureReport struct {
	Inflight int    `json:"inflight"`
	Limit    int    `json:"limit"`
	Peak     int64  `json:"peak"`
	Rejected uint64 `json:"rejected"`
	Merged   uint64 `json:"merged"`
}

func (p *upstreamPressure) current() *pressureMinute {
	minute := time.Now().Unix() / 60
	slot := &p.window[minute%windowMinutes]
	for {
		m := slot.Load()
		if m != nil && m.minute == minute {
			return m
		}
		next := &pressureMinute{minute: minute}
		if slot.CompareAndSwap(m, next) {
			return next
		}
	}
}
func (p *upstreamPressure) observe(inflight int) {
	m := p.current()
	for old := m.peak.Load(); int64(inflight) > old; old = m.peak.Load() {
		if m.peak.CompareAndSwap(old, int64(inflight)) {
			return
		}
	}
}
func (e *Engine) readPressure(start, end int64) pressureReport {
	stats := pressureReport{Inflight: len(e.UpstreamSlots), Limit: cap(e.UpstreamSlots)}
	stats.Peak = int64(stats.Inflight)
	for j := range e.pressure.window {
		m := e.pressure.window[j].Load()
		if m == nil || m.minute < start || m.minute > end {
			continue
		}
		stats.Peak = max(stats.Peak, m.peak.Load())
		stats.Merged += m.merged.Load()
		stats.Rejected += m.rejected.Load()
	}
	return stats
}

type trendPoint struct {
	Time       int64                           `json:"time"`
	Requests   uint64                          `json:"requests"`
	Failures   uint64                          `json:"failures"`
	Timeouts   uint64                          `json:"timeouts"`
	DurationUS uint64                          `json:"duration_us"`
	Buckets    [len(upstreamBounds) + 1]uint64 `json:"buckets"`
}
type routingRow struct {
	endpoint
	ID       string `json:"id"`
	Disabled bool   `json:"disabled"`
	Since    int64  `json:"since"`
	upstreamSnapshot
	SuccessBuckets [len(upstreamBounds) + 1]uint64 `json:"success_buckets"`
	FailureCounts  map[string]uint64               `json:"failure_counts"`
	Trend          []*trendPoint                   `json:"trend,omitempty"`
}
type routingReport struct {
	Pool           map[string]any    `json:"pool"`
	Now            int64             `json:"now"`
	Minutes        int               `json:"minutes"`
	Revision       uint64            `json:"revision"`
	QueryTimeoutMS float64           `json:"query_timeout_ms"`
	Bounds         []int64           `json:"bounds_ms"`
	Rows           []routingRow      `json:"rows"`
	Groups         []groupSnapshot   `json:"groups"`
	Pressure       pressureReport    `json:"pressure"`
	Bootstrap      []bootstrapStatus `json:"bootstrap"`
}

// 旧分钟只读，只在锁内复制活动分钟。趋势分桶、合并和编码都在锁外进行。
func (c *upstreamCounter) readWindow(start, end, width int64) routingRow {
	row := routingRow{Since: max(c.since, start*60), FailureCounts: make(map[string]uint64)}
	c.mu.Lock()
	row.Details = c.details.snapshot((end - windowMinutes + 1) * 60)
	slots := make([]*upstreamMinute, 0, min(int(end-start+1), len(c.slots)))
	for _, m := range c.slots {
		if m.minute < start || m.minute > end {
			continue
		}
		if m.minute == c.latest {
			m = m.clone()
		}
		slots = append(slots, m)
	}
	c.mu.Unlock()
	var trend map[int64]*trendPoint
	if width > 0 {
		trend = make(map[int64]*trendPoint)
	}
	for _, m := range slots {
		row.Requests += m.Requests
		row.Failures += m.Failures
		row.Timeouts += m.Timeouts
		row.DurationUS += m.DurationUS
		row.FallbackUses += m.FallbackUses
		row.LastFailure = max(row.LastFailure, m.LastFailure)
		for j, v := range m.Buckets {
			row.Buckets[j] += v
			row.SuccessBuckets[j] += v
		}
		if m.failed != nil {
			for j, v := range m.failed.buckets {
				row.SuccessBuckets[j] -= v
			}
			for j, v := range m.failed.reasons {
				if v > 0 {
					row.FailureCounts[reasonLabels[j]] += v
				}
			}
		}
		if width == 0 {
			continue
		}
		t := m.minute / width * width * 60
		pt := trend[t]
		if pt == nil {
			pt = &trendPoint{Time: t}
			trend[t] = pt
			row.Trend = append(row.Trend, pt)
		}
		pt.Requests += m.Requests
		pt.Failures += m.Failures
		pt.Timeouts += m.Timeouts
		pt.DurationUS += m.DurationUS
		for j, v := range m.Buckets {
			pt.Buckets[j] += v
		}
	}
	sort.Slice(row.Trend, func(a, b int) bool { return row.Trend[a].Time < row.Trend[b].Time })
	return row
}

func (e *Engine) RoutingStats(minutes int, detail bool, filter ...string) any {
	switch minutes {
	case 15, 30, 60, 180, 360, 720, 1440:
	default:
		minutes = windowMinutes
	}
	now := time.Now().Unix()
	end := now / 60
	start := end - int64(minutes) + 1
	out := routingReport{Pool: e.pool.metrics(),
		Now: now, Minutes: minutes,
		QueryTimeoutMS: float64(e.Timeout) / float64(time.Millisecond), Bounds: upstreamBounds[:],
		Rows: []routingRow{}, Pressure: e.readPressure(start, end),
	}
	i := e.index.Load()
	if i == nil {
		return out
	}
	out.Revision = i.State.Revision
	out.Bootstrap = i.bootstrap.statuses(now)
	for _, g := range i.State.Groups {
		out.Groups = append(out.Groups, i.groupCounters[g.Name].snapshot(g.Name, start, end))
	}
	for _, key := range i.endpoints {
		id := model.Hash(key)
		if len(filter) != 0 && filter[0] != "" && id != filter[0] {
			continue
		}
		var width int64
		if detail {
			width = max(1, int64(minutes)/60)
		}
		row := i.counters[key].readWindow(start, end, width)
		if !detail {
			row.Details.Recent = nil
		}
		row.ID = id
		row.endpoint = key
		row.Disabled = i.disabled[key]
		out.Rows = append(out.Rows, row)
	}
	return out
}
