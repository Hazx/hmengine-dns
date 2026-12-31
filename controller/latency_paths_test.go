// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func TestPathDefaultsAndTemplate(t *testing.T) {
	var example Config
	if err := platform.Load("config.example.yaml", &example); err != nil {
		t.Fatal(err)
	}
	values := func(c Config) []float64 {
		return []float64{c.CacheLatency, c.CacheCritical, c.LocalLatency, c.LocalCritical, c.UpstreamLatency, c.UpstreamCritical, c.EncryptedLatency, c.EncryptedCritical, c.LatencyThreshold, c.LatencyCritical, float64(c.LatencyConsecutive), float64(c.LatencyRecovery), c.UpstreamErrorRate, c.ForwardLatency, c.ForwardCritical, float64(c.ForwardMinSamples), float64(c.ForwardCriticalConsecutive)}
	}
	expected := []float64{20, 100, 20, 100, 300, 1500, 800, 2000, 250, 1500, 3, 2, .05, 2000, 2500, 10, 2}
	defaults := controller(t, "readonly", "http://127.0.0.1:8053").Config
	if !slices.Equal(values(example), expected) || !slices.Equal(values(defaults), expected) {
		t.Fatal(values(example), values(defaults))
	}
	for _, invalid := range []Config{{CacheLatency: -1}, {EncryptedCritical: 700}, {LocalCritical: math.NaN()}, {UpstreamLatency: math.Inf(1)}, {LatencyConsecutive: -1}, {UpstreamErrorRate: 1.2}, {ForwardCritical: 1900}, {ForwardMinSamples: -1}, {ForwardCriticalConsecutive: -1}} {
		if invalid.latencyDefaults() == nil {
			t.Fatal("invalid threshold accepted")
		}
	}
}

func TestPathThresholdsAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		path, proto      string
		normal, critical float64
	}{
		{"cache", "", 20, 100}, {"local", "", 20, 100}, {"upstream", "udp", 300, 1500}, {"upstream", "tcp", 300, 1500},
		{"upstream", "https", 800, 2000}, {"upstream", "tls", 800, 2000},
	} {
		t.Run(tc.path+"-"+tc.proto, func(t *testing.T) {
			c := new(Controller)
			if err := c.Config.latencyDefaults(); err != nil {
				t.Fatal(err)
			}
			src := pathSource{Path: tc.path, Protocol: tc.proto}
			var streak alertStreak
			step := func(ms float64) { c.updateLatency("node", src, &streak, &ms, nil) }
			for range 5 {
				step(tc.normal)
			}
			if len(c.alerts) != 0 {
				t.Fatal("alert at threshold")
			}
			step(tc.normal + 1)
			step(tc.normal + 1)
			if len(c.alerts) != 0 {
				t.Fatal("too early")
			}
			step(tc.critical)
			if len(c.alerts) != 1 || c.events[0]["kind"] != tc.path+"_latency" {
				t.Fatal(c.events)
			}
			step(tc.critical + 1)
			last := len(c.events)
			step(tc.critical + 1)
			if len(c.alerts) != 1 || len(c.events) != last || c.events[last-1]["kind"] != tc.path+"_latency_critical" {
				t.Fatal(c.events)
			}
			step(1)
			c.updateLatency("node", src, &streak, nil, nil)
			if len(c.alerts) != 1 {
				t.Fatal("idle interval cleared alert")
			}
			step(1)
			if len(c.alerts) != 0 || len(c.events) != last+1 || c.events[last]["source"] != src {
				t.Fatal(c.events)
			}
		})
	}
}

