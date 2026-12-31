// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRPCOptionsAndSecretFiles(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Name: "control-a", HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}, Backends: []platform.Node{{Name: "a", URL: "http://localhost:8053"}}, AdminPasswordFile: filepath.Join(dir, "account")}
	cfg.InternalPasswordFile = filepath.Join(dir, "link")
	for name, value := range map[string]string{cfg.AdminPasswordFile: "valid-test-credentials\r\n", cfg.InternalPasswordFile: "only-for-local-communication-test\n"} {
		if e := os.WriteFile(name, []byte(value), 0600); e != nil {
			t.Fatal(e)
		}
	}
	ctl, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer ctl.Links.CloseIdleConnections()
	if ctl.Config.AdminPassword != "" || ctl.Config.RPC.ReadTimeout != 5*time.Second || ctl.rpcTimeout("POST", "/api/records/apply?origin=web") != 15*time.Second || ctl.rpcTimeout("GET", "/api/storage") != 20*time.Second {
		t.Fatal("错误的代理时限或明文密码仍在运行配置")
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.AdminPassword = "another-test-admin" },
		func(c *Config) { c.RPC.ClockWarning = 20 * time.Second },
		func(c *Config) { c.RPC.AlertAfter = -1 },
		func(c *Config) {
			c.Backends = append(c.Backends, platform.Node{Name: "b", URL: "http://LOCALHOST:8053/"})
		},
		func(c *Config) { c.Gateways = []platform.Node{{Name: "c", URL: "http://local.example/status"}} },
	} {
		bad := cfg
		change(&bad)
		if _, e := New(bad); e == nil {
			t.Fatal("接受有冲突的配置")
		}
	}
}
func TestRPCIdentityAndRoutePolicy(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	defer c.Links.CloseIdleConnections()
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "another", URL: "http://127.0.0.1:2"})
	st := map[string]any{"name": "backend-1", "cluster_id": "test", "instance_id": "first"}
	if e := c.checkIdentity("backend-1", st); e != nil {
		t.Fatal(e)
	}
	st["instance_id"] = "new"
	if e := c.checkIdentity("backend-1", st); e == nil {
		t.Fatal("未识别实例变化")
	}
	st["instance_id"] = "first"
	st["name"] = "another"
	if e := c.checkIdentity("another", st); e == nil {
		t.Fatal("重复实例")
	}
	for _, x := range []struct {
		method, path, scope, group string
		backend, ok                bool
	}{
		{"GET", "/api/notices", "", "", false, true}, {"GET", "/api/notices", "management", "", true, false},
		{"GET", "/api/backup", "", "", false, false}, {"POST", "/api/routing/query", "management", "", true, false},
		{"POST", "/api/zones/preview", "management", "test", true, true}, {"POST", "/api/views/apply", "", "", true, false},
		{"GET", "/api/cache", "", "", false, true}, {"POST", "/api/resolve", "", "", true, false},
		{"POST", "/api/control", "", "", false, false}, {"POST", "/api/ha/sync", "", "", true, false},
		{"POST", "/api/routing/test", "management", "test", true, false},
	} {
		rule, ok := matchRoute(x.method, x.path)
		if (ok && rule.allowed(x.backend, x.scope, x.group)) != x.ok {
			t.Fatal(x)
		}
	}
}
func TestRPCInterruptedRefreshSharedAcrossSessions(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		platform.JSON(w, 200, map[string]string{"name": "backend-1", "mode": "standalone"})
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	defer c.Links.CloseIdleConnections()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	one := make(chan struct{})
	go func() { c.refreshNodes(ctx); close(one) }()
	<-started
	cancel()
	select {
	case <-one:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("首个会话取消后仍在等待")
	}
	if !c.nodeOps.refresh.TryLock() {
		close(release)
		t.Fatal("刷新期间持有互斥锁")
	}
	c.nodeOps.refresh.Unlock()
	close(release)
	values, _ := c.refreshNodes(t.Context())
	if values["backend-1"]["name"] != "backend-1" || calls.Load() != 1 {
		t.Fatal("首个会话取消了公共刷新", calls.Load())
	}
}
func TestRPCCommittedButPendingPublication(t *testing.T) {
	const id = "rpc-one"
	var attempts atomic.Int32
	var published atomic.Bool
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			rev := 3
			if published.Load() {
				rev = 4
			}
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "cluster_id": "local", "writable": true, "ha_schema": 2, "revision": 4, "published_revision": rev})
		case "/api/state":
			attempts.Add(1)
			platform.JSON(w, 503, map[string]any{"result": "partial", "id": id, "committed": true, "revision": 4, "error": "已提交，解析发布待核对"})
		case "/api/operations/receipt":
			platform.JSON(w, 200, map[string]any{"id": id, "revision": 4, "found": true, "matched": true, "result": "success"})
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	defer c.Links.CloseIdleConnections()
	if e := c.openJournal(filepath.Join(t.TempDir(), "events.db")); e != nil {
		t.Fatal(e)
	}
	defer c.journal.db.Close()
	req := httptest.NewRequest("PUT", "/api/node?node=backend-1&scope=management&path=/api/state", strings.NewReader(`{"id":"rpc-one","expected":3,"state":{}}`))
	req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatal(w.Code, w.Body)
	}
	var raw []byte
	if e := c.journal.db.QueryRow("SELECT data FROM admin_audit ORDER BY at DESC LIMIT 1").Scan(&raw); e != nil {
		t.Fatal(e)
	}
	var row localAudit
	if e := json.Unmarshal(raw, &row); e != nil || row.Result != "partial" || row.Revision != 4 || len(row.RequestHash) != 64 {
		t.Fatal(e, row.Result, row.Revision)
	}
	for _, ready := range []bool{false, true} {
		published.Store(ready)
		res, e := c.taskReceipt(t.Context(), consoleQuery{ID: row.ID}, session{User: "user", Role: "admin"})
		if e != nil {
			t.Fatal(e)
		}
		payload, _ := json.Marshal(res)
		var receipt struct {
			Committed bool
			Published *bool
		}
		if json.Unmarshal(payload, &receipt) != nil || !receipt.Committed || receipt.Published == nil || *receipt.Published != ready || attempts.Load() != 1 {
			t.Fatal(string(payload), attempts.Load())
		}
	}
}
func TestCommunicationIntervalsAndClockRecovery(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	defer c.Links.CloseIdleConnections()
	c.Config.Retention = time.Hour
	started := time.Now().Add(-time.Minute)
	feed := func(i int, diff int, boot string, reload bool) {
		at := started.Add(time.Duration(i) * time.Second)
		links := []any{map[string]any{"time_offset_ms": diff, "time_uncertainty_ms": 10, "last_success": at.Unix(), "requests": i * 100, "failed": i, "p95_ms": 1.2, "failures": map[string]any{"HTTP_Conflict": i}}}
		c.sampleCommunication("backend-1", at, map[string]any{"boot_id": boot, "reload_error": reload, "links": links}, &Sample{}, "")
	}
	feed(0, 5010, "a", false)
	feed(1, 5010, "a", false)
	feed(1, 5010, "a", false)
	if len(c.alerts) != 0 {
		t.Fatal("重复样本触发时差告警")
	}
	feed(2, 5010, "a", false)
	if len(c.alerts) != 1 {
		t.Fatal(c.alerts)
	}
	feed(3, 25010, "a", true)
	if len(c.alerts) != 2 {
		t.Fatal(c.alerts)
	}
	if point := c.communications["backend-1"].Points[3]; point.Missing || point.Rate != 100 || point.Fails != 1 || point.P95 != 1.2 {
		t.Fatal(point)
	}
	feed(4, 0, "b", false)
	if !c.communications["backend-1"].Points[4].Missing || len(c.alerts) != 2 {
		t.Fatal("跨进程连线或提前恢复")
	}
	feed(5, 0, "b", false)
	if len(c.alerts) != 0 {
		t.Fatal("时差和热更新异常未解除", c.alerts)
	}
	req := httptest.NewRequest("GET", "/api/communication?node=backend-1", nil)
	req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "points") || strings.Contains(w.Body.String(), c.Config.InternalPassword) {
		t.Fatal(w.Code)
	}
}

