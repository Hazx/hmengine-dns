// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestNodeTrendsPreserveExtremaAndMissingSamples(t *testing.T) {
	c := &Controller{history: map[string][]Sample{}, communications: map[string]*commSeries{}}
	c.Config.Name = "controller"
	c.Config.Interval = 2 * time.Second
	comm := &commSeries{Name: c.Config.Name}
	c.communications[comm.Name] = comm
	now := time.Now()
	for i := range 1800 {
		at := now.Add(time.Duration(i-1799) * c.Config.Interval)
		v := 8.0
		switch i {
		case 1751:
			v = 1024
		case 1752:
			v = 0
		}
		row := Sample{Time: at, Metrics: map[string]any{"resources": map[string]any{"cpu_percent": v, "heap_bytes": uint64(100)}}}
		if i == 1766 {
			row.Error = "missing"
		}
		c.history["node"] = append(c.history["node"], row)
		comm.Points = append(comm.Points, commPoint{T: at.UnixMilli(), Fails: v, Rate: 100, Missing: row.Error != ""})
	}
	check := func(stats *nodeTrendStats, count int, peak, low, missing, gap bool) {
		t.Helper()
		if count > 600 || !peak || !low || !missing || !gap {
			t.Fatalf("count=%d peak=%t low=%t missing=%t gap=%t", count, peak, low, missing, gap)
		}
		if stats == nil || stats.Peak == nil || *stats.Peak != 1024 || stats.Minimum == nil || *stats.Minimum != 0 ||
			stats.Average == nil || *stats.Average != (8*1797+1024)/1799.0 || stats.Current == nil || *stats.Current != 8 ||
			stats.PeakTime != comm.Points[1751].T || stats.MinTime != comm.Points[1752].T {
			t.Fatalf("invalid stats %+v", stats)
		}
	}
	w := httptest.NewRecorder()
	c.nodeTrendData(w, httptest.NewRequest("GET", "/api/node-resources?node=node&minutes=60&metric=cpu_percent", nil), session{})
	var data struct {
		Samples []resourcePoint
		Stats   *nodeTrendStats
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	var peak, low, missing, gap bool
	for _, p := range data.Samples {
		peak = peak || p.Values["cpu_percent"] == 1024.0
		low = low || p.Values["cpu_percent"] == 0.0
		missing = missing || p.Values == nil
		gap = gap || p.Break
	}
	check(data.Stats, len(data.Samples), peak, low, missing, gap)
	w = httptest.NewRecorder()
	c.communicationPage(w, httptest.NewRequest("GET", "/api/communication?node=controller&minutes=60&metric=failed", nil), session{})
	var reply struct{ Nodes []commSeries }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || len(reply.Nodes) != 1 {
		t.Fatalf("communication %v", err)
	}
	peak, low, missing, gap = false, false, false, false
	for _, p := range reply.Nodes[0].Points {
		peak = peak || p.Fails == 1024
		low = low || p.Fails == 0
		missing = missing || p.Missing
		gap = gap || p.Break
	}
	check(reply.Nodes[0].Stats, len(reply.Nodes[0].Points), peak, low, missing, gap)
	if len(comm.Points) != 1800 || comm.Points[1751].Fails != 1024 || comm.Points[1767].Break {
		t.Fatal("trend request changed collection history")
	}
}

func TestNodeTrendTimeGapsAndCurrent(t *testing.T) {
	for _, n := range []int{8, 1800} {
		points := make([]nodeReading, n)
		for i := range points {
			at := int64(i) * 10000
			if i >= 3 {
				at += 500000
			}
			points[i] = nodeReading{at: at, value: 8, weight: 1}
		}
		points[n-1].weight = 0
		stats := summarizeNodeTrend("heap_bytes", points, points[n-1].at, 10000)
		if stats.Current != nil || stats.Peak == nil || *stats.Peak != 8 {
			t.Fatal(stats)
		}
		found := false
		for _, p := range points {
			if !p.keep {
				continue
			}
			if p.gap {
				if found || p.at < 530000 {
					t.Fatal("spurious break")
				}
				found = true
			}
		}
		if !found {
			t.Fatal("missing time gap")
		}
	}
	s := commSeries{Points: []commPoint{{T: 1000, Rate: 6, elapsed: 1}, {T: 4000, Rate: 2, elapsed: 3}}}
	s.compactTrend("rate", 10000, 2000)
	if !s.Stats.Stale || s.Stats.Current != nil || s.Stats.Average == nil || *s.Stats.Average != 3 {
		t.Fatal(s.Stats)
	}
	s.compactTrend("offset", 4000, 2000)
	if s.Stats.Average != nil || s.Stats.Current != nil {
		t.Fatal("unknown clock treated as zero")
	}
}

