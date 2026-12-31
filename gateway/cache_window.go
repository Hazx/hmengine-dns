// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"sort"
	"sync"
	"time"
)

const (
	cacheWindowDuration = 24 * time.Hour
	cacheWindowStep     = 10 * time.Second
	cacheWindowCapacity = int(cacheWindowDuration/cacheWindowStep) + 1
)

type cacheCountSample struct {
	elapsed  time.Duration
	hits     uint64
	stale    uint64
	blocked  uint64
	requests uint64
}

type cacheWindow struct {
	mu      sync.Mutex
	started time.Time
	samples [cacheWindowCapacity]cacheCountSample
	head    int
	count   int
}

type cacheWindowView struct {
	Schema            int       `json:"schema"`
	Available         bool      `json:"available"`
	WindowSeconds     uint64    `json:"window_seconds"`
	ResolutionSeconds uint64    `json:"resolution_seconds"`
	CoveredSeconds    uint64    `json:"covered_seconds"`
	Complete          bool      `json:"complete"`
	From              time.Time `json:"from"`
	AsOf              time.Time `json:"as_of"`
	Requests          uint64    `json:"requests,string"`
	CacheHits         uint64    `json:"cache_hits,string"`
	Blocked           uint64    `json:"blocked,string"`
	Stale             uint64    `json:"stale,string"`
}

func newCacheWindow(now time.Time) *cacheWindow {
	return &cacheWindow{started: now, count: 1}
}

// record 和 view 由调用者持锁；运行时使用带单调时钟的 time.Time 计算经过时长。
func (w *cacheWindow) record(now time.Time, hits, stale, blocked, requests uint64) {
	elapsed := now.Sub(w.started)
	last := w.samples[(w.head+w.count-1)%len(w.samples)]
	if elapsed/cacheWindowStep <= last.elapsed/cacheWindowStep {
		return
	}
	index := (w.head + w.count) % len(w.samples)
	if w.count == len(w.samples) {
		w.head = (w.head + 1) % len(w.samples)
	} else {
		w.count++
	}
	w.samples[index] = cacheCountSample{elapsed: elapsed, hits: hits, stale: stale, blocked: blocked, requests: requests}
}

func (w *cacheWindow) view(now time.Time, hits, stale, blocked, requests uint64) cacheWindowView {
	elapsed := max(time.Duration(0), now.Sub(w.started))
	cut := max(time.Duration(0), elapsed-cacheWindowDuration)
	index := sort.Search(w.count, func(index int) bool {
		return w.samples[(w.head+index)%len(w.samples)].elapsed >= cut
	})
	// 边界处只采用窗口内已知的基线，不把无法归属到当前窗口的累计值算进去。
	baseline := cacheCountSample{elapsed: elapsed, hits: hits, stale: stale, blocked: blocked, requests: requests}
	if index < w.count {
		baseline = w.samples[(w.head+index)%len(w.samples)]
	}
	covered := max(time.Duration(0), elapsed-baseline.elapsed)
	return cacheWindowView{
		Schema: 1, Available: index < w.count, WindowSeconds: uint64(cacheWindowDuration / time.Second),
		ResolutionSeconds: uint64(cacheWindowStep / time.Second),
		CoveredSeconds:    uint64(covered / time.Second),
		Complete:          elapsed >= cacheWindowDuration && covered+cacheWindowStep >= cacheWindowDuration,
		From:              now.Add(-covered), AsOf: now,
		Requests: requests - baseline.requests, Blocked: blocked - baseline.blocked, CacheHits: hits - baseline.hits, Stale: stale - baseline.stale,
	}
}

func (g *Gateway) sampleCacheWindow() {
	w := g.cacheWindow
	w.mu.Lock()
	defer w.mu.Unlock()
	w.record(time.Now(), g.Metrics.Hits.Load(), g.Metrics.Stale.Load(), g.blocked.Load(), g.Metrics.Requests.Load())
}

func (g *Gateway) cacheWindowSnapshot() cacheWindowView {
	w := g.cacheWindow
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.view(time.Now(), g.Metrics.Hits.Load(), g.Metrics.Stale.Load(), g.blocked.Load(), g.Metrics.Requests.Load())
}

func (g *Gateway) collectCacheWindow(ctx context.Context) {
	ticker := time.NewTicker(cacheWindowStep)
	defer ticker.Stop()
	lastSweep := time.Now().Unix() / 60
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			g.sampleCacheWindow()
			if minute := now.Unix() / 60; minute != lastSweep {
				g.blockStats.expire(now.Unix())
				lastSweep = minute
			}
		}
	}
}
