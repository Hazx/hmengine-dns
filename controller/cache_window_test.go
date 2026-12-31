// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func windowSample(now time.Time, name, hits, stale string, covered uint64, complete bool) Sample {
	return Sample{Time: now, Status: map[string]any{"name": name}, Metrics: map[string]any{
		"cache_hits": float64(99999999), "stale": float64(999999),
		"cache_window": map[string]any{"schema": 1, "available": true, "window_seconds": 86400, "resolution_seconds": 10, "covered_seconds": covered, "complete": complete, "from": now.Add(-time.Duration(covered) * time.Second), "as_of": now, "cache_hits": hits, "stale": stale},
	}}
}

func windowController() *Controller {
	c := &Controller{}
	c.Config.Interval = 10 * time.Second
	c.Config.Gateways = []platform.Node{{Name: "gateway-a"}, {Name: "gateway-b"}}
	return c
}

func TestCacheWindowAggregationAndCoverage(t *testing.T) {
	now := time.Now()
	c := windowController()
	latest := map[string]Sample{
		"gateway-a": windowSample(now, "gateway-a", "9007199254740993", "1", 86400, true),
		"gateway-b": windowSample(now, "gateway-b", "2", "3", 86400, true),
		"backend":   windowSample(now, "backend", "999999999999", "0", 86400, true),
	}
	got := c.cacheWindowSummary(latest, now)
	if !got.Available || !got.Complete || got.Reporting != 2 || got.CacheHits != "9007199254740995" || got.Stale != "4" || got.CoveredSeconds != 86400 {
		t.Fatal(got)
	}
	latest["gateway-b"] = windowSample(now, "gateway-b", "2", "3", 3600, false)
	got = c.cacheWindowSummary(latest, now)
	if got.Complete || got.Reporting != 2 || got.CoveredSeconds != 3600 || got.Nodes[1].Reason == "" {
		t.Fatal(got)
	}
	delete(latest, "gateway-b")
	got = c.cacheWindowSummary(latest, now)
	if !got.Available || got.Complete || got.Reporting != 1 || got.Expected != 2 || got.Nodes[1].Available {
		t.Fatal(got)
	}
	latest["gateway-a"] = windowSample(now, "gateway-a", "18446744073709551615", "0", 86400, true)
	latest["gateway-b"] = windowSample(now, "gateway-b", "18446744073709551615", "0", 86400, true)
	if got = c.cacheWindowSummary(latest, now); got.CacheHits != "36893488147419103230" {
		t.Fatal("sum overflow", got)
	}
}

func TestCacheWindowUnavailableDoesNotBecomeZeroOrCumulative(t *testing.T) {
	now := time.Now()
	c := windowController()
	c.Config.Gateways = c.Config.Gateways[:1]
	for _, kind := range []string{"missing", "legacy", "failed", "stale", "identity", "old-window", "invalid-count", "missing-count", "invalid-coverage", "invalid-range", "unavailable-baseline", "schema"} {
		t.Run(kind, func(t *testing.T) {
			sample := windowSample(now, "gateway-a", "12", "1", 86400, true)
			window := sample.Metrics["cache_window"].(map[string]any)
			latest := map[string]Sample{}
			switch kind {
			case "legacy":
				delete(sample.Metrics, "cache_window")
			case "failed":
				sample.Error = "unreachable"
			case "stale":
				sample.Time = now.Add(-time.Hour)
			case "identity":
				sample.Status["name"] = "another-gateway"
			case "old-window":
				window["as_of"] = now.Add(-time.Hour)
			case "invalid-count":
				window["cache_hits"] = 12
			case "missing-count":
				delete(window, "cache_hits")
			case "invalid-coverage":
				window["covered_seconds"] = 86401
			case "invalid-range":
				window["from"] = now.Add(-time.Hour)
			case "unavailable-baseline":
				window["available"] = false
			case "schema":
				window["schema"] = 2
			}
			if kind != "missing" {
				latest["gateway-a"] = sample
			}
			got := c.cacheWindowSummary(latest, now)
			if got.Available || got.CacheHits != "" || got.Stale != "" || got.Reporting != 0 || got.Nodes[0].Reason == "" {
				t.Fatal(got)
			}
		})
	}
	got := c.cacheWindowSummary(map[string]Sample{"gateway-a": windowSample(now, "gateway-a", "0", "0", 86400, true)}, now)
	if !got.Available || got.CacheHits != "0" || got.Stale != "0" {
		t.Fatal("valid zero treated as missing", got)
	}
	c.Config.Interval = time.Hour
	old := windowSample(now.Add(-3*time.Minute), "gateway-a", "1", "0", 86400, true)
	if got = c.cacheWindowSummary(map[string]Sample{"gateway-a": old}, now); got.Available {
		t.Fatal("long interval accepted old 24-hour window", got)
	}
	c.Config.Gateways = nil
	got = c.cacheWindowSummary(nil, now)
	if got.Available || got.Expected != 0 || got.Complete {
		t.Fatal(got)
	}
}

func TestSummaryUsesGatewayWindowImmediatelyAfterControllerStartup(t *testing.T) {
	c := historyFixture()
	c.Config.Gateways = []platform.Node{{Name: "gateway-a"}}
	c.history["gateway-a"] = []Sample{windowSample(time.Now(), "gateway-a", "1234", "12", 86400, true)}
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, historyRequest("/api/summary"))
	var reply struct {
		Window cacheWindowTotals `json:"cache_window"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != 200 || !reply.Window.Complete || reply.Window.CacheHits != "1234" || reply.Window.Stale != "12" {
		t.Fatal(err, w.Body)
	}
	// 控制器仅有一次采样，完整 24 小时统计仍来自网关，而不是控制器历史。
	if len(c.history["gateway-a"]) != 1 {
		t.Fatal("unexpected history dependency")
	}
}

func TestBlockedWindowCompatibility(t *testing.T) {
	now := time.Now()
	c := windowController()
	a := windowSample(now, "gateway-a", "12", "0", 86400, true)
	b := windowSample(now, "gateway-b", "11", "0", 86400, true)
	latest := map[string]Sample{"gateway-a": a, "gateway-b": b}
	if got := c.cacheWindowSummary(latest, now); got.Blocked != "" || got.BlockedReporting != 0 {
		t.Fatal(got)
	}
	a.Metrics["cache_window"].(map[string]any)["blocked"] = "10"
	if got := c.cacheWindowSummary(latest, now); got.Blocked != "10" || got.BlockedReporting != 1 || got.Reporting != 2 {
		t.Fatal(got)
	}
	b.Metrics["cache_window"].(map[string]any)["blocked"] = "20"
	if got := c.cacheWindowSummary(latest, now); got.Blocked != "30" || got.BlockedReporting != 2 {
		t.Fatal(got)
	}
}
