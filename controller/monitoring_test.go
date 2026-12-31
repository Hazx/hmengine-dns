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

func TestIntervalMetrics(t *testing.T) {
	c := historyFixture()
	c.Config.Interval = time.Second * 10
	c.Config.LatencyThreshold = 250
	c.Config.LatencyCritical = 1500
	c.Config.LatencyConsecutive = 2
	c.Config.LatencyRecovery = 2
	c.Config.ErrorThreshold = .05
	start := time.Now()
	var samples []Sample
	add := func(n, hits, fast, slow float64, boot string) Sample {
		s := Sample{Time: start.Add(time.Duration(len(samples)) * 10 * time.Second), Metrics: map[string]any{"requests": n, "cache_hits": hits, "started_at": boot, "latency_counts": []any{fast, slow, float64(0)}, "latency_bounds_us": []any{float64(500), float64(300000)}}}
		c.measure("gw", &s, samples, readHistogram(s.Metrics), nil)
		samples = append(samples, s)
		return s
	}
	if !add(1000, 99, 0, 1000, "first").RateMissing {
		t.Fatal("no baseline")
	}
	s := add(1100, 179, 100, 1000, "first")
	if s.QPS != 10 || *s.HitPercent != 80 || *s.P95 != .5 {
		t.Fatal(s)
	}
	s = add(1110, 179, 100, 1010, "first")
	if *s.P95 != 300 || len(c.alerts) != 0 {
		t.Fatal(s, c.alerts)
	}
	if a := chartSamples(samples, "hit", 1, c.Config.Interval); *a.Average != 8000.0/110 || *a.Peak != 80 || *a.Current != 0 {
		t.Fatal(a)
	}
	if a := chartSamples(samples, "qps", 1, c.Config.Interval); *a.Average != 5.5 || *a.Peak != 10 || *a.Current != 1 || a.Points[0].Value != 10 {
		t.Fatal(a)
	}
	s = add(1110, 179, 100, 1010, "first")
	if s.P95 != nil || s.HitPercent != nil || s.QPS != 0 || len(c.alerts) != 0 {
		t.Fatal(s)
	}
	if !add(1300, 199, 200, 1100, "second").RateMissing {
		t.Fatal("restart")
	}
	old := readHistogram(map[string]any{"latency_buckets": []any{0., 1., 0.}, "latency_upper_bounds_ms": []any{1., 500., nil}})
	newer := readHistogram(map[string]any{"latency_buckets": []any{0., 1., 5.}, "latency_upper_bounds_ms": []any{1., 500., nil}})
	if a, b := newer.percentile(old); a != nil || b == nil || *b != 500 {
		t.Fatal(a, b)
	}
}
func TestTrendWindowExtremaAndGaps(t *testing.T) {
	start := time.Unix(1800000000, 0)
	samples := make([]Sample, 1800)
	for i := range samples {
		samples[i] = Sample{Time: start.Add(time.Duration(i) * 2 * time.Second), QPS: 8, elapsed: 2}
	}
	samples[1751].QPS = 1024
	samples[1752].QPS = 0
	samples[1766].Error = "missing"
	for _, kind := range []string{"qps", "quality"} {
		full := chartSamples(samples, kind, len(samples), 2*time.Second)
		for _, limit := range []int{2, 17, 600, 1200} {
			line := chartSamples(samples, kind, limit, 2*time.Second)
			if len(line.Points) != limit || *line.Average != *full.Average || *line.Peak != 1024 || *line.Current != 8 || line.PeakTime != samples[1751].Time.UnixMilli() {
				t.Fatalf("%s: incorrect aggregate for %d points", kind, limit)
			}
			var high, low bool
			var last int64
			for _, p := range line.Points {
				if p.Time <= last {
					t.Fatal("points out of order")
				}
				if !p.Missing {
					high = high || p.Value == 1024
					low = low || p.Value == 0
					if last > 0 && last < samples[1766].Time.UnixMilli() && p.Time > samples[1766].Time.UnixMilli() && !p.Break {
						t.Fatal("gap bridged")
					}
				}
				last = p.Time
			}
			if !high || !low {
				t.Fatalf("%s: lost extrema at %d points", kind, limit)
			}
		}
	}
	// 仅一个有效点的桶不能在缺采区间补造数值。
	samples[1751].Error, samples[1753].Error = "missing", "missing"
	one := chartSamples(samples[1751:1754], "qps", 2, 2*time.Second)
	if !one.Points[0].Missing || one.Points[1].Missing || one.Points[1].Value != 0 || one.Current != nil {
		t.Fatal(one)
	}
}

