// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

func (c *Config) latencyDefaults() error {
	for _, p := range []struct {
		name                 string
		alert, critical      *float64
		normalMS, criticalMS float64
	}{
		{"缓存命中", &c.CacheLatency, &c.CacheCritical, 20, 100},
		{"本地解析", &c.LocalLatency, &c.LocalCritical, 20, 100},
		{"普通上游", &c.UpstreamLatency, &c.UpstreamCritical, 300, 1500},
		{"加密上游", &c.EncryptedLatency, &c.EncryptedCritical, 800, 2000},
		{"网关转发", &c.ForwardLatency, &c.ForwardCritical, 2000, 2500},
		{"节点整体", &c.LatencyThreshold, &c.LatencyCritical, 250, 1500},
	} {
		if *p.alert == 0 {
			*p.alert = p.normalMS
		}
		if *p.critical == 0 {
			*p.critical = max(p.criticalMS, *p.alert)
		}
		if !(*p.alert > 0 && *p.critical >= *p.alert && *p.critical <= math.MaxFloat64) {
			return fmt.Errorf("%s延迟阈值必须为正数，严重阈值不能低于普通阈值", p.name)
		}
	}
	if c.LatencyConsecutive == 0 {
		c.LatencyConsecutive = 3
	}
	if c.LatencyRecovery == 0 {
		c.LatencyRecovery = 2
	}
	if c.ForwardMinSamples == 0 {
		c.ForwardMinSamples = 10
	}
	if c.ForwardCriticalConsecutive == 0 {
		c.ForwardCriticalConsecutive = 2
	}
	if c.LatencyConsecutive < 1 || c.LatencyRecovery < 1 || c.ForwardMinSamples < 1 || c.ForwardCriticalConsecutive < 1 {
		return errors.New("告警和恢复周期数、转发最少样本数必须为正整数")
	}
	if c.UpstreamErrorRate == 0 {
		c.UpstreamErrorRate = .05
	}
	if !(c.UpstreamErrorRate > 0 && c.UpstreamErrorRate <= 1) {
		return errors.New("上游失败率阈值须大于 0 且不超过 1")
	}
	return nil
}

