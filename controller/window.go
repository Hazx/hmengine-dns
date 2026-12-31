// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"maps"
	"slices"
	"sort"
	"time"
)

// 稀疏直方图仅保存有请求的桶，-1 表示超过最大有限边界。
type totals struct {
	Requests        float64  `json:"requests"`
	Failures        float64  `json:"failures"`
	Hits            float64  `json:"hits"`
	Refused         float64  `json:"refused"`
	Blocked         float64  `json:"blocked"`
	BlockedSeconds  float64  `json:"blocked_seconds,omitempty"`
	Stale           float64  `json:"stale"`
	Evictions       float64  `json:"evictions"`
	Completed       float64  `json:"completed"`
	Seconds         float64  `json:"seconds"`
	Samples         int      `json:"samples"`
	Average         *float64 `json:"average_ms"`
	P95             *float64 `json:"p95_ms"`
	Over            *float64 `json:"over_ms"`
	Partial         bool     `json:"partial,omitempty"`
	duration, upper float64
	buckets         map[float64]float64
}

func (t *totals) add(v *totals) {
	t.Requests += v.Requests
	t.Failures += v.Failures
	t.Hits += v.Hits
	t.Refused += v.Refused
	t.Blocked += v.Blocked
	t.BlockedSeconds += v.BlockedSeconds
	t.Stale += v.Stale
	t.Evictions += v.Evictions
	t.Completed += v.Completed
	t.Seconds += v.Seconds
	t.Samples += v.Samples
	t.duration += v.duration
	t.Partial = t.Partial || v.Partial
	if len(v.buckets) > 0 {
		if t.buckets == nil {
			t.buckets = make(map[float64]float64)
		}
		for k, n := range v.buckets {
			t.buckets[k] += n
		}
		t.upper = max(t.upper, v.upper)
	}
}
func (t *totals) distribution(h latencyHistogram, prev []float64) {
	for i, n := range h.counts {
		d := n - prev[i]
		if d <= 0 {
			continue
		}
		if t.buckets == nil {
			t.buckets = make(map[float64]float64)
		}
		k := -1.0
		if i < len(h.bounds) {
			k = h.bounds[i]
		}
		t.buckets[k] += d
		t.upper = h.bounds[len(h.bounds)-1]
		t.Completed += d
	}
}
func (t *totals) finish() {
	if t.Completed == 0 || t.Partial {
		return
	}
	avg := t.duration / t.Completed / 1000
	t.Average = &avg
	var sum float64
	for _, k := range slices.Sorted(maps.Keys(t.buckets)) {
		if k < 0 {
			continue
		}
		sum += t.buckets[k]
		if sum >= t.Completed*.95 {
			t.P95 = &k
			return
		}
	}
	t.Over = &t.upper
}
func upstreamDelta(cur, prev pathSample, success, failed float64) *totals {
	v := &totals{Requests: success + failed, Failures: failed, Samples: 1}
	if !cur.timed || !prev.timed || cur.duration < prev.duration {
		v.Partial = true
		return v
	}
	v.duration = cur.duration - prev.duration
	v.distribution(cur.latencyHistogram, prev.counts)
	if failed > 0 && len(cur.failedCounts) == len(cur.counts) && len(prev.failedCounts) == len(cur.counts) {
		v.distribution(latencyHistogram{cur.bounds, cur.failedCounts}, prev.failedCounts)
	}
	v.Partial = v.Completed != v.Requests
	return v
}

// 解析引擎只保留同一进程内相邻采样的有效差值，和趋势使用相同的分钟边界。
type engineWindow struct {
	Local     float64 `json:"local"`
	Authority float64 `json:"authority"`
	Wildcard  float64 `json:"wildcard"`
	CNAME     float64 `json:"cname"`
	NXDomain  float64 `json:"nxdomain"`
	NoData    float64 `json:"nodata"`
	Seconds   float64 `json:"seconds"`
}

func (m *engineWindow) add(v engineWindow) {
	m.Local += v.Local
	m.Authority += v.Authority
	m.Wildcard += v.Wildcard
	m.CNAME += v.CNAME
	m.NXDomain += v.NXDomain
	m.NoData += v.NoData
	m.Seconds += v.Seconds
}

func (m *engineWindow) observe(s, prev Sample) {
	cur, old := haObject(s.Metrics["engine"]), haObject(prev.Metrics["engine"])
	v := engineWindow{Seconds: s.elapsed}
	for _, field := range []struct {
		name string
		dst  *float64
	}{
		{"local", &v.Local}, {"authority", &v.Authority}, {"wildcard", &v.Wildcard},
		{"cname", &v.CNAME}, {"nxdomain", &v.NXDomain}, {"nodata", &v.NoData},
	} {
		a, ok := cur[field.name].(float64)
		b, prior := old[field.name].(float64)
		if !ok || !prior || a < b || b < 0 {
			return
		}
		*field.dst = a - b
	}
	m.add(v)
}

