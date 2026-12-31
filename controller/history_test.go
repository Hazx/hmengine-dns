// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func historyFixture() *Controller {
	c := &Controller{sessions: map[string]session{"history-test": {User: "reader", Role: "readonly", Expires: time.Now().Add(time.Hour)}}, history: map[string][]Sample{}}
	c.Config.Retention = 6 * time.Hour
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "node-a", URL: "http://127.0.0.1:18053"})
	start := time.Now().Add(-6 * time.Hour)
	for i := 0; i < 2161; i++ {
		sample := Sample{Time: start.Add(time.Duration(i) * 10 * time.Second), QPS: float64(i % 10), Metrics: map[string]any{"requests": i}, Status: map[string]any{"name": "node-a", "data_hash": strings.Repeat("a", 64)}}
		if i == 700 {
			sample.Error = "collection unavailable"
		}
		if i == 1000 {
			sample.QPS = 10000
		}
		c.history["node-a"] = append(c.history["node-a"], sample)
	}
	for i := 0; i < 30; i++ {
		c.events = append(c.events, map[string]any{"number": i})
	}
	return c
}

func historyRequest(path string) *http.Request {
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "history-test"})
	return r
}

func TestSummaryAndBoundedTrend(t *testing.T) {
	c := historyFixture()
	h := c.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/history"))
	legacyBytes := w.Body.Len()
	var legacy struct {
		History map[string][]Sample `json:"history"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &legacy); err != nil || len(legacy.History["node-a"]) != 2161 {
		t.Fatal("legacy history changed", err)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/summary"))
	var summary struct {
		Latest map[string]Sample `json:"latest"`
		Events []map[string]any  `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil || len(summary.Latest) != 1 || len(summary.Events) != 10 {
		t.Fatal(err, w.Body)
	}
	if summary.Latest["node-a"].QPS != 0 || summary.Events[0]["number"] != float64(20) {
		t.Fatal(summary)
	}
	if w.Body.Len()*100 > legacyBytes {
		t.Fatal("summary scales with full history")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/trend?node=node-a"))
	var trend struct {
		Points      []trendPoint `json:"points"`
		Total       int          `json:"total"`
		Downsampled bool         `json:"downsampled"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &trend); err != nil || len(trend.Points) != 600 || !trend.Downsampled {
		t.Fatal(err, w.Body)
	}
	gap, peak := false, false
	for _, point := range trend.Points {
		gap = gap || point.Error != ""
		peak = peak || point.QPS == 10000
	}
	if !gap || !peak || trend.Total < 2160 {
		t.Fatal("missing gap or peak", gap, peak, trend.Total)
	}
	if strings.Contains(w.Body.String(), "metrics") || strings.Contains(w.Body.String(), "data_hash") {
		t.Fatal("trend leaks full sample payload")
	}
	query := url.Values{"node": {"node-a"}, "from": {c.history["node-a"][50].Time.Format(time.RFC3339Nano)}, "to": {c.history["node-a"][60].Time.Format(time.RFC3339Nano)}, "points": {"20"}}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/trend?"+query.Encode()))
	if err := json.Unmarshal(w.Body.Bytes(), &trend); err != nil || len(trend.Points) != 11 || trend.Downsampled {
		t.Fatal("time filter", err, w.Body)
	}
}

func TestAllNodeTrends(t *testing.T) {
	c := historyFixture()
	c.Config.Interval = 10 * time.Second
	c.Config.Gateways = []platform.Node{{Name: "gateway"}, {Name: "empty"}}
	start := time.Now().Add(-2 * time.Minute)
	for i, second := range []int{0, 10, 20, 50, 60, 70} {
		c.history["gateway"] = append(c.history["gateway"], Sample{Time: start.Add(time.Duration(second) * time.Second), QPS: float64(i)})
	}
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, historyRequest("/api/trend?all=1&points=2"))
	var data struct {
		Series   map[string][]trendPoint `json:"series"`
		Interval int                     `json:"interval_ms"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.Interval != 10000 || len(data.Series) != 3 ||
		data.Series["empty"] == nil || len(data.Series["empty"]) != 0 || strings.Contains(w.Body.String(), "metrics") {
		t.Fatal(err, w.Body)
	}
	if p := data.Series["gateway"]; len(p) != 2 || p[0].QPS != 2 || p[1].QPS != 5 || !p[1].Break {
		t.Fatal("missing gap after downsampling", p)
	}
	if p := data.Series["node-a"]; len(p) != 2 || p[0].Error == "" || p[1].Break {
		t.Fatal("incorrect error or gap", p)
	}
}

func TestTrendValidationAndAuth(t *testing.T) {
	c := historyFixture()
	h := c.Handler()
	for _, path := range []string{"/api/summary", "/api/trend?node=node-a", "/api/trend?all=1", "/api/history"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
	for _, query := range []string{"all=1&node=node-a", "all=2", "all=1&points=1", "node=node-a&points=1", "node=node-a&points=1201", "node=node-a&points=bad", "node=node-a&from=bad", "node=node-a&to=bad", "node=node-a&from=2030-01-01T00:00:00Z&to=2020-01-01T00:00:00Z"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, historyRequest("/api/trend?"+query))
		if w.Code != 400 {
			t.Fatal(query, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/trend?node=unknown"))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	c.history["node-a"] = nil
	w = httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/trend?node=node-a"))
	if !strings.Contains(w.Body.String(), `"points":[]`) {
		t.Fatal(w.Body)
	}
}

type slowHistoryWriter struct {
	header           http.Header
	entered, release chan struct{}
	once             sync.Once
}

func (w *slowHistoryWriter) Header() http.Header { return w.header }
func (w *slowHistoryWriter) WriteHeader(int)     {}
func (w *slowHistoryWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

func TestSlowMetricResponsesDoNotBlockSessionsOrCollection(t *testing.T) {
	for _, path := range []string{"/api/history", "/api/summary", "/api/trend?node=node-a", "/api/trend?all=1"} {
		t.Run(path, func(t *testing.T) {
			c := historyFixture()
			h := c.Handler()
			w := &slowHistoryWriter{header: http.Header{}, entered: make(chan struct{}), release: make(chan struct{})}
			done := make(chan struct{})
			go func() { h.ServeHTTP(w, historyRequest(path)); close(done) }()
			defer func() { close(w.release); <-done }()
			select {
			case <-w.entered:
			case <-time.After(time.Second):
				t.Fatal("response did not start")
			}
			other := make(chan struct{})
			go func() {
				r := httptest.NewRecorder()
				h.ServeHTTP(r, historyRequest("/api/nodes"))
				c.metricsMu.Lock()
				c.metricsMu.Unlock()
				close(other)
			}()
			select {
			case <-other:
			case <-time.After(time.Second):
				t.Fatal("slow response blocks unrelated work")
			}
		})
	}
}

func TestMetricSnapshotsDuringCollection(t *testing.T) {
	var counter atomic.Uint64
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/metrics" {
			platform.JSON(w, 200, map[string]any{"requests": counter.Add(1), "errors": 0})
		} else {
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "master": "backend-1", "revision": 1})
		}
	}))
	defer target.Close()
	c := controller(t, "readonly", target.URL)
	h := c.Handler()
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for range 20 {
			c.CollectOnce(context.Background())
		}
	}()
	for _, path := range []string{"/api/history", "/api/summary", "/api/trend?node=backend-1", "/api/trend?all=1", "/api/trend?all=1&window=1h", "/api/nodes"} {
		workers.Add(1)
		go func(path string) {
			defer workers.Done()
			for range 20 {
				r := httptest.NewRequest("GET", path, nil)
				r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 {
					t.Errorf("%s: %d", path, w.Code)
					return
				}
			}
		}(path)
	}
	workers.Wait()
}