// 节点整体 P95 保留在趋势图中，但不参与新节点的普通转发告警。
func TestPathIsolationAndFailureEvents(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:8053")
	var hist []Sample
	var requests float64
	var callsA, callsB, bad, timeout float64
	start := time.Now()
	step := func(a, b, fail, expired float64) {
		t.Helper()
		callsA += a
		callsB += b
		bad += fail
		timeout += expired
		requests += a + b + fail
		row := func(host string, counts []any, failures, timeouts float64) any {
			return map[string]any{"path": "upstream", "group": "default", "tier": "primary", "protocol": "https", "address": host, "id": host, "counts": counts, "failures": failures, "timeouts": timeouts}
		}
		m := map[string]any{
			"started_at": "boot", "requests": requests, "errors": 0.,
			"latency_bounds_us": []any{20000., 450000.}, "latency_counts": []any{0., requests, 0.},
			"upstream_bounds_ms": []any{450., 800., 1000.},
			"latency_paths": []any{map[string]any{"path": "local", "counts": []any{0., 0., 0.}},
				row("a.test", []any{0., 0., callsA, 0.}, bad, timeout), row("b.test", []any{callsB, 0., 0., 0.}, 0, 0)},
		}
		s := Sample{Time: start.Add(time.Duration(len(hist)) * time.Second), Metrics: m}
		paths := readPaths(m)
		c.measure("node", &s, hist, readHistogram(m), paths)
		if _, ok := m["latency_paths"]; ok {
			t.Fatal("history retains path counters")
		}
		if a+b+fail > 0 && (s.P95 == nil || *s.P95 != 450) {
			t.Fatal("node trend changed")
		}
		hist = append(hist, s)
	}
	step(0, 0, 0, 0)
	for range 5 {
		step(0, 1, 0, 0)
	}
	if len(c.events) != 0 {
		t.Fatal("unexpected aggregate alert", c.events)
	}
	step(1, 0, 0, 0)
	step(1, 0, 0, 0)
	if len(c.alerts) != 0 {
		t.Fatal("unrelated endpoint advanced streak")
	}
	step(1, 0, 0, 0)
	for range 3 {
		step(0, 1, 1, 1)
	}
	if len(c.alerts) != 2 || c.events[0]["kind"] != "upstream_latency" || c.events[1]["kind"] != "upstream_failure" {
		t.Fatal(c.events)
	}
	w := httptest.NewRecorder()
	c.summaryResponse(w, httptest.NewRequest("GET", "/api/summary", nil), session{})
	var response struct {
		Alerts []activeAlert `json:"alerts"`
	}
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Alerts) != 2 {
		t.Fatal(w.Body)
	}
	for _, a := range response.Alerts {
		if a.Source.Address != "a.test" || a.Source.Protocol != "https" {
			t.Fatal(a)
		}
	}
	step(0, 0, 0, 0)
	if len(c.alerts) != 2 {
		t.Fatal("empty samples")
	}
	step(1, 0, 0, 0)
	step(1, 0, 0, 0)
	if len(c.alerts) != 1 || c.events[2]["kind"] != "upstream_failure_recovered" {
		t.Fatal(c.events)
	}
	c.observePaths("node", map[pathSource]pathSample{}, &Sample{})
	if len(c.alerts) != 0 || len(c.pathStates["node"]) != 0 {
		t.Fatal("removed endpoint retained")
	}
}

func TestPathRestartAndCounterReset(t *testing.T) {
	c := new(Controller)
	if err := c.Config.latencyDefaults(); err != nil {
		t.Fatal(err)
	}
	source := pathSource{Path: "cache"}
	push := func(n float64, restart bool) {
		h := latencyHistogram{bounds: []float64{25}, counts: []float64{n, 0}}
		c.observePaths("g", map[pathSource]pathSample{source: {latencyHistogram: h}}, &Sample{RateMissing: restart})
	}
	push(0, true)
	push(1, false)
	push(2, false)
	push(10, true)
	push(11, false)
	push(1, false)
	push(2, false)
	push(3, false)
	if len(c.events) != 0 {
		t.Fatal("counted across reset", c.events)
	}
	push(4, false)
	if len(c.events) != 1 {
		t.Fatal(c.events)
	}
}
