// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func TestCacheSettingsAndCompatibility(t *testing.T) {
	var sample Config
	if err := platform.Load("config.example.yaml", &sample); err != nil {
		t.Fatal(err)
	}
	defaults := controller(t, "readonly", "http://127.0.0.1:1").Config.CacheAlerts
	if defaults != sample.CacheAlerts || defaults.MinSamples != 20 || defaults.MinPrefetch != 5 || defaults.HitDropPoints != 25 {
		t.Fatal(defaults, sample.CacheAlerts)
	}
	for _, bad := range []cacheAlertConfig{{MinSamples: -1}, {CapacityPercent: 101}, {PrefetchErrorRate: math.NaN()}, {PrefetchErrorRate: -1}, {Overload: -1}, {HitDropPoints: 101}} {
		if bad.defaults() == nil {
			t.Fatal("接受了无效的缓存阈值", bad)
		}
	}
}

func cacheTestCounters() map[string]any {
	v := map[string]any{"schema": 2.}
	for _, k := range cacheCounterNames {
		v[k] = 0.0
	}
	return v
}
func TestCacheRollupsAndRestart(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	c.Config.Gateways = []platform.Node{{Name: "g", URL: "http://127.0.0.1:2"}}
	start := time.Now().Truncate(time.Minute).Add(-time.Minute)
	var samples []Sample
	sample := func(at time.Time, started float64, requests, hits, fast, normal, slow float64, legacy bool) {
		detail := cacheTestCounters()
		detail["hits"] = hits
		detail["eligible"] = requests
		detail["fresh_hits"] = hits
		detail["usable"] = 3.
		detail["scanned_at"] = float64(at.Unix())
		v := Sample{Time: at, Metrics: map[string]any{"requests": requests, "started_at": started, "cache_detail": detail, "cache_hits": hits}, Status: map[string]any{"name": "g", "cache_detail": detail, "outage": false}}
		if legacy {
			delete(v.Metrics, "cache_detail")
		}
		paths := map[pathSource]pathSample{{Path: "cache"}: {latencyHistogram: latencyHistogram{[]float64{1, 2}, []float64{fast, normal, slow}}}}
		c.measure("g", &v, samples, latencyHistogram{}, paths)
		c.recordMinute("g", v, samples, latencyHistogram{}, latencyHistogram{})
		if v.Metrics["cache_detail"] != nil || v.Status["cache_detail"] != nil || !legacy && v.Metrics["cache_scan"] == nil {
			t.Fatal("重复保留或遗漏缓存明细", v)
		}
		samples = append(samples, v)
	}
	sample(start, 1, 300, 150, 150, 0, 0, false)
	sample(start.Add(time.Second), 1, 500, 250, 246, 3, 1, false)
	snap, _, _ := c.minuteSnapshot("g", start, start.Add(time.Minute))
	sample(start.Add(2*time.Second), 1, 530, 270, 246, 3, 21, false)
	sample(start.Add(3*time.Second), 2, 100, 20, 20, 0, 0, false)
	sample(start.Add(4*time.Second), 2, 102, 21, 21, 0, 0, true)
	sample(start.Add(5*time.Second), 2, 104, 23, 23, 0, 0, false)
	sample(start.Add(6*time.Second), 2, 105, 24, 24, 0, 0, false)
	early := cacheWindowReport(snap, start.Add(time.Minute))
	if early["hits"] != 100. || early["eligible"] != 200. || early["p95_ms"] != 1. || early["p99_ms"] != 2. {
		t.Fatal("快照被改写或分位数计算错误", early)
	}
	now := start.Add(time.Minute)
	report, _, _ := c.windowStats(start, now, 10)
	current := report.Cache["g"]
	if current["hits"] != 121. || current["p99_over_ms"] != 2. || current["partial"] != true || current["samples"] != 3 {
		t.Fatal("漏采、重启或溢出分位数错误", current)
	}
	if len(report.Upstreams) != 0 {
		t.Fatal("缓存误计入上游")
	}
}

func TestCacheAlertThresholdsRecoveryAndDedup(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	totals := cacheTestCounters()
	at := time.Now()
	step := func(outage bool, counts map[string]float64) {
		at = at.Add(10 * time.Second)
		for k, d := range counts {
			totals[k] = totals[k].(float64) + d
		}
		s := Sample{Time: at, elapsed: 10, Status: map[string]any{"outage": outage}, Metrics: map[string]any{"cache_detail": totals, "cache_used_bytes": 100., "cache_budget_bytes": 100.}}
		c.recordCache("g", s, &minuteStats{})
	}
	step(false, nil)
	normal := map[string]float64{"eligible": 100, "hits": 88, "prefetch_success": 10}
	for range 4 {
		step(false, normal)
	}
	for range 4 {
		step(false, map[string]float64{"eligible": 1, "prefetch_failed": 1})
	}
	if len(c.events) != 0 {
		t.Fatal("低流量或满容量误报", c.events)
	}
	bad := map[string]float64{"eligible": 100, "hits": 10, "prefetch_failed": 10, "evictions": 1200, "full": 3, "stale_misses": 5, "overload": 4}
	for range 2 {
		step(true, bad)
	}
	if len(c.events) != 0 {
		t.Fatal("未满足持续周期", c.events)
	}
	for range 4 {
		step(true, bad)
	}
	kinds := []string{"cache_pressure", "cache_hit_drop", "cache_prefetch", "cache_full", "cache_outage_critical", "cache_overload_critical"}
	if len(c.events) != len(kinds) {
		t.Fatal("缺失或重复告警", c.events)
	}
	for _, k := range kinds {
		if _, ok := c.alerts[alertKey{Node: "g", Kind: k}]; !ok {
			t.Fatal("未触发", k)
		}
		level, category, msg := eventLabels(k, pathSource{})
		if (level == "严重") != strings.HasSuffix(k, "_critical") || category != "缓存异常" || msg == "" {
			t.Fatal(k, level, category, msg)
		}
	}
	step(false, normal)
	if len(c.alerts) != len(kinds) {
		t.Fatal("提前恢复")
	}
	for range 8 {
		step(false, normal)
	}
	if len(c.alerts) != 0 || len(c.events) != 2*len(kinds) {
		t.Fatal("未恢复或重复恢复", c.alerts, c.events)
	}
}