func TestOverviewWindows(t *testing.T) {
	c := historyFixture()
	c.Config.Gateways = []platform.Node{{Name: "a"}, {Name: "b"}, {Name: "old"}}
	now := time.Now()
	a, b := windowSample(now, "a", "90", "0", 86400, true), windowSample(now, "b", "10", "0", 86400, true)
	a.Metrics["cache_window"].(map[string]any)["requests"] = "100"
	b.Metrics["cache_window"].(map[string]any)["requests"] = "900"
	total := c.cacheWindowSummary(map[string]Sample{"a": a, "b": b, "old": windowSample(now, "old", "99", "0", 86400, true)}, now)
	if total.Requests != "1000" || total.MatchedHits != "100" || total.RequestReporting != 2 || total.CacheHits != "199" {
		t.Fatal(total)
	}
	c.Config.Interval = 10 * time.Second
	for i := range c.history["node-a"] {
		c.history["node-a"][i].elapsed = 10
	}
	for _, window := range []string{"15m", "1h", "3h", "6h", "8h", "0s", "bad"} {
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, historyRequest("/api/trend?all=1&points=12&window="+window))
		d, _ := time.ParseDuration(window)
		if d <= 0 {
			if w.Code != 400 {
				t.Fatal(w.Code)
			}
			continue
		}
		var result struct {
			Charts map[string]map[string]chartSeries `json:"charts"`
			Window int64                             `json:"window_ms"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Window != min(d, c.Config.Retention).Milliseconds() || len(result.Charts["hit"]) != 3 || len(result.Charts["latency"]) != 4 || len(result.Charts["qps"]["node-a"].Points) != 12 {
			t.Fatal(err, w.Body)
		}
	}
}
func TestAlertTransitions(t *testing.T) {
	c := historyFixture()
	s := Sample{Status: map[string]any{"mode": "pair", "cluster_id": "test", "master": "node-a", "ha": map[string]any{"connected": false, "sync": "offline", "read_only": true}}}
	c.history["node-a"] = []Sample{s}
	c.clusterAlerts()
	c.clusterAlerts()
	if len(c.alerts) != 2 {
		t.Fatal(c.alerts)
	}
	s.Status["ha"] = map[string]any{"connected": true, "sync": "synced", "read_only": false}
	c.clusterAlerts()
	if len(c.alerts) != 0 {
		t.Fatal(c.alerts)
	}
	c.history["node-a"] = []Sample{{Error: "offline"}}
	c.clusterAlerts()
	if _, ok := c.alerts[alertKey{Node: "test", Kind: "no_master"}]; !ok {
		t.Fatal("offline cluster lost")
	}
	c.history["node-a"] = []Sample{s}
	c.clusterAlerts()
	c.backupAlert("123456789", true, false)
	c.backupAlert("123456789", false, true)
	if len(c.alerts) != 0 || c.events[len(c.events)-1]["kind"] != "backup_failed_recovered" {
		t.Fatal(c.alerts)
	}
}
func BenchmarkOverview(b *testing.B) {
	c := historyFixture()
	for i := range c.history["node-a"] {
		c.history["node-a"][i].elapsed = 10
	}
	b.ReportAllocs()
	for b.Loop() {
		chartSamples(c.history["node-a"], "qps", 600, 10*time.Second)
	}
}
