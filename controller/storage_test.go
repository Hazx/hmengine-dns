// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/audit"
	"hmengine-dns/controller/internal/platform"
)

func TestJournalPragmasSurviveConnectionRotation(t *testing.T) {
	c := testJournal(t, filepath.Join(t.TempDir(), "事件 # 100%", "events.db"), 100)
	ro, err := c.auditReadDB()
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	verify := func(db *sql.DB, queryOnly int) {
		t.Helper()
		db.SetMaxIdleConns(0)
		for range 2 {
			var timeout, fk, sync, readonly int
			var journal, version string
			err := db.QueryRow(`SELECT busy_timeout.timeout, foreign_keys, synchronous, query_only, journal_mode, sqlite_version()
			FROM pragma_busy_timeout busy_timeout, pragma_foreign_keys, pragma_synchronous, pragma_query_only, pragma_journal_mode`).Scan(&timeout, &fk, &sync, &readonly, &journal, &version)
			if err != nil || timeout != 3000 || fk != 1 || sync != 2 || readonly != queryOnly || journal != "wal" || version == "" || version != c.journal.sqliteVersion {
				t.Fatalf("连接状态 %d %d %d %d %s %s %v", timeout, fk, sync, readonly, journal, version, err)
			}
		}
	}
	verify(c.journal.db, 0)
	verify(ro, 1)
	if _, err := ro.Exec("DELETE FROM node_log"); err == nil {
		t.Fatal("只读连接接受了写入")
	}
}