func TestRPCBackupPublicationReceipt(t *testing.T) {
	var published atomic.Bool
	var writes atomic.Int32
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			rev := 3
			if published.Load() {
				rev = 4
			}
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "writable": true, "ha_schema": 2, "revision": 4, "published_revision": rev})
		case "/api/backup/restore":
			var q recoveryRPC
			if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
				t.Error(e)
				return
			}
			if q.Mode == "apply" {
				writes.Add(1)
				platform.JSON(w, 503, map[string]any{"id": q.ID, "result": "partial", "committed": true, "revision": 4})
			} else if q.Mode == "result" {
				platform.JSON(w, 200, map[string]any{"committed": true, "revision": 4})
			} else {
				t.Error(q.Mode)
			}
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	defer c.Links.CloseIdleConnections()
	c.Config.BackupDir = t.TempDir()
	g, n, e := c.managementTarget(t.Context(), "backend-1", true, "")
	if e != nil {
		t.Fatal(e)
	}
	j, e := c.backupJob(g.Key, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	req := recoveryRPC{Mode: "apply", ID: "backup-rpc", Actor: "user"}
	var result any
	var pending publicationPending
	if err := c.restoreCall(t.Context(), n, req, &result); !errors.As(err, &pending) || pending.revision != 4 {
		t.Fatal(err)
	}
	row := restoreReceipt{ID: req.ID, Actor: req.Actor, Target: n.Name, Revision: pending.revision, Pre: "pre", Source: "source", Result: "partial"}
	if e = j.saveReceipt(row, nil); e != nil {
		t.Fatal(e)
	}
	if !j.reserved(row.Pre) || !j.reserved(row.Source) {
		t.Fatal("待核对文件未保护")
	}
	for _, ok := range []bool{false, true} {
		published.Store(ok)
		value, e := c.finishRecovery(t.Context(), j, g, backupRequest{Op: "result", ID: req.ID}, c.sessions["test"])
		if e != nil {
			t.Fatal(e)
		}
		rec := value.(restoreReceipt)
		if (rec.Result == "success") != ok || rec.pending() == ok || writes.Load() != 1 || j.reserved(row.Pre) == ok {
			t.Fatal(rec, writes.Load())
		}
	}
}
