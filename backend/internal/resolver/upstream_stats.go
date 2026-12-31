// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"net/url"
	"sort"
	"sync"
	"time"

	"hmengine-dns/backend/internal/model"
)

// 每分钟一个槽，只为发生过请求的分钟分配计数。最后一桶为超过最高上界。
var upstreamBounds = [...]int64{1, 2, 5, 10, 20, 30, 50, 75, 100, 125, 150, 175, 200, 225, 250, 275, 300, 350, 400, 450, 500, 600, 750, 800, 1000, 1250, 1500, 1750, 2000, 2500, 3000, 5000, 10000}

const windowMinutes = 24 * 60

type upstreamTotals struct {
	Requests     uint64                          `json:"requests"`
	Failures     uint64                          `json:"failures"`
	Timeouts     uint64                          `json:"timeouts"`
	DurationUS   uint64                          `json:"duration_us"`
	LastFailure  int64                           `json:"last_failure"`
	FallbackUses uint64                          `json:"fallback_uses"`
	Buckets      [len(upstreamBounds) + 1]uint64 `json:"buckets"`
}
type upstreamMinute struct {
	minute int64
	failed *minuteFailures
	upstreamTotals
}

// 常见的无失败分钟只分配一套延迟桶。
type minuteFailures struct {
	buckets [len(upstreamBounds) + 1]uint64
	reasons [len(reasonLabels)]uint64
}
type upstreamCounter struct {
	since    int64
	latest   int64
	mu       sync.Mutex
	slots    map[int64]*upstreamMinute
	details  upstreamDetails
	interval upstreamBaseline
}

// 按进程累加，避免 24 小时统计淘汰旧槽时影响控制器的相邻采样差值。
type upstreamBaseline struct {
	DurationUS   uint64
	FailedCounts [len(upstreamBounds) + 1]uint64
	Counts       [len(upstreamBounds) + 1]uint64 `json:"counts"`
	Failures     uint64                          `json:"failures"`
	Timeouts     uint64                          `json:"timeouts"`
}

func (c *upstreamCounter) record(now time.Time, duration time.Duration, err error, fallback bool, peer upstreamPeer) {
	timedOut := false
	var reason string
	var certificate bool
	if err != nil {
		timedOut = isTimeout(err)
		reason, certificate = failureReason(err, timedOut)
	}
	bucket := sort.Search(len(upstreamBounds), func(i int) bool { return duration <= time.Duration(upstreamBounds[i])*time.Millisecond })
	minute := now.Unix() / 60
	slot := minute % windowMinutes
	c.mu.Lock()
	defer c.mu.Unlock()
	c.details.observe(now.Unix(), duration, peer, reason, certificate)
	if c.slots == nil {
		c.slots = make(map[int64]*upstreamMinute)
	}
	m := c.slots[slot]
	c.latest = max(c.latest, minute)
	if m == nil || m.minute != minute {
		m = &upstreamMinute{minute: minute}
		c.slots[slot] = m
	} else if minute < c.latest {
		// 快照会在锁外汇总已结束的分钟。跨分钟迟到的写入不能修改旧指针。
		m = m.clone()
		c.slots[slot] = m
	}
	m.Requests++
	c.interval.DurationUS += uint64(duration.Microseconds())
	m.DurationUS += uint64(duration.Microseconds())
	m.Buckets[bucket]++
	if fallback {
		m.FallbackUses++
	}
	if err != nil {
		if m.failed == nil {
			m.failed = new(minuteFailures)
		}
		m.failed.buckets[bucket]++
		m.failed.reasons[failureCategory(err, reason, timedOut, peer)]++
		c.interval.FailedCounts[bucket]++
		c.interval.Failures++
		m.Failures++
		m.LastFailure = max(m.LastFailure, now.Unix())
		if timedOut {
			m.Timeouts++
			c.interval.Timeouts++
		}
	} else {
		c.interval.Counts[bucket]++
	}
}

func (e *Engine) MetricsSnapshot() map[string]any {
	m := e.Metrics.Snapshot()
	var nearest int64
	idx := e.index.Load()
	paths := make([]any, 0, len(idx.endpoints)+1)
	paths = append(paths, map[string]any{"path": "local", "counts": e.localLatency.Counts()})
	for _, key := range idx.endpoints {
		if idx.disabled[key] {
			continue
		}
		counter := idx.counters[key]
		counter.mu.Lock()
		sample := counter.interval
		if expiry := counter.details.TLSExpiresAt; expiry > 0 && (nearest == 0 || expiry < nearest) {
			nearest = expiry
		}
		counter.mu.Unlock()
		u, err := url.Parse(key.Address)
		if err != nil {
			continue
		}
		// 只传递主机和端口，路径与查询参数不进入告警及事件。
		paths = append(paths, map[string]any{
			"path": "upstream", "group": key.Group, "tier": key.Tier, "protocol": u.Scheme,
			"address": u.Host, "id": model.Hash(key), "counts": sample.Counts,
			"duration_us": sample.DurationUS, "failed_counts": sample.FailedCounts,
			"failures": sample.Failures, "timeouts": sample.Timeouts,
		})
	}
	m["latency_paths"] = paths
	m["certificate_expiry"] = nearest
	m["upstream_bounds_ms"] = upstreamBounds
	return m
}

func (m *upstreamMinute) clone() *upstreamMinute {
	copy := *m
	if m.failed != nil {
		failed := *m.failed
		copy.failed = &failed
	}
	return &copy
}

func (c *upstreamCounter) snapshot(now time.Time) upstreamSnapshot {
	end := now.Unix() / 60
	return c.readWindow(end-windowMinutes+1, end, 0).upstreamSnapshot
}

type endpoint struct {
	Group   string `json:"group"`
	Tier    string `json:"tier"`
	Address string `json:"address"`
}
type upstreamRow struct {
	endpoint
	Disabled bool `json:"disabled,omitempty"`
	upstreamSnapshot
}
type upstreamSnapshot struct {
	upstreamTotals
	Details upstreamDetails `json:"details"`
}
type upstreamReport struct {
	Bounds []int64       `json:"bounds_ms"`
	Rows   []upstreamRow `json:"rows"`
}

func (e *Engine) UpstreamStats() upstreamReport {
	idx := e.index.Load()
	now := time.Now()
	out := upstreamReport{Bounds: upstreamBounds[:]}
	for _, key := range idx.endpoints {
		out.Rows = append(out.Rows, upstreamRow{key, idx.disabled[key], idx.counters[key].snapshot(now)})
	}
	return out
}

func (i *Index) counter(previous *Index, group, tier, address string) *upstreamCounter {
	key := endpoint{group, tier, address}
	if counter := i.counters[key]; counter != nil {
		return counter
	}
	var counter *upstreamCounter
	if previous != nil {
		counter = previous.counters[key]
	}
	if counter == nil {
		counter = &upstreamCounter{since: time.Now().Unix()}
	}
	i.counters[key] = counter
	i.endpoints = append(i.endpoints, key)
	return counter
}