func TestStorageMaintenanceByTargetAndReceipt(t *testing.T) {
	var applied, reads atomic.Int64
	var old, wrong atomic.Bool
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			name := "replica"
			if wrong.Load() {
				name = "other"
			}
			st := map[string]any{"name": name, "master": "backend-1", "writable": false, "storage_healthy": true}
			if !old.Load() {
				st["storage"] = map[string]any{"schema": 1}
			}
			platform.JSON(w, 200, st)
		case "/api/storage":
			reads.Add(1)
			platform.JSON(w, 200, map[string]any{"schema": 1, "sqlite_version": "3.x"})
		default:
			var q storageRequest
			if e := json.NewDecoder(r.Body).Decode(&q); e != nil || q.Actor != "operator1" || q.ID != "maint-1" {
				t.Errorf("身份或请求参数错误 %+v %v", q, e)
			}
			switch r.URL.Path {
			case "/api/storage/preview":
				if q.Action != "retry" || q.EventID != "event1" || q.Token != "" {
					t.Error(q)
				}
				platform.JSON(w, 200, map[string]string{"token": "preview-token"})
			case "/api/storage/execute":
				applied.Add(1)
				if q.Token != "preview-token" || q.Database != "audit" {
					t.Error(q)
				}
				// 响应未携带正确 ID，不得误报成功或自动重试。
				platform.JSON(w, 200, map[string]string{"id": "other-id", "result": "success"})
			case "/api/storage/receipt":
				platform.JSON(w, 200, map[string]string{"id": q.ID, "result": "success", "message": "已转存"})
			default:
				t.Error(r.URL.Path)
			}
		}
	}))
	defer server.Close()
	c := controller(t, "readonly", "http://127.0.0.1:1")
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "replica", URL: server.URL})
	c.Config.Gateways = []platform.Node{{Name: "edge", URL: server.URL}}
	c.sessions["op"] = session{User: "op", Role: "operator", Expires: time.Now().Add(time.Hour)}
	c.sessions["admin1"] = session{User: "operator1", Role: "admin", Expires: time.Now().Add(time.Hour)}
	call := func(who, method, node, op, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/node?node="+node+"&path=/api/storage"+op, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "hm_dns", Value: who})
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("请求 %s 期望 %d 收到 %d %s", op, want, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	call("test", "GET", "replica", "", "", 403)
	call("op", "GET", "edge", "", "", 400)
	call("op", "GET", "replica", "&scope=management", "", 400)
	call("op", "GET", "replica", "", "", 200)
	old.Store(true)
	call("admin1", "GET", "replica", "", "", 409)
	old.Store(false)
	wrong.Store(true)
	call("admin1", "GET", "replica", "", "", 409)
	wrong.Store(false)
	if reads.Load() != 1 {
		t.Fatal("向错误目标发起读取")
	}
	q := `{"id":"maint-1","Actor":"fake","action":"retry","database":"audit","event_id":"event1"`
	call("op", "POST", "replica", "/preview", q+"}", 403)
	call("admin1", "POST", "replica", "/preview", q+"}", 200)
	call("admin1", "POST", "replica", "/execute", q+"}", 400)
	call("admin1", "POST", "replica", "/execute", q+`,"confirm":true}`, 400)
	call("admin1", "POST", "replica", "/preview", q+`,"sql":"select 1"}`, 400)
	call("admin1", "POST", "replica", "/preview", `{"id":"maint-1","action":"restore","database":"all"}`, 400)
	execute := q + `,"confirm":true,"token":"preview-token"}`
	call("admin1", "POST", "replica", "/execute", execute, 503)
	if err := c.openJournal(filepath.Join(t.TempDir(), "events.db")); err != nil {
		t.Fatal(err)
	}
	defer c.journal.db.Close()
	call("op", "POST", "replica", "/execute", execute, 403)
	for range 2 {
		result := call("admin1", "POST", "replica", "/execute", execute, 200)
		if !strings.Contains(result, `"result":"unknown"`) || strings.Contains(result, "preview-token") {
			t.Fatal(result)
		}
	}
	call("admin1", "POST", "replica", "/execute", strings.Replace(execute, "event1", "event2", 1), 409)
	if applied.Load() != 1 {
		t.Fatal("存储操作重复执行", applied.Load())
	}
	call("admin1", "POST", "backend-1", "/receipt", `{"id":"maint-1"}`, 404)
	call("admin1", "POST", "replica", "/receipt", `{"id":"maint-1"}`, 200)
	row, err := c.nodeOutcome("maint-1")
	if err != nil || row.Name != "replica" || row.Actor != "operator1" || row.Action != "storage.retry" || row.Result != "success" || !row.High || row.Duration < 0 {
		t.Fatalf("原操作回执不匹配 %+v %v", row, err)
	}
}

func TestStorageAlertBoundariesAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	c := testJournal(t, path, 100)
	c.Config.LatencyConsecutive = 2
	c.Config.LatencyRecovery = 2
	send := func(rows ...any) {
		c.storageAlerts("node-a", map[string]any{"storage": map[string]any{"schema": 1, "alerts": rows}})
		c.flushEvents()
	}
	warn := map[string]any{"code": "storage_wal", "database": "business", "severity": "warning", "message": "业务日志大"}
	err := map[string]any{"code": "storage_wal", "database": "audit", "severity": "critical", "message": "审计日志大"}
	send(warn, warn, err)
	if len(c.alerts) != 1 {
		t.Fatal(c.alerts)
	}
	send(warn, warn, err)
	send(warn, err)
	if len(c.alerts) != 2 || len(c.events) != 2 {
		t.Fatal(c.events)
	}
	p := eventsFor(t, c, "active=1&category=存储异常&level=严重")
	if p.Total != 1 || !strings.Contains(p.Rows[0]["message"].(string), "审计日志大") {
		t.Fatal(p)
	}
	// 升级同一库的告警不合成恢复条目。
	urgent := map[string]any{"code": "storage_wal", "database": "business", "severity": "critical", "message": "业务日志异常"}
	send(urgent, warn, err)
	if len(c.events) != 3 || len(c.alerts) != 2 {
		t.Fatal(c.events)
	}
	c.journal.db.Close()
	c = testJournal(t, path, 100)
	c.Config.LatencyRecovery = 2
	if len(c.alerts) != 2 {
		t.Fatal("未恢复活动告警", c.alerts)
	}
	c.storageAlerts("node-a", map[string]any{})
	c.storageAlerts("node-a", map[string]any{"storage": map[string]any{"schema": 1}})
	send(err)
	if len(c.alerts) != 2 {
		t.Fatal("未报告数据被当成恢复", c.alerts)
	}
	send(err)
	if p := eventsFor(t, c, "level=恢复"); p.Total != 1 || !strings.Contains(p.Rows[0]["message"].(string), "业务库") {
		t.Fatal(p)
	}
	send()
	send()
	if len(c.alerts) != 0 || eventsFor(t, c, "level=恢复").Total != 2 {
		t.Fatal(c.events)
	}
}