func TestNodePreviewRoleImpactAndAudit(t *testing.T) {
	var commands atomic.Int64
	var changed atomic.Bool
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			ver := "v1"
			if changed.Load() {
				ver = "v2"
			}
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "node_schema": 1, "cluster_id": "one", "control_state": ver, "storage_healthy": true, "paused": commands.Load() > 0})
		case "/api/control":
			var request struct{ ID, Actor, Action, Expected string }
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.ID == "" || request.Actor != "user" || request.Action != "pause" || request.Expected != "v1" {
				t.Error(request)
			}
			commands.Add(1)
			platform.JSON(w, 200, map[string]bool{"ok": true})
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	edge := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, 200, map[string]any{"name": "gw", "node_schema": 1, "backends": []map[string]any{{"name": "backend-1", "healthy": true, "ready": true, "cluster_id": "one"}}})
	}))
	defer edge.Close()
	for _, role := range []string{"readonly", "operator"} {
		c := controller(t, role, server.URL)
		c.Config.Gateways = []platform.Node{{Name: "gw", URL: edge.URL}}
		if e := c.openJournal(filepath.Join(t.TempDir(), "events.db")); e != nil {
			t.Fatal(e)
		}
		defer c.journal.db.Close()
		call := func(v any, want int, resp any) {
			t.Helper()
			raw, _ := json.Marshal(v)
			req := httptest.NewRequest("POST", "/api/node-ops", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, req)
			if w.Code != want {
				t.Fatalf("want %d got %d %s", want, w.Code, w.Body.String())
			}
			if resp != nil {
				if err := json.Unmarshal(w.Body.Bytes(), resp); err != nil {
					t.Fatal(err)
				}
			}
		}
		q := nodeOperation{Op: "preview", Nodes: []string{"backend-1"}, Action: "pause"}
		if role == "readonly" {
			call(q, 403, nil)
			continue
		}
		var plans []nodeTicket
		call(q, 200, &plans)
		if len(plans) != 1 || !plans[0].Risk || len(plans[0].Impact) == 0 {
			t.Fatal(plans)
		}
		goq := nodeOperation{Op: "execute", ID: plans[0].ID}
		call(goq, 400, nil)
		goq.Confirm = true
		changed.Store(true)
		var result nodeOutcome
		call(goq, 200, &result)
		if result.Result != "skipped" || commands.Load() != 0 {
			t.Fatal(result)
		}
		changed.Store(false)
		call(q, 200, &plans)
		goq.ID = plans[0].ID
		for range 2 {
			call(goq, 200, &result)
			if result.Result != "success" || commands.Load() != 1 {
				t.Fatal(result)
			}
		}
		logs, e := c.nodeLogs("backend-1", 1)
		if e != nil || len(logs) != 2 {
			t.Fatal(logs, e)
		}
	}
}
func TestNodeMaintenanceSignals(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	data := Sample{Status: map[string]any{"paused": true, "maintenance": map[string]any{"reason": "升级"}, "storage_healthy": false}}
	c.measure("backend-1", &data, nil, latencyHistogram{}, nil)
	if _, ok := c.alerts[alertKey{Node: "backend-1", Kind: "maintenance"}]; !ok {
		t.Fatal("维护未标注")
	}
	if _, ok := c.alerts[alertKey{Node: "backend-1", Kind: "storage_error"}]; !ok {
		t.Fatal("不应屏蔽存储异常")
	}
	if _, ok := c.alerts[alertKey{Node: "backend-1", Kind: "paused"}]; ok {
		t.Fatal("重复暂停告警")
	}
}

type nodeTimeoutTransport struct{ next http.RoundTripper }

func (t nodeTimeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/api/control" {
		return nil, context.DeadlineExceeded
	}
	return t.next.RoundTrip(r)
}
func TestNodeTimeoutReceiptAndCompatibility(t *testing.T) {
	var legacy atomic.Bool
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			s := map[string]any{"name": "backend-1", "cluster_id": "one", "control_state": "ok", "storage_healthy": true, "paused": false}
			if !legacy.Load() {
				s["node_schema"] = 1
			}
			platform.JSON(w, 200, s)
		case "/api/control/receipt":
			platform.JSON(w, 200, map[string]any{"found": true, "result": "success", "actor": "user", "action": "refresh"})
		default:
			t.Error("不应重复下发指令")
		}
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	c.Client.Transport = nodeTimeoutTransport{c.Client.Transport}
	if err := c.openJournal(filepath.Join(t.TempDir(), "events.db")); err != nil {
		t.Fatal(err)
	}
	defer c.journal.db.Close()
	q := nodeOperation{Action: "refresh", Nodes: []string{"backend-1"}}
	user := c.sessions["test"]
	rows, e := c.previewNode(t.Context(), q, user.User)
	if e != nil || len(rows) != 1 {
		t.Fatal(e)
	}
	v, e := c.executeNode(t.Context(), nodeOperation{ID: rows[0].ID}, user)
	if e != nil || v.Result != "timeout" {
		t.Fatal(e, v)
	}
	for range 2 {
		a, e := c.checkOperation(t.Context(), v.ID, user)
		if e != nil || a.Result != "success" {
			t.Fatal(a, e)
		}
	}
	legacy.Store(true)
	preview, e := c.previewNode(t.Context(), q, user.User)
	if e != nil || preview[0].Result != "skipped" {
		t.Fatal(e, preview)
	}
	if _, e := c.executeNode(t.Context(), nodeOperation{ID: preview[0].ID}, user); e == nil {
		t.Fatal("旧节点越过预览")
	}
}
func TestNodeControllerSample(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	c.collectControllerResources()
	if len(c.nodeOps.local) != 1 || c.nodeOps.local[0].Values["heap_bytes"] == nil || c.nodeOps.local[0].Values["goroutines"] == nil {
		t.Fatal("未采集运行时资源")
	}
	raw := []byte(`{"id":"forced","actor":"user","target":"backend-1","force":true}`)
	if _, e := c.startSwitch("backend-1", raw, c.sessions["test"], "other"); e == nil {
		t.Fatal("强制覆盖须核对保留节点")
	}
}
