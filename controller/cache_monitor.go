// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
)

type cacheAlertConfig struct {
	MinSamples         int     `yaml:"min_samples"`
	MinPrefetch        int     `yaml:"min_prefetch"`
	CapacityPercent    int     `yaml:"capacity_percent"`
	EvictionsPerSecond int     `yaml:"evictions_per_second"`
	HitDropPoints      int     `yaml:"hit_drop_points"`
	PrefetchErrorRate  float64 `yaml:"prefetch_error_rate"`
	FullPerMinute      int     `yaml:"full_per_minute"`
	StaleMisses        int     `yaml:"stale_misses"`
	Overload           int     `yaml:"overload"`
}

func (cfg *cacheAlertConfig) defaults() error {
	for p, v := range map[*int]int{
		&cfg.MinSamples: 20, &cfg.MinPrefetch: 5, &cfg.CapacityPercent: 95, &cfg.EvictionsPerSecond: 100,
		&cfg.HitDropPoints: 25, &cfg.FullPerMinute: 3, &cfg.StaleMisses: 3, &cfg.Overload: 3,
	} {
		if *p < 0 {
			return errors.New("缓存告警次数和比例须为正数")
		}
		if *p == 0 {
			*p = v
		}
	}
	if cfg.PrefetchErrorRate == 0 {
		cfg.PrefetchErrorRate = .5
	}
	if !(cfg.PrefetchErrorRate > 0 && cfg.PrefetchErrorRate <= 1) || cfg.HitDropPoints > 100 || cfg.CapacityPercent > 100 {
		return errors.New("缓存容量百分比及命中率下降百分点须在 1 到 100 之间，预刷新失败率大于 0 且不超过 1")
	}
	return nil
}

// 固定维度，整段历史只保存分钟差值和有样本的延迟桶。
var cacheCounterNames = [...]string{
	"eligible", "hits", "fresh_hits", "negative_hits", "stale_hits", "misses", "miss_absent", "miss_ttl", "miss_business", "miss_changed",
	"bypassed", "merged", "prefetch_started", "prefetch_success", "prefetch_failed", "prefetch_skipped", "prefetch_discarded",
	"oversized", "overload", "delta", "full", "invalidated", "stale_misses", "evictions",
}

type cacheVector [len(cacheCounterNames)]float64
type cachePeriod struct {
	values  cacheVector
	samples int
	seconds float64
	latency totals
}

func (p *cachePeriod) add(v *cachePeriod) {
	for i, n := range v.values {
		p.values[i] += n
	}
	p.seconds += v.seconds
	p.samples += v.samples
	p.latency.add(&v.latency)
}

func cacheWindowReport(rows []*minuteStats, to time.Time) map[string]any {
	var period cachePeriod
	var expected int
	for _, row := range rows {
		if row.at.After(to) {
			continue
		}
		expected += row.Samples
		if row.cache != nil {
			period.add(row.cache)
		}
	}
	if period.samples == 0 {
		return nil
	}
	report := map[string]any{"samples": period.samples, "seconds": period.seconds, "partial": period.samples < expected}
	for i, k := range cacheCounterNames {
		report[k] = period.values[i]
	}
	h := period.latency
	if h.Completed > 0 && !h.Partial {
		keys := slices.Sorted(maps.Keys(h.buckets))
		for _, q := range []int{95, 99} {
			field := fmt.Sprintf("p%d", q)
			var n float64
			for _, upper := range keys {
				if upper < 0 {
					continue
				}
				n += h.buckets[upper]
				if n*100 >= h.Completed*float64(q) {
					report[field+"_ms"] = upper
					break
				}
			}
			if report[field+"_ms"] == nil {
				report[field+"_over_ms"] = h.upper
			}
		}
	}
	return report
}

type cacheWatch struct {
	baseline  cacheVector
	valid     bool
	streaks   map[string]*alertStreak
	reference float64
	warmup    int
	full      [60]struct {
		at    int64
		count float64
	}
}

func (w *cacheWatch) reset() {
	w.valid = false
	w.warmup = 0
	clear(w.full[:])
	for _, v := range w.streaks {
		v.high = 0
		v.normal = 0
	}
}