// 同一主机可配置不同组、路径或优先级。用不含查询参数的目标地址展示，用 ID 区分。
type pathSource struct {
	Path     string `json:"path"`
	Group    string `json:"group,omitempty"`
	Tier     string `json:"tier,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Address  string `json:"address,omitempty"`
	ID       string `json:"id,omitempty"`
}
type pathSample struct {
	latencyHistogram
	failures, timeouts float64
	duration           float64
	timed              bool
	failedCounts       []float64
	servfailCounts     map[string][]float64
}
type pathState struct {
	previous         pathSample
	window           *totals
	latency, failure alertStreak
	criticalPeriods  int
}

type alertStreak struct {
	high, normal int
	active       string
}

// 每个节点只保留一份分类计数基线，分类直方图不进入整段历史。
func readPaths(m map[string]any) map[pathSource]pathSample {
	rows, provided := m["latency_paths"].([]any)
	local, _ := m["latency_bounds_us"].([]any)
	remote, _ := m["upstream_bounds_ms"].([]any)
	delete(m, "latency_paths")
	delete(m, "upstream_bounds_ms")
	if !provided {
		return nil
	}
	paths := make(map[pathSource]pathSample, len(rows))
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		str := func(k string) string { v, _ := row[k].(string); return v }
		key := pathSource{Path: str("path")}
		bounds, scale := local, .001
		var sample pathSample
		switch key.Path {
		case "cache", "local":
		case "forward":
			failed, _ := row["failed_counts"].([]any)
			sample.failedCounts = decodeHistogram(local, failed, scale).counts
			if via, ok := row["servfail_counts"].(map[string]any); ok && len(via) > 0 {
				sample.servfailCounts = make(map[string][]float64, len(via))
				for name, raw := range via {
					counts, _ := raw.([]any)
					sample.servfailCounts[name] = decodeHistogram(local, counts, scale).counts
				}
			}
		case "upstream":
			bounds, scale = remote, 1
			key.Group, key.Tier, key.Protocol, key.Address, key.ID = str("group"), str("tier"), str("protocol"), str("address"), str("id")
			if key.Address == "" || !slices.Contains([]string{"udp", "tcp", "tls", "https"}, key.Protocol) {
				continue
			}
			failures, ok := row["failures"].(float64)
			timeouts, present := row["timeouts"].(float64)
			if !ok || !present || timeouts < 0 || failures < timeouts {
				continue
			}
			sample.failures, sample.timeouts = failures, timeouts
			sample.duration, sample.timed = row["duration_us"].(float64)
			failed, _ := row["failed_counts"].([]any)
			sample.failedCounts = decodeHistogram(remote, failed, 1).counts
		default:
			continue
		}
		counts, _ := row["counts"].([]any)
		sample.latencyHistogram = decodeHistogram(bounds, counts, scale)
		if len(sample.bounds) > 0 {
			paths[key] = sample
		}
	}
	return paths
}

func (c *Controller) observePaths(node string, paths map[pathSource]pathSample, s *Sample) {
	if c.pathStates == nil {
		c.pathStates = make(map[string]map[pathSource]*pathState)
	}
	states := c.pathStates[node]
	if states == nil {
		states = make(map[pathSource]*pathState)
		c.pathStates[node] = states
	}
	// 缺少分类的旧节点使用原有整体 P95，支持分批更新。
	if paths == nil {
		paths = map[pathSource]pathSample{{}: {}}
	}
	for source, state := range states {
		if _, ok := paths[source]; !ok {
			for _, kind := range []string{state.latency.active, state.failure.active} {
				if kind != "" {
					key := alertKey{Node: node, Kind: kind, Source: source}
					c.endMonitoring(key)
					delete(c.alerts, key)
					delete(c.incidents, key)
				}
			}
			delete(states, source)
		}
	}
	for source, current := range paths {
		state := states[source]
		if state == nil {
			state = &pathState{}
			states[source] = state
		}
		state.window = nil
		prev := state.previous
		state.previous = current
		if s.RateMissing {
			state.resetStreaks()
			continue
		}
		if source.Path == "" {
			c.updateLatency(node, source, &state.latency, s.P95, s.Overflow)
			continue
		}
		total, ok := current.deltaCount(prev.latencyHistogram)
		failed, timeout := current.failures-prev.failures, current.timeouts-prev.timeouts
		if !ok || failed < 0 || timeout < 0 || timeout > failed {
			state.resetStreaks()
			continue
		}
		if source.Path == "cache" {
			state.window = &totals{}
			state.window.distribution(current.latencyHistogram, prev.counts)
			if detail, _ := s.Metrics["cache_detail"].(map[string]any); detail["schema"] == float64(2) && c.Config.CacheAlerts.MinSamples > 0 {
				c.observeCacheLatency(node, state, current, prev, total)
				continue
			}
		}
		if source.Path == "upstream" {
			state.window = upstreamDelta(current, prev, total, failed)
		}
		if source.Path == "upstream" && total+failed > 0 {
			attempts := total + failed
			value := map[string]float64{"requests": attempts, "failures": failed, "timeouts": timeout}
			c.advance(node, source, &state.failure, "upstream_failure", failed/attempts > c.Config.UpstreamErrorRate, false, value)
		}
		if total > 0 {
			if source.Path == "forward" {
				c.observeForward(node, state, current, prev, total)
				continue
			}
			upper, overflow := current.quantile(prev.latencyHistogram, total)
			c.updateLatency(node, source, &state.latency, upper, overflow)
		}
	}
}

func (s *pathState) resetStreaks() {
	s.criticalPeriods = 0
	s.latency.high, s.latency.normal = 0, 0
	s.failure.high, s.failure.normal = 0, 0
}

func (c *Controller) updateLatency(node string, source pathSource, state *alertStreak, p95, overflow *float64) {
	if p95 == nil && overflow == nil {
		return
	}
	normal, critical := c.Config.LatencyThreshold, c.Config.LatencyCritical
	kind := "dns_latency"
	switch source.Path {
	case "cache":
		kind, normal, critical = "cache_latency", c.Config.CacheLatency, c.Config.CacheCritical
	case "local":
		kind, normal, critical = "local_latency", c.Config.LocalLatency, c.Config.LocalCritical
	case "upstream":
		kind, normal, critical = "upstream_latency", c.Config.UpstreamLatency, c.Config.UpstreamCritical
		if source.Protocol == "https" || source.Protocol == "tls" {
			normal, critical = c.Config.EncryptedLatency, c.Config.EncryptedCritical
		}
	}
	exceeds := func(limit float64) bool { return p95 != nil && *p95 > limit || overflow != nil && *overflow >= limit }
	var value any = p95
	if overflow != nil {
		value = map[string]float64{"over_ms": *overflow}
	}
	c.advance(node, source, state, kind, exceeds(normal), exceeds(critical), value)
}

// 仅有效周期推进计数，升级为严重告警时不额外发出一次普通恢复事件。
func (c *Controller) advance(node string, source pathSource, s *alertStreak, kind string, high, critical bool, value any) {
	key := alertKey{Node: node, Source: source, Kind: s.active}
	if !high {
		s.high = 0
		if s.active != "" {
			s.normal++
			if s.normal >= c.Config.LatencyRecovery {
				c.setAlert(key, false, nil)
				*s = alertStreak{}
			}
		}
		return
	}
	s.normal = 0
	s.high = min(s.high+1, c.Config.LatencyConsecutive)
	if critical {
		if s.active == kind {
			c.endMonitoring(key)
			delete(c.alerts, key)
		}
		s.active = kind + "_critical"
	} else if s.active == "" && s.high >= c.Config.LatencyConsecutive {
		s.active = kind
	}
	if s.active == kind || critical {
		key.Kind = s.active
		c.setAlert(key, true, value)
	}
}