func TestCacheLatencyRequiresEvidence(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	var fast, slow float64
	sample := func(n, delayed float64) {
		fast += n
		slow += delayed
		path := pathSample{latencyHistogram: latencyHistogram{[]float64{1, 20, 100, 125}, []float64{fast, 0, 0, slow, 0}}}
		s := &Sample{Metrics: map[string]any{"cache_detail": cacheTestCounters()}}
		c.observePaths("g", map[pathSource]pathSample{{Path: "cache"}: path}, s)
	}
	for range 4 {
		sample(0, 1)
	}
	for range 2 {
		sample(0, 20)
	}
	if len(c.alerts) != 0 {
		t.Fatal("零星或短时异常误报", c.events)
	}
	sample(0, 20)
	if len(c.events) != 1 || c.events[0]["kind"] != "cache_latency_critical" {
		t.Fatal(c.events)
	}
	for range 2 {
		sample(20, 0)
	}
	if len(c.alerts) > 0 || len(c.events) != 2 {
		t.Fatal(c.events)
	}
}

func TestCacheNodePreviewAndPartialReceipt(t *testing.T) {
	var legacy atomic.Bool
	var commands atomic.Int32
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			st := map[string]any{"name": "g", "node_schema": 1, "backends": []any{}, "cache_entries": 5}
			if !legacy.Load() {
				st["cache_schema"] = 2
			}
			platform.JSON(w, 200, st)
		case "/api/cache/preview":
			platform.JSON(w, 200, map[string]any{"count": 5, "bytes": 65536, "usable": 3, "alias_count": 2, "token": "test", "filter": map[string]any{"name": "a.example.", "include_aliases": true}})
		case "/api/cache/execute":
			commands.Add(1)
			platform.JSON(w, 200, map[string]any{"cleared": 2, "expected": 5, "skipped": 3, "freed_bytes": 1024, "result": "partial"})
		case "/api/cache/receipt":
			platform.JSON(w, 200, map[string]any{"found": true, "cleared": 2, "expected": 5, "skipped": 3, "freed_bytes": 1024, "result": "partial"})
		case "/api/cache/query":
			var v struct {
				Sort string
				Desc bool
			}
			if json.NewDecoder(r.Body).Decode(&v) != nil || v.Sort != "hits" || !v.Desc {
				t.Error("排序条件未传递")
			}
			platform.JSON(w, 200, map[string]any{"schema": 2, "items": []any{}})
		default:
			t.Error("未知请求", r.URL.Path)
		}
	}))
	defer server.Close()
	c := controller(t, "operator", "http://127.0.0.1:1")
	c.Config.Gateways = []platform.Node{{Name: "g", URL: server.URL}}
	if err := c.openJournal(filepath.Join(t.TempDir(), "events.db")); err != nil {
		t.Fatal(err)
	}
	defer c.journal.db.Close()
	q := nodeOperation{Action: "clear", Nodes: []string{"g"}, Filter: json.RawMessage(`{"name":"a.example.","include_aliases":true}`)}
	user := c.sessions["test"]
	plans, err := c.previewNode(t.Context(), q, user.User)
	if err != nil || len(plans) != 1 || plans[0].Count != 5 || plans[0].Usable == nil || *plans[0].Usable != 3 || *plans[0].AliasCount != 2 || *plans[0].PlannedBytes != 65536 {
		t.Fatal(err, plans)
	}
	op := nodeOperation{ID: plans[0].ID, Confirm: true}
	for range 2 {
		v, e := c.executeNode(t.Context(), op, user)
		if e != nil || v.Count != 2 || v.Result != "partial" || *v.Skipped != 3 || *v.Expected != 5 || *v.FreedBytes != 1024 {
			t.Fatal(e, v)
		}
	}
	row, err := c.nodeOutcome(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Count = 5
	row.Result = "timeout"
	row.Skipped = nil
	row.FreedBytes = nil
	if err := c.nodeLog(row); err != nil {
		t.Fatal(err)
	}
	v, err := c.checkOperation(t.Context(), op.ID, user)
	if err != nil || v.Count != 2 || v.Result != "partial" || *v.Skipped != 3 || *v.FreedBytes != 1024 || commands.Load() != 1 {
		t.Fatal(err, v)
	}
	legacy.Store(true)
	plans, err = c.previewNode(t.Context(), q, user.User)
	if err != nil || plans[0].Result != "skipped" {
		t.Fatal("旧网关清理范围降级", err, plans)
	}
	for input, code := range map[string]int{
		`{"op":"cache","node":"g","sort":"hits","desc":true}`:                   200,
		`{"op":"cache_stats","node":"g","minutes":15}`:                          200,
		`{"op":"preview","nodes":["g"],"action":"clear","filter":{"all":true}}`: 403,
	} {
		req := httptest.NewRequest("POST", "/api/node-ops", strings.NewReader(input))
		w := httptest.NewRecorder()
		c.nodeOperationAPI(w, req, session{User: "read", Role: "readonly"})
		if w.Code != code {
			t.Fatal(input, w.Code, w.Body.String())
		}
	}
}
