// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"hmengine-dns/controller/internal/platform"
)

func TestLatencyDebounce(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:8053")
	if c.Config.LatencyCritical != 1500 || c.Config.LatencyThreshold != 250 || c.Config.LatencyConsecutive != 3 || c.Config.LatencyRecovery != 2 {
		t.Fatal("defaults")
	}
	var state alertStreak
	check := func(value float64, level string, events int) {
		t.Helper()
		if value < 0 {
			c.updateLatency("a", pathSource{}, &state, nil, nil)
		} else {
			c.updateLatency("a", pathSource{}, &state, &value, nil)
		}
		_, found := c.alerts[alertKey{Node: "a", Kind: level}]
		if len(c.events) != events || (level != "" && (!found || len(c.alerts) != 1)) || level == "" && len(c.alerts) != 0 {
			t.Fatal(value, c.alerts, c.events)
		}
	}
	const ordinary = "dns_latency"
	const critical = "dns_latency_critical"
	check(300, "", 0)
	check(250, "", 0)
	check(1500, "", 0)
	check(400, "", 0)
	check(500, ordinary, 1)
	check(-1, ordinary, 1)
	check(350, ordinary, 1)
	check(2000, critical, 2)
	check(2000, critical, 2)
	check(500, critical, 2)
	check(50, critical, 2)
	check(-1, critical, 2)
	check(250, "", 3)
	check(2000, critical, 4)
	check(30, critical, 4)
	check(100, "", 5)
	if c.events[2]["kind"] != "dns_latency_critical_recovered" {
		t.Fatal(c.events)
	}
	c.Config.LatencyConsecutive = 2
	c.Config.LatencyRecovery = 1
	check(300, "", 5)
	check(500, ordinary, 6)
	check(100, "", 7)
	limit := 10000.
	c.updateLatency("a", pathSource{}, &state, nil, &limit)
	check(-1, critical, 8)
}

func TestReadOnlyUpstreamStats(t *testing.T) {
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/upstream-stats" {
			t.Error(r.Method, r.URL.Path)
		}
		platform.JSON(w, 200, map[string]string{"node": "backend-1"})
	}))
	defer server.Close()
	c := controller(t, "readonly", server.URL)
	handler := c.Handler()
	for _, method := range []string{"GET", "POST"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/node?node=backend-1&path=/api/upstream-stats", nil)
		req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, req)
		var result map[string]string
		if method == "GET" && (w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["node"] != "backend-1") {
			t.Fatal(w.Code, w.Body)
		}
		if method == "POST" && w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
}
