// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBlockAdministrationScope(t *testing.T) {
	auth := platform.NewAuth("secret-backend-token-12345678", nil)
	backend := httptest.NewServer(auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "master": "backend-1", "cluster_id": "first"})
			return
		}
		if r.URL.Path != "/api/blocks/match" {
			var q struct {
				Actor    string
				Gateways []model.BlockGateway
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Actor != "user" {
				t.Error(q, err)
			}
			for _, g := range q.Gateways {
				if g.Gateway == "forged" {
					t.Error("不能信任浏览器的统计数据")
				}
			}
		}
		platform.JSON(w, 200, map[string]int{"revision": 1})
	}))
	defer backend.Close()
	for _, role := range []string{"readonly", "operator", "admin"} {
		c := controller(t, role, backend.URL)
		c.Config.Gateways = nil
		h := c.Handler()
		for _, tc := range []struct {
			path, body string
			admin      bool
		}{
			{"query", `{"mode":"","actor":"spoof","Gateways":[{"gateway":"forged"}]}`, false},
			{"match", `{"name":"test."}`, false},
			{"query", `{"mode":"export"}`, true},
			{"query", `{"mode":"batch_export"}`, true},
			{"query", `{"mode":"result"}`, true},
			{"query", `{"mode":"recycle"}`, true},
			{"preview", `{"actor":"spoof"}`, true},
			{"apply", `{"actor":"spoof"}`, true},
		} {
			req := httptest.NewRequest("POST", "/api/node?scope=management&node=backend-1&path=/api/blocks/"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			want := 200
			if tc.admin && role != "admin" {
				want = 403
			}
			if w.Code != want {
				t.Fatal(role, tc, w.Code, w.Body)
			}
		}
	}
}
