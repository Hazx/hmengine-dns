// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hmengine-dns/gateway/internal/platform"
)

func TestCacheWindowCrossesMidnightWithoutReset(t *testing.T) {
	start := time.Date(2027, 1, 1, 23, 59, 55, 0, time.FixedZone("local", 8*3600))
	w := newCacheWindow(start)
	w.record(start.Add(10*time.Second), 100, 5, 0, 0)
	view := w.view(start.Add(15*time.Second), 120, 6, 0, 0)
	if view.CacheHits != 120 || view.Stale != 6 || view.CoveredSeconds != 15 || view.Complete || view.AsOf.Day() != 2 {
		t.Fatal(view)
	}
}

func TestCacheWindowRollingAndBoundedOverManyDays(t *testing.T) {
	start := time.Now()
	w := newCacheWindow(start)
	for tick := 1; tick <= 7*8640; tick++ {
		w.record(start.Add(time.Duration(tick)*cacheWindowStep), uint64(tick+999), uint64(tick), 0, uint64(tick)*3)
		if tick >= 8641 {
			view := w.view(start.Add(time.Duration(tick)*cacheWindowStep), uint64(tick+999), uint64(tick), 0, uint64(tick)*3)
			if !view.Complete || view.CacheHits != 8640 || view.Requests != 25920 || view.Stale != 8640 || view.CoveredSeconds != 86400 {
				t.Fatalf("tick=%d %+v", tick, view)
			}
		}
	}
	if w.count != cacheWindowCapacity || len(w.samples) != 8641 {
		t.Fatal("window grew", w.count)
	}
}

func TestCacheWindowGapsRestartAndPrecision(t *testing.T) {
	start := time.Now()
	w := newCacheWindow(start)
	w.record(start.Add(time.Hour), 100, 10, 0, 0)
	view := w.view(start.Add(49*time.Hour), 1000, 100, 0, 0)
	if view.Available || view.CacheHits != 0 || view.CoveredSeconds != 0 || view.Complete {
		t.Fatal("unknown period counted", view)
	}
	w.record(start.Add(49*time.Hour), 1000, 100, 0, 0)
	view = w.view(start.Add(49*time.Hour+time.Minute), 1020, 102, 0, 0)
	if view.CacheHits != 20 || view.Stale != 2 || view.CoveredSeconds != 60 || view.Complete {
		t.Fatal(view)
	}
	fresh := newCacheWindow(start.Add(50 * time.Hour))
	view = fresh.view(start.Add(50*time.Hour+time.Second), 7, 1, 0, 0)
	if view.CacheHits != 7 || view.CoveredSeconds != 1 || view.Complete {
		t.Fatal("restart retained old process", view)
	}
	full := newCacheWindow(start)
	for i := 1; i <= 8640; i++ {
		full.record(start.Add(time.Duration(i)*cacheWindowStep), uint64(i), 0, uint64(i)*2, 0)
	}
	view = full.view(start.Add(24*time.Hour+5*time.Second), 8645, 0, 17290, 0)
	if !view.Complete || view.CoveredSeconds != 86395 || view.From.Before(view.AsOf.Add(-24*time.Hour)) || view.Blocked != 17288 || view.CacheHits != 8644 {
		t.Fatal("window boundary", view)
	}
}

func TestCacheWindowUint64AndDecimalJSON(t *testing.T) {
	start := time.Now()
	w := newCacheWindow(start)
	view := w.view(start.Add(time.Second), 9007199254740993, 0, 0, 0)
	raw, err := json.Marshal(view)
	if err != nil || !strings.Contains(string(raw), `"cache_hits":"9007199254740993"`) {
		t.Fatal(string(raw), err)
	}
	w.samples[0].hits = math.MaxUint64 - 4
	if got := w.view(start.Add(time.Second), 3, 0, 0, 0).CacheHits; got != 8 {
		t.Fatal("counter wrap", got)
	}
}

func testWindowGateway(t *testing.T) *Gateway {
	t.Helper()
	g, err := New(Config{InternalPassword: "local-window-password-123456", Name: "gateway-test", Backends: []platform.Node{{Name: "backend-test", URL: "http://127.0.0.1:9"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestCacheWindowSignedMetricsAndCumulativeCompatibility(t *testing.T) {
	g := testWindowGateway(t)
	g.Metrics.Requests.Store(321)
	g.Metrics.Hits.Store(123)
	g.Metrics.Stale.Store(7)
	server := httptest.NewServer(g.Handler())
	defer server.Close()
	client := &http.Client{Transport: platform.NewTransport(g.Config.InternalPassword, nil)}
	response, err := client.Get(server.URL + "/api/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var data struct {
		Hits   uint64          `json:"cache_hits"`
		Stale  uint64          `json:"stale"`
		Window cacheWindowView `json:"cache_window"`
	}
	if err = json.NewDecoder(response.Body).Decode(&data); err != nil || response.StatusCode != 200 || data.Hits != 123 || data.Stale != 7 || data.Window.CacheHits != 123 || data.Window.Stale != 7 || data.Window.Schema != 1 || data.Window.Requests != 321 {
		t.Fatal(data, err)
	}
	client.CloseIdleConnections()
}

func TestCacheWindowConcurrentReadsAndCounterUpdates(t *testing.T) {
	g := testWindowGateway(t)
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 10000 {
				g.Metrics.Hits.Add(1)
				g.Metrics.Stale.Add(1)
			}
		}()
	}
	for range 3 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 500 {
				g.sampleCacheWindow()
				g.cacheWindowSnapshot()
			}
		}()
	}
	workers.Wait()
	view := g.cacheWindowSnapshot()
	if view.CacheHits != 80000 || view.Stale != 80000 {
		t.Fatal(view)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.collectCacheWindow(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("collector did not stop")
	}
}