type minuteStats struct {
	engine engineWindow
	cache  *cachePeriod
	at     time.Time
	totals
	upstream map[pathSource]*totals
}

func (c *Controller) recordMinute(node string, s Sample, hist []Sample, h, last latencyHistogram) {
	if c.rollups == nil {
		c.rollups = map[string][]*minuteStats{}
	}
	rows := c.rollups[node]
	cut := s.Time.Add(-24 * time.Hour)
	for len(rows) > 0 && rows[0].at.Before(cut) {
		rows[0] = nil
		rows = rows[1:]
	}
	if len(rows) == 0 || rows[len(rows)-1].at.Unix()/60 != s.Time.Unix()/60 {
		rows = append(rows, &minuteStats{})
	}
	c.rollups[node] = rows
	m := rows[len(rows)-1]
	m.at = s.Time
	if !c.isBackend(node) {
		c.recordCache(node, s, m)
	}
	if s.RateMissing || len(hist) == 0 {
		return
	}
	prev := hist[len(hist)-1]
	m.Samples++
	m.Seconds += s.elapsed
	m.Requests += s.requests
	if c.isBackend(node) {
		m.engine.observe(s, prev)
	} else if v, ok := delta(s, prev, "blocked"); ok {
		m.Blocked += v
		m.BlockedSeconds += s.elapsed
	}
	for key, p := range map[string]*float64{"errors": &m.Failures, "cache_hits": &m.Hits, "stale": &m.Stale, "cache_evictions": &m.Evictions, "refused": &m.Refused} {
		if v, ok := delta(s, prev, key); ok {
			*p += v
		}
	}
	if us, ok := delta(s, prev, "duration_us"); ok {
		if _, ok := h.deltaCount(last); ok {
			m.duration += us
			m.distribution(h, last.counts)
		} else {
			m.Partial = true
		}
	} else {
		m.Partial = true
	}
	for src, p := range c.pathStates[node] {
		if src.Path != "upstream" || p.window == nil || p.window.Requests == 0 {
			continue
		}
		if m.upstream == nil {
			m.upstream = make(map[pathSource]*totals)
		}
		if m.upstream[src] == nil {
			m.upstream[src] = &totals{}
		}
		m.upstream[src].add(p.window)
	}
}

// 已结束的分钟不再写入。只在锁内复制当前分钟，统计和排序在锁外进行。
func (c *Controller) minuteSnapshot(node string, from, to time.Time) ([]*minuteStats, map[pathSource]string, string) {
	c.metricsMu.RLock()
	defer c.metricsMu.RUnlock()
	all := c.rollups[node]
	i := sort.Search(len(all), func(i int) bool { return !all[i].at.Before(from) })
	rows := slices.Clone(all[i:])
	if n := len(rows); n > 0 {
		last := rows[n-1]
		copy := &minuteStats{at: last.at, engine: last.engine, upstream: make(map[pathSource]*totals)}
		copy.add(&last.totals)
		if last.cache != nil {
			copy.cache = &cachePeriod{}
			copy.cache.add(last.cache)
		}
		for k, v := range last.upstream {
			u := &totals{}
			u.add(v)
			copy.upstream[k] = u
		}
		rows[n-1] = copy
	}
	status := map[pathSource]string{}
	hist := c.history[node]
	missing := len(hist) == 0 || hist[len(hist)-1].Error != "" || to.Sub(hist[len(hist)-1].Time) > 2*c.Config.Interval
	for src, p := range c.pathStates[node] {
		if src.Path != "upstream" || src.Tier == "bootstrap" {
			continue
		}
		switch {
		case missing || p.window == nil:
			status[src] = "missing"
		case p.failure.active != "" || p.latency.active == "upstream_latency_critical":
			status[src] = "bad"
		case p.latency.active != "":
			status[src] = "warn"
		default:
			status[src] = "good"
		}
	}
	// 主备与 Raft 按集群汇总，独立节点即使都使用 default 也分开显示。
	scope := ""
	for i := len(hist) - 1; i >= 0; i-- {
		if hist[i].Status == nil {
			continue
		}
		mode, _ := hist[i].Status["mode"].(string)
		cluster, _ := hist[i].Status["cluster_id"].(string)
		scope = "node/" + node
		if (mode == "pair" || mode == "raft") && cluster != "" {
			scope = mode + "/" + cluster
		}
		break
	}
	return rows, status, scope
}