// 调用方持有 metricsMu。该采样尚未发布，提取后移除重复的原始计数及快照。
func (c *Controller) recordCache(name string, s Sample, row *minuteStats) {
	cfg := c.Config.CacheAlerts
	if c.cacheWatch == nil {
		c.cacheWatch = map[string]*cacheWatch{}
	}
	detail, _ := s.Metrics["cache_detail"].(map[string]any)
	delete(s.Status, "cache_detail")
	delete(s.Metrics, "cache_detail")
	watch := c.cacheWatch[name]
	if s.Error != "" || detail["schema"] != float64(2) {
		if watch != nil {
			watch.reset()
		}
		return
	}
	if watch == nil {
		watch = &cacheWatch{streaks: map[string]*alertStreak{}}
		c.cacheWatch[name] = watch
	}
	if at, ok := detail["scanned_at"].(float64); ok && at > 0 {
		s.Metrics["cache_scan"] = map[string]any{"at": at, "usable": detail["usable"], "expired": detail["expired"], "hard_expired": detail["hard_expired"], "negative": detail["negative"]}
	}
	var current cacheVector
	valid := watch.valid && !s.RateMissing && s.elapsed > 0
	for i, k := range cacheCounterNames {
		v, ok := detail[k].(float64)
		if !ok || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			watch.reset()
			return
		}
		current[i] = v
		if v < watch.baseline[i] {
			valid = false
		}
	}
	if !valid {
		watch.reset()
		watch.baseline = current
		watch.valid = true
		return
	}
	if row.cache == nil {
		row.cache = &cachePeriod{}
	}
	p := row.cache
	diff := make(map[string]float64, len(current))
	for i, k := range cacheCounterNames {
		v := current[i] - watch.baseline[i]
		p.values[i] += v
		diff[k] = v
	}
	watch.baseline = current
	p.samples++
	p.seconds += s.elapsed
	if path := c.pathStates[name][pathSource{Path: "cache"}]; path != nil && path.window != nil {
		p.latency.add(path.window)
	} else if diff["hits"] > 0 {
		p.latency.Partial = true
	}
	if cfg.MinSamples == 0 {
		return
	}
	// 只在有可信证据时推进触发与恢复，防止单次峰值或缺采刷屏。
	observe := func(kind string, valid, high bool, summary string) {
		streak := watch.streaks[kind]
		if streak == nil {
			streak = &alertStreak{}
			if _, ok := c.alerts[alertKey{Node: name, Kind: kind}]; ok {
				streak.active = kind
			}
			watch.streaks[kind] = streak
		}
		if !valid {
			streak.high = 0
			streak.normal = 0
			return
		}
		c.advance(name, pathSource{}, streak, kind, high, false, summary)
	}
	used, ok := s.Metrics["cache_used_bytes"].(float64)
	budget, known := s.Metrics["cache_budget_bytes"].(float64)
	rate := diff["evictions"] / s.elapsed
	pressure := known && ok && budget > 0
	percent := 0.0
	if pressure {
		percent = 100 * used / budget
	}
	observe("cache_pressure", pressure, percent >= float64(cfg.CapacityPercent) && rate >= float64(cfg.EvictionsPerSecond), fmt.Sprintf("用量 %.1f%% · 淘汰 %.1f 条/秒", percent, rate))
	done := diff["prefetch_failed"] + diff["prefetch_success"]
	observe("cache_prefetch", done >= float64(cfg.MinPrefetch), diff["prefetch_failed"] >= done*cfg.PrefetchErrorRate, fmt.Sprintf("预刷新失败 %.0f / %.0f 次", diff["prefetch_failed"], done))
	eligible, hits := diff["eligible"], diff["hits"]
	if eligible >= float64(cfg.MinSamples) && hits <= eligible {
		hit := 100 * hits / eligible
		drop := watch.warmup >= 3 && watch.reference-hit >= float64(cfg.HitDropPoints)
		observe("cache_hit_drop", watch.warmup >= 3, drop, fmt.Sprintf("命中率 %.1f%% · 基线 %.1f%%", hit, watch.reference))
		// 越过阈值后冻结基线，不让持续下降自行稀释成恢复。
		if !drop {
			if watch.warmup == 0 {
				watch.reference = hit
			} else {
				watch.reference = .9*watch.reference + .1*hit
			}
			watch.warmup = min(watch.warmup+1, 3)
		}
	} else {
		observe("cache_hit_drop", false, false, "")
	}
	now := s.Time.Unix()
	slot := &watch.full[now%60]
	if slot.at != now {
		slot.count = 0
		slot.at = now
	}
	slot.count += diff["full"]
	var full float64
	for _, b := range watch.full {
		if b.at > now-60 && b.at <= now {
			full += b.count
		}
	}
	observe("cache_full", s.elapsed <= 60, full >= float64(cfg.FullPerMinute), fmt.Sprintf("最近一分钟 %.0f 次", full))
	outage, known := s.Status["outage"].(bool)
	observe("cache_outage_critical", known && (!outage || eligible > 0 || diff["stale_misses"] > 0), outage && diff["stale_misses"] >= float64(cfg.StaleMisses), fmt.Sprintf("故障模式未命中 %.0f 次", diff["stale_misses"]))
	observe("cache_overload_critical", true, diff["overload"] >= float64(cfg.Overload), fmt.Sprintf("并发拒绝 %.0f 次", diff["overload"]))
}

// 采用可确认超过阈值的桶，避免将落在跨阈值桶中的样本全部当作异常。
func (c *Controller) observeCacheLatency(name string, state *pathState, current, prev pathSample, total float64) {
	if total < float64(c.Config.CacheAlerts.MinSamples) {
		state.resetStreaks()
		return
	}
	upper, overflow := current.quantile(prev.latencyHistogram, total)
	var value any = upper
	if overflow != nil {
		value = map[string]float64{"over_ms": *overflow}
	}
	slow := func(limit float64) bool {
		return aboveLimit(current.bounds, current.counts, prev.counts, limit)*20 > total
	}
	if slow(c.Config.CacheCritical) {
		state.criticalPeriods = min(state.criticalPeriods+1, c.Config.LatencyConsecutive)
	} else {
		state.criticalPeriods = 0
	}
	c.advance(name, pathSource{Path: "cache"}, &state.latency, "cache_latency", slow(c.Config.CacheLatency), state.criticalPeriods >= c.Config.LatencyConsecutive, value)
}
