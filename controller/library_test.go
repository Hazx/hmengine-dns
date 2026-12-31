// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func TestLibraryProxyPermissionsAndActor(t *testing.T) {
	backend := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "master": "backend-1"})
			return
		}
		if r.URL.Path != "/api/common_records/query" {
			var req struct{ Actor string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Actor != "user" {
				t.Error(req, err)
			}
		}
		platform.JSON(w, 200, map[string]int{"revision": 10})
	}))
	defer backend.Close()
	for _, role := range []string{"readonly", "operator", "admin"} {
		c := controller(t, role, backend.URL)
		h := c.Handler()
		for _, path := range []string{"query", "preview", "apply"} {
			for _, scope := range []string{"", "management"} {
				req := httptest.NewRequest(http.MethodPost, "/api/node?node=backend-1&scope="+scope+"&path=/api/common_records/"+path, strings.NewReader(`{"actor":"fake"}`))
				req.Header.Set("Content-Type", "application/json")
				req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				want := 200
				if scope == "" {
					want = 400
				} else if role != "admin" && path != "query" {
					want = 403
				}
				if w.Code != want {
					t.Fatal(role, scope, path, w.Code, w.Body.String())
				}
			}
		}
	}
}
func TestCommonNameCompatibility(t *testing.T) {
	for _, name := range []string{"", "测试入口"} {
		s := model.Default()
		s.CommonRecords = []model.CommonRecord{{ID: "one", Name: name, Type: "A", Value: "192.0.2.1"}}
		s.Records = []model.Record{{ID: "r", Name: "api.test.", CommonRecordID: "one", Type: "A", TTL: 60}}
		if err := model.Normalize(&s); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(s.CommonRecords[0])
		if err != nil || name == "" && string(data) != `{"id":"one","type":"A","value":"192.0.2.1"}` {
			t.Fatal(err, string(data))
		}
		raw, _ := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: s, SHA256: model.Hash(s)})
		var restored model.Backup
		if err = json.Unmarshal(raw, &restored); err != nil || restored.Validate() != nil || restored.State.CommonRecords[0].Name != name || restored.State.Records[0].Value != "192.0.2.1" {
			t.Fatal(err)
		}
		s.CommonRecords[0].Name = "外部入口"
		if model.DNSHash(s) != model.DNSHash(restored.State) {
			t.Fatal("changing a label changed the DNS hash")
		}
	}
}

func TestCommonSensitiveQueryModes(t *testing.T) {
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "master": "backend-1"})
			return
		}
		var req struct{ Actor string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Actor != "user" {
			t.Errorf("身份未由会话提供 %v", err)
		}
		platform.JSON(w, 200, map[string]bool{"ok": true})
	}))
	defer server.Close()
	for _, role := range []string{"admin", "operator", "readonly"} {
		h := controller(t, role, server.URL).Handler()
		for _, mode := range []string{"export", "link_export", "selection", "ids", "link_ids", "link_selection", "candidates", "candidate_ids", "result", "recycle", "detail", "history", "relations", "links"} {
			want := 200
			if role != "admin" && mode != "detail" && mode != "history" && mode != "relations" && mode != "links" {
				want = 403
			}
			body, _ := json.Marshal(map[string]string{"mode": mode, "Actor": "other"})
			r := httptest.NewRequest("POST", "/api/node?node=backend-1&scope=management&path=/api/common_records/query", strings.NewReader(string(body)))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s HTTP %d want %d", role, mode, w.Code, want)
			}
		}
	}
}