type upstreamView struct {
	Scope string `json:"scope,omitempty"`
	pathSource
	totals
	States map[string]string `json:"states"`
}
type windowReport struct {
	Engine    map[string]engineWindow   `json:"engine"`
	Cache     map[string]map[string]any `json:"cache"`
	Nodes     map[string]*totals        `json:"nodes"`
	Clients   totals                    `json:"clients"`
	Upstreams []*upstreamView           `json:"upstreams"`
}
type qualityMinute struct {
	clients, remote totals
	at              time.Time
}

func (c *Controller) windowStats(from, to time.Time, limit int) (windowReport, map[string]chartSeries, map[string][]Sample) {
	report := windowReport{Engine: map[string]engineWindow{}, Cache: map[string]map[string]any{}, Nodes: map[string]*totals{}, Upstreams: []*upstreamView{}}
	type scopedSource struct {
		scope string
		pathSource
	}
	sources := map[scopedSource]*upstreamView{}
	quality := map[int64]*qualityMinute{}
	minutes := map[string][]Sample{}
	names := []string{}
	for _, n := range c.Config.Backends {
		names = append(names, n.Name)
	}
	for _, n := range c.Config.Gateways {
		names = append(names, n.Name)
	}
	for _, name := range names {
		backend := c.isBackend(name)
		series, states, scope := c.minuteSnapshot(name, from, to)
		if !backend {
			report.Cache[name] = cacheWindowReport(series, to)
		}
		for src, state := range states {
			if sources[scopedSource{scope, src}] == nil {
				sources[scopedSource{scope, src}] = &upstreamView{Scope: scope, pathSource: src, States: map[string]string{}}
			}
			sources[scopedSource{scope, src}].States[name] = state
		}
		t := &totals{}
		var engine engineWindow
		for _, m := range series {
			if m.at.After(to) {
				continue
			}
			t.add(&m.totals)
			engine.add(m.engine)
			id := m.at.Unix() / 60
			q := quality[id]
			if q == nil {
				q = &qualityMinute{}
				quality[id] = q
			}
			if m.at.After(q.at) {
				q.at = m.at
			}
			if !backend {
				q.clients.add(&m.totals)
			}
			for src, v := range m.upstream {
				if _, ok := states[src]; !ok {
					continue
				}
				sources[scopedSource{scope, src}].add(v)
				q.remote.add(v)
			}
			if to.Sub(from) > c.Config.Retention {
				v := m.totals
				v.finish()
				s := Sample{Time: m.at, elapsed: v.Seconds, requests: v.Requests, RateMissing: v.Seconds == 0, P95: v.P95}
				if v.Seconds > 0 {
					s.QPS = v.Requests / v.Seconds
				}
				if v.Requests > 0 {
					hit := 100 * v.Hits / v.Requests
					s.HitPercent = &hit
				}
				minutes[name] = append(minutes[name], s)
			}
		}
		t.finish()
		report.Nodes[name] = t
		if backend {
			report.Engine[name] = engine
		} else {
			report.Clients.add(t)
		}
	}
	report.Clients.finish()
	for _, u := range sources {
		u.finish()
		report.Upstreams = append(report.Upstreams, u)
	}
	sort.Slice(report.Upstreams, func(i, j int) bool {
		a, b := report.Upstreams[i], report.Upstreams[j]
		if a.Tier != b.Tier {
			return a.Tier == "primary"
		}
		if a.Address != b.Address {
			return a.Address < b.Address
		}
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		return a.ID < b.ID
	})
	return report, qualitySeries(quality, limit, max(time.Minute, c.Config.Interval), to), minutes
}

// 先按相同的时间区间合并各节点的原始计数，再计算平均延迟和分位数。
func qualitySeries(data map[int64]*qualityMinute, limit int, step time.Duration, to time.Time) map[string]chartSeries {
	keys := slices.Sorted(maps.Keys(data))
	rows := map[string][]Sample{"客户端平均": {}, "客户端 P95 上界": {}, "上游平均": {}}
	for _, id := range keys {
		q := data[id]
		q.clients.finish()
		q.remote.finish()
		for key, v := range map[string]*float64{"客户端平均": q.clients.Average, "客户端 P95 上界": q.clients.P95, "上游平均": q.remote.Average} {
			s := Sample{Time: q.at, RateMissing: v == nil, elapsed: q.clients.Completed}
			if v != nil {
				s.QPS = *v
			}
			if key == "上游平均" {
				s.elapsed = q.remote.Completed
			}
			if key == "客户端 P95 上界" {
				s.elapsed = 1
			}
			rows[key] = append(rows[key], s)
		}
	}
	out := map[string]chartSeries{}
	for k, v := range rows {
		line := chartSamples(v, "quality", limit, step)
		if len(v) > 0 && to.Sub(v[len(v)-1].Time) >= 2*step {
			line.Current = nil
		}
		out[k] = line
	}
	return out
}
