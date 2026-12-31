// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func testJournal(t *testing.T, file string, limit int) *Controller {
	t.Helper()
	c := historyFixture()
	c.events = nil
	c.Config.EventDays = 30
	c.Config.EventLimit = limit
	if err := c.openJournal(file); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.journal.db.Close() })
	return c
}
func eventsFor(t *testing.T, c *Controller, q string) eventPage {
	t.Helper()
	result, err := c.queryEvents(historyRequest("/api/events?" + q))
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func TestEventHistoryRecoveryAndRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "events.db")
	c := testJournal(t, file, 100)
	src := pathSource{Path: "upstream", Protocol: "https", Group: "default", Tier: "primary", Address: "resolver.test", ID: "test-id"}
	k := alertKey{Node: "node-a", Kind: "upstream_failure", Source: src}
	c.setAlert(k, true, map[string]float64{"requests": 3, "failures": 2, "timeouts": 2})
	c.flushEvents()
	if p := eventsFor(t, c, "active=1&q=RESOLVER&category=上游异常&level=提醒"); p.Total != 1 || p.Rows[0]["started"] == nil {
		t.Fatal(p)
	}
	c.journal.db.Close()
	c = testJournal(t, file, 100)
	if c.pathStates[k.Node][src].failure.active != k.Kind || len(c.events) != 1 {
		t.Fatal(c.alerts, c.events)
	}
	c.setAlert(k, true, 1)
	c.setAlert(k, false, nil)
	c.flushEvents()
	if p := eventsFor(t, c, "active=1"); p.Total != 0 {
		t.Fatal(p)
	}
	p := eventsFor(t, c, "node=node-a&dir=asc")
	if p.Total != 2 || p.Rows[0]["ended"] == nil || p.Rows[1]["level"] != "恢复" || p.Rows[1]["started"] != p.Rows[0]["started"] {
		t.Fatal(p)
	}
	if p := eventsFor(t, c, "q=持续超时"); p.Total != 1 {
		t.Fatal(p)
	}
}
func TestRetireRemovedUpstream(t *testing.T) {
	c := testJournal(t, filepath.Join(t.TempDir(), "events.db"), 100)
	key := alertKey{Node: "node-a", Kind: "upstream_failure", Source: pathSource{Path: "upstream", Address: "resolver.test"}}
	c.setAlert(key, true, nil)
	c.endMonitoring(key)
	c.flushEvents()
	p := eventsFor(t, c, "")
	if p.Total != 1 || p.Rows[0]["retired"] == nil || p.Rows[0]["ended"] == nil {
		t.Fatal(p)
	}
}

func TestEventPagingSearchRetentionAndAuth(t *testing.T) {
	c := testJournal(t, filepath.Join(t.TempDir(), "events.db"), 53)
	for i := 0; i < 60; i++ {
		c.event(fmt.Sprintf("n-%02d", i), "master_change", "new")
	}
	c.flushEvents()
	if p := eventsFor(t, c, "size=25&page=5&sort=node&dir=asc&q=变更"); p.Page != 3 || p.Total != 53 || len(p.Rows) != 3 || p.Rows[0]["node"] != "n-57" {
		t.Fatal(p)
	}
	if p := eventsFor(t, c, "q=%25"); p.Total != 0 {
		t.Fatal(p)
	}
	if p := eventsFor(t, c, "from="+url.QueryEscape(time.Now().Add(time.Hour).Format(time.RFC3339))); p.Total != 0 {
		t.Fatal(p)
	}
	h := c.Handler()
	for _, query := range []string{"sort=bad", "size=1", "page=-1", "dir=bad", "from=bad", "to=bad"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, historyRequest("/api/events?"+query))
		if w.Code != 400 {
			t.Fatal(query, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/events", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, historyRequest("/api/events"))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if err := c.pruneEvents(time.Now().AddDate(0, 0, 31)); err != nil {
		t.Fatal(err)
	}
	if p := eventsFor(t, c, ""); p.Total != 0 {
		t.Fatal(p)
	}
}
func TestPersistIncidentAndEscalation(t *testing.T) {
	c := testJournal(t, filepath.Join(t.TempDir(), "events.db"), 100)
	round := time.Now()
	k := alertKey{Node: "g", Source: pathSource{Path: "forward"}, Kind: "forward_latency"}
	c.setAlert(k, true, 10)
	delete(c.alerts, k)
	k.Kind += "_critical"
	c.setAlert(k, true, forwardAlert{Samples: 12, SlowFailures: 1})
	c.endMonitoring(alertKey{Node: "old", Kind: "upstream_failure", Source: pathSource{Path: "upstream"}})
	c.alert("g", "dns_error_rate", true, .2)
	c.linkForwardEvents(round)
	c.flushEvents()
	c.setAlert(k, false, nil)
	c.alert("g", "dns_error_rate", false, nil)
	c.flushEvents()
	p := eventsFor(t, c, "dir=asc")
	if p.Total != 5 || p.Rows[1]["incident"] == nil || p.Rows[1]["incident"] != p.Rows[4]["incident"] || p.Rows[0]["ended"] == nil {
		t.Fatal(p)
	}
	if p := eventsFor(t, c, "active=1"); p.Total != 0 {
		t.Fatal(p)
	}
}
