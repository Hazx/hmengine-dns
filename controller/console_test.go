// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hmengine-dns/controller/internal/platform"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func consolePost(h http.Handler, cookie, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/console", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: "hm_dns", Value: cookie})
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestConsoleHundredSessions(t *testing.T) {
	var calls atomic.Int32
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		platform.JSON(w, 200, map[string]any{"name": "backend-1", "master": "backend-1", "mode": "standalone", "revision": 3})
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	h := c.Handler()
	for i := range 100 {
		c.sessions[fmt.Sprint(i)] = session{User: fmt.Sprint(i), Role: "admin", Expires: time.Now().Add(time.Hour)}
	}
	ctx, cancel := context.WithCancel(t.Context())
	go c.synchronizationSnapshot(ctx, false)
	<-entered
	cancel()
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/api/sync-status", nil)
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: fmt.Sprint(id)})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"master":"backend-1"`) {
				t.Error("状态采集异常", w.Body.String())
			}
		}(i)
	}
	close(gate)
	wg.Wait()
	if calls.Load() != 1 || len(c.console.users) != 0 {
		t.Fatal("采集未合并或请求未释放", calls.Load())
	}
	c.syncVersion.Add(1)
	c.synchronizationSnapshot(t.Context(), false)
	if calls.Load() != 2 {
		t.Fatal("写后仍在使用旧快照")
	}
}
func TestConsolePermissionAndSessions(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:8053")
	c.sessions["admin"] = session{User: "admin", Role: "admin", DiagnosticSession: "private", Expires: time.Now().Add(time.Hour)}
	h := c.Handler()
	for _, op := range []string{"sessions", "revoke", "alert", "report", "tasks", "check", "receipt"} {
		if w := consolePost(h, "test", fmt.Sprintf(`{"op":"%s"}`, op)); w.Code != 403 {
			t.Fatal(op, w.Code)
		}
	}
	r := httptest.NewRequest("GET", "/api/me", nil)
	r.Header.Set("X-HM-Session", "wrong")
	r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "admin"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("旧标签页身份")
	}
	if w = consolePost(h, "admin", `{"op":"sessions"}`); w.Code != 200 || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Body)
	}
	if w = consolePost(h, "admin", `{"op":"revoke","action":"others","user":"user"}`); w.Code != 200 || len(c.sessions) != 1 {
		t.Fatal(w.Body)
	}
}
func TestConsoleReportMarks(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:8053")
	path := filepath.Join(t.TempDir(), "events.db")
	if err := c.openJournal(path); err != nil {
		t.Fatal(err)
	}
	h := c.Handler()
	c.alert("backend-1", "dns_error_rate", true, "secret.example.org")
	c.flushEvents()
	get := func() alertNotice {
		t.Helper()
		var pulse struct{ Alerts []alertNotice }
		raw := consolePost(h, "test", `{"op":"pulse"}`)
		if err := json.Unmarshal(raw.Body.Bytes(), &pulse); err != nil || len(pulse.Alerts) != 1 {
			t.Fatal(raw.Body)
		}
		return pulse.Alerts[0]
	}
	id := get().ID
	if w := consolePost(h, "test", fmt.Sprintf(`{"op":"alert","id":"%s","action":"mute","minutes":15}`, id)); w.Code != 200 || get().Mark.Action != "mute" {
		t.Fatal(w.Body)
	}
	c.journal.db.Close()
	if e := c.openJournal(path); e != nil {
		t.Fatal(e)
	}
	defer c.journal.db.Close()
	if get().Mark.Action != "mute" {
		t.Fatal("重启后未保留静默")
	}
	c.alert("backend-1", "dns_error_rate", false, nil)
	c.alert("backend-1", "dns_error_rate", true, nil)
	if x := get(); x.Mark.Action != "" || x.ID == id {
		t.Fatal("新的告警周期应重新提醒")
	}
	w := consolePost(h, "test", `{"op":"report","hours":6,"parts":["nodes","health","events","backup"]}`)
	zr, e := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if e != nil {
		t.Fatal(e, w.Code)
	}
	for _, f := range zr.File {
		stream, _ := f.Open()
		raw, _ := io.ReadAll(stream)
		stream.Close()
		for _, text := range []string{"127.0.0.1", "secret.example.org", "secret-backend-token", path} {
			if bytes.Contains(raw, []byte(text)) {
				t.Fatal("未脱敏", f.Name)
			}
		}
	}
}

func TestConsoleSharedSearchCancellation(t *testing.T) {
	var entered atomic.Int32
	gate := make(chan struct{})
	stop := make(chan struct{})
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if entered.Add(1) == 1 {
			close(gate)
		}
		<-stop
		platform.JSON(w, 200, map[string]int{"revision": 42})
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, _, err := c.searchRead(ctx, c.Config.Backends[0], nil, "local"); first <- err }()
	<-gate
	done := make(chan error, 1)
	go func() { _, _, err := c.searchRead(t.Context(), c.Config.Backends[0], nil, "local"); done <- err }()
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		c.console.mu.Lock()
		count := 0
		for _, f := range c.console.searches {
			count = f.waiters
		}
		c.console.mu.Unlock()
		if count == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	err := <-first
	close(stop)
	if err == nil || <-done != nil || entered.Load() != 1 {
		t.Fatal("查询取消影响公共读取")
	}
	c.console.mu.Lock()
	defer c.console.mu.Unlock()
	if len(c.console.searches) != 0 {
		t.Fatal("读取未释放")
	}
}
func TestConsoleTasksAndLimits(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:8053")
	if err := c.openJournal(filepath.Join(t.TempDir(), "events.db")); err != nil {
		t.Fatal(err)
	}
	defer c.journal.db.Close()
	me := c.sessions["test"]
	req := httptest.NewRequest("POST", "/api/node?group=local", nil)
	req.Header.Set("X-HM-Receipt", strings.Repeat("d", 64))
	done := c.trackProxy(req, me, "/api/records/apply", []byte(`{"id":"task-one","action":"save"}`))
	if c.consolePulse(me)["running"] != 1 {
		t.Fatal("缺少进行中任务")
	}
	w := httptest.NewRecorder()
	aw := &auditWriter{ResponseWriter: w}
	aw.WriteHeader(502)
	done(aw, "backend-1")
	raw := consolePost(c.Handler(), "test", `{"op":"tasks"}`).Body.String()
	if !strings.Contains(raw, "task-one") || !strings.Contains(raw, "unknown") || !strings.Contains(raw, "business") || strings.Contains(raw, strings.Repeat("d", 64)) {
		t.Fatal(raw)
	}
	if c.consolePulse(me)["running"] != 0 {
		t.Fatal("任务未释放")
	}
	for range 24 {
		if !c.console.admit("one", req) {
			t.Fatal("拒绝容量内的请求")
		}
	}
	if c.console.admit("one", req) || !c.console.admit("other", req) {
		t.Fatal("账号之间应独立限制")
	}
	for range 24 {
		c.console.leave("one", req)
	}
	c.console.leave("other", req)
	if len(c.console.users) != 0 {
		t.Fatal("并发计数未回收")
	}
}
