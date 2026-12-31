// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hmengine-dns/controller/internal/audit"
	"hmengine-dns/controller/internal/platform"
)

func auditHTTP(t *testing.T, c *Controller, sessionID string, v any, want int) []byte {
	t.Helper()
	data, _ := json.Marshal(v)
	r := httptest.NewRequest("POST", "/api/audit", bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if sessionID != "" {
		r.AddCookie(&http.Cookie{Name: "hm_dns", Value: sessionID})
	}
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("期望 %d 得到 %d，%s", want, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}
func TestAuditPermissionsSessionAndExport(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:1")
	if err := c.openJournal(filepath.Join(t.TempDir(), "events.db")); err != nil {
		t.Fatal(err)
	}
	defer c.journal.db.Close()
	c.sessions["admin"] = session{User: "admin", Role: "admin", DiagnosticSession: "a", Expires: time.Now().Add(time.Hour)}
	c.sessions["second"] = session{User: "admin", Role: "admin", DiagnosticSession: "b", Expires: time.Now().Add(time.Hour)}
	req := httptest.NewRequest("POST", "/api/login", nil)
	req.RemoteAddr = "192.0.2.12:1200"
	req.Header.Set("User-Agent", "browser-agent")
	for _, key := range []string{"test", "admin"} {
		c.accessLog(req, c.sessions[key], "login", "success", "ok")
	}
	for range 4 {
		c.accessLog(req, c.sessions["admin"], "login", "failed", "error")
	}
	c.flushAccess(time.Now())
	item := newLocal(c.sessions["admin"], "backup", "backup.manual", "secret.example.test")
	item.IP = "192.0.2.1"
	if err := c.recordLocal(item); err != nil {
		t.Fatal(err)
	}
	var data struct {
		Total    int
		Snapshot string
		Rows     []auditEntry
	}
	get := func(role, tab string) []byte {
		body := auditHTTP(t, c, role, auditRequest{Mode: "list", Tab: tab}, 200)
		if e := json.Unmarshal(body, &data); e != nil {
			t.Fatal(e)
		}
		return body
	}
	auditHTTP(t, c, "", auditRequest{Mode: "list"}, 401)
	if v := get("test", "login"); data.Total != 1 || bytes.Contains(v, []byte("192.0.2.")) {
		t.Fatal(string(v))
	}
	detail := auditHTTP(t, c, "test", auditRequest{Mode: "detail", Snapshot: data.Snapshot, Key: "0"}, 200)
	if bytes.Contains(detail, []byte("browser-agent")) || bytes.Contains(detail, []byte("192.0.2.")) {
		t.Fatal(string(detail))
	}
	for _, mode := range []string{"info", "export", "restore"} {
		auditHTTP(t, c, "test", auditRequest{Mode: mode, Snapshot: data.Snapshot}, 403)
	}
	get("admin", "login")
	// 登录成功、合并登录失败和权限拒绝分别记录。
	if data.Total != 4 {
		t.Fatal(data.Total)
	}
	found := false
	for _, row := range data.Rows {
		if row.Count == 4 && row.Result == "failed" {
			found = true
		}
	}
	if !found {
		t.Fatal("失败记录未合并")
	}
	get("admin", "backup")
	if data.Total != 1 || data.Rows[0].IP != "192.0.2.1" {
		t.Fatal(data)
	}
	auditHTTP(t, c, "second", auditRequest{Mode: "detail", Snapshot: data.Snapshot, Key: "0"}, 409)
	for _, format := range []string{"csv", "html", "json"} {
		out := auditHTTP(t, c, "admin", auditRequest{Mode: "export", Snapshot: data.Snapshot, Format: format, Masked: true}, 200)
		if len(out) == 0 || bytes.Contains(out, []byte("secret.example.test")) || bytes.Contains(out, []byte("192.0.2.")) || format == "json" && !json.Valid(out) {
			t.Fatal(string(out))
		}
	}
	if auditCell(" =1+1")[0] != '\'' {
		t.Fatal("CSV 表格公式未转义")
	}
}

func TestAuditLoginAndCleanup(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:1")
	c.Config.LoginLimit = 1
	c.Config.AuditLimit = 2
	if e := c.openJournal(filepath.Join(t.TempDir(), "events.db")); e != nil {
		t.Fatal(e)
	}
	defer c.journal.db.Close()
	for _, pass := range []string{"invalid-password-test", "a-secure-password"} {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(fmt.Sprintf(`{"name":"user","password":"%s"}`, pass)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, req)
		if w.Code != 401 && w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	var raw string
	if e := c.journal.db.QueryRow("SELECT group_concat(data) FROM login_audit").Scan(&raw); e != nil || strings.Contains(raw, "password") || strings.Contains(raw, "hm_dns") || !strings.Contains(raw, "success") || !strings.Contains(raw, "failed") {
		t.Fatal(e)
	}
	for range 4 {
		a := newLocal(session{User: "user"}, "node", "refresh", "test")
		if err := c.recordLocal(a); err != nil {
			t.Fatal(err)
		}
	}
	if e := c.pruneAudit(time.Now()); e != nil {
		t.Fatal(e)
	}
	x, e := c.collectAudit(context.Background(), auditRequest{}, c.sessions["test"])
	if e != nil || x.counts[0] != 3 {
		t.Fatal(x, e)
	}
}
func TestAuditPeerDedupAndConflicts(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:1")
	if e := c.openJournal(filepath.Join(t.TempDir(), "events.db")); e != nil {
		t.Fatal(e)
	}
	defer c.journal.db.Close()
	var peers []platform.Node
	for _, name := range []string{"backend-1", "backend-2"} {
		srv := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/status" {
				platform.JSON(w, 200, map[string]any{"name": name, "audit_schema": 1, "cluster_id": "lab", "mode": "pair", "master": "backend-1", "members": []string{"backend-1", "backend-2"}})
				return
			}
			if r.URL.Path != "/api/audit/query" {
				t.Error(r.URL.Path)
				return
			}
			platform.JSON(w, 200, map[string]any{"rows": []audit.Row{
				{ID: "common", Actor: "user", At: 1, Action: "record.create", Category: "record", Revision: 1, Hash: "same", Pending: name == "backend-2"},
				{ID: "diff", Actor: "user", At: 2, Action: "record.edit", Category: "record", Revision: 2, Hash: name},
			}})
		}))
		defer srv.Close()
		peers = append(peers, platform.Node{Name: name, URL: srv.URL})
	}
	c.Config.Backends = peers
	groups := c.managementOptions(c.synchronizationSnapshot(context.Background(), true))
	if len(groups) != 1 {
		t.Fatal(groups)
	}
	x, e := c.collectAudit(context.Background(), auditRequest{Group: groups[0].Key}, c.sessions["test"])
	if e != nil || len(x.rows) != 3 {
		t.Fatal(e, x)
	}
	for _, v := range x.rows {
		if v.ID == "common" && (v.Conflict || len(v.Copies) != 2) || v.ID == "diff" && !v.Conflict {
			t.Fatal(v)
		}
	}
}
