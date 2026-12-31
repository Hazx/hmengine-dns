// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func TestRecordNoticeOncePerCycle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "events.db")
	c := testJournal(t, file, 100)
	now := time.Now().Unix()
	items := []expiryItem{{ID: "r", Name: "api.test.", Type: "A", Expires: now + 10}}
	save := func(node string, at int64) {
		if err := c.recordExpiry("group", node, items, at); err != nil {
			t.Fatal(err)
		}
	}
	save("node-a", now)
	c.journal.db.Close()
	c = testJournal(t, file, 100)
	save("node-b", now+1)
	save("node-b", now+10)
	save("node-b", now+11)
	items[0].Expires += 3600
	save("node-b", now+12)
	p := eventsFor(t, c, "category=记录到期&q=api.test&dir=asc")
	if p.Total != 3 || p.Rows[0]["kind"] != "record_expiring" || p.Rows[1]["kind"] != "record_expired" || p.Rows[2]["kind"] != "record_expiring" {
		t.Fatal(p)
	}
	if p := eventsFor(t, c, "active=1"); p.Total != 0 {
		t.Fatal(p)
	}
}
func TestRecordAccessAndActor(t *testing.T) {
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "master": "backend-1"})
			return
		}
		if r.URL.Path != "/api/records/query" {
			var v struct{ Actor string }
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil || v.Actor != "user" {
				t.Error(v, err)
			}
		}
		platform.JSON(w, 200, map[string]any{"revision": 1})
	}))
	defer target.Close()
	for _, role := range []string{"admin", "operator", "readonly"} {
		c := controller(t, role, target.URL)
		h := c.Handler()
		for _, path := range []string{"query", "preview", "apply"} {
			req := httptest.NewRequest("POST", "/api/node?scope=management&node=backend-1&path=/api/records/"+path, strings.NewReader(`{"actor":"fake"}`))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			want := 200
			if role != "admin" && path != "query" {
				want = 403
			}
			if w.Code != want {
				t.Fatal(role, path, w.Code, w.Body.String())
			}
		}
	}
}

func TestRecordExportScopeAndReceiptRole(t *testing.T) {
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "master": "backend-1"})
			return
		}
		if r.Method == "POST" {
			var body struct{ Actor string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Actor != "user" {
				t.Error("操作人应由会话确定", err, body.Actor)
			}
		}
		platform.JSON(w, 200, map[string]any{"revision": 1})
	}))
	defer target.Close()
	for _, role := range []string{"admin", "operator", "readonly"} {
		h := controller(t, role, target.URL).Handler()
		for _, mode := range []string{"export", "selection", "ids", "result", "recycle", "backup", "detail", "relations", ""} {
			path, method := "/api/records/query", "POST"
			if mode == "backup" {
				path, method = "/api/backup", "GET"
			}
			body, _ := json.Marshal(map[string]string{"mode": mode, "Actor": "other"})
			req := httptest.NewRequest(method, "/api/node?scope=management&node=backend-1&path="+path, strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			want := 200
			if role != "admin" && mode != "" && mode != "detail" && mode != "relations" {
				want = 403
			}
			if w.Code != want {
				t.Fatalf("%s / %s: got %d, want %d: %s", role, mode, w.Code, want, w.Body.String())
			}
		}
	}
}