func TestStorageSampleDeduplication(t *testing.T) {
	c := &Controller{}
	c.Config.LatencyConsecutive = 2
	c.Config.LatencyRecovery = 2
	queue := map[string]any{"code": "storage_audit_pending", "database": "audit", "severity": "warning"}
	failure := map[string]any{"code": "storage_unavailable", "database": "audit", "severity": "critical"}
	v := map[string]any{"schema": 1, "alerts": []any{queue, failure}, "at": 1}
	st := map[string]any{"storage": v, "audit_error": "原接口报告的相同问题"}
	for range 3 {
		c.storageAlerts("node-a", st)
	}
	if len(c.alerts) != 1 || len(c.events) != 1 {
		t.Fatal("重复采样或旧接口重复告警", c.events)
	}
	v["at"] = 2
	c.storageAlerts("node-a", st)
	if len(c.alerts) != 2 {
		t.Fatal(c.alerts)
	}
	v["at"] = 3
	v["alerts"] = []any{}
	delete(st, "audit_error")
	for range 3 {
		c.storageAlerts("node-a", st)
	}
	if len(c.alerts) != 2 {
		t.Fatal("重复采样提前恢复", c.alerts)
	}
	v["at"] = 4
	c.storageAlerts("node-a", st)
	if len(c.alerts) != 0 {
		t.Fatal(c.alerts)
	}
}

func TestStorageAuditBranchAuthority(t *testing.T) {
	var legacy, down, conflict atomic.Bool
	makeNode := func(name string) *httptest.Server {
		return httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			isMaster := name == "backend-1"
			switch r.URL.Path {
			case "/api/status":
				st := map[string]any{"name": name, "master": "backend-1", "mode": "pair", "cluster_id": "test-pair", "writable": isMaster, "storage_healthy": true}
				if !legacy.Load() {
					st["storage"] = map[string]any{"schema": 1}
				}
				platform.JSON(w, 200, st)
			case "/api/audit/query":
				if isMaster && down.Load() {
					platform.JSON(w, 503, map[string]string{"error": "不可用"})
					return
				}
				d := audit.Detail{Note: name, Changes: []audit.Delta{{CanBefore: !conflict.Load(), CanAfter: !conflict.Load()}}}
				platform.JSON(w, 200, d)
			default:
				t.Error("不应有写入", r.URL.Path)
			}
		}))
	}
	master, replica := makeNode("backend-1"), makeNode("replica")
	defer master.Close()
	defer replica.Close()
	c := controller(t, "admin", master.URL)
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "replica", URL: replica.URL})
	x := &auditSnapshot{group: managementGroup{Mode: "pair", Master: "backend-1", Cluster: "test-pair"}}
	entry := &auditEntry{Row: audit.Row{ID: "op", Revision: 1}, Copies: []auditCopy{{Name: "replica"}, {Name: "backend-1"}}}
	check := func(admin, allow bool, note string) {
		t.Helper()
		d, err := c.auditDetail(context.Background(), auditRequest{}, x, entry, admin)
		if err != nil || !strings.Contains(d.Note, note) || len(d.Changes) != 1 || d.Changes[0].CanBefore != allow || d.Changes[0].CanAfter != allow {
			t.Fatalf("预期恢复权限 %t，收到 %+v %v", allow, d, err)
		}
	}
	check(true, true, "backend-1")
	check(false, false, "backend-1")
	legacy.Store(true)
	check(true, false, legacyAuditNote)
	legacy.Store(false)
	down.Store(true)
	check(true, false, "仅可查看此副本")
	down.Store(false)
	conflict.Store(true)
	check(true, false, "backend-1")
}
