// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hmengine-dns/controller/internal/platform"
)

func TestRoutingScopeAndPermissions(t *testing.T) {
	const secret = "secret-backend-token-12345678"
	servers := make([]*httptest.Server, 2)
	for i, name := range []string{"backend-1", "backend-2"} {
		servers[i] = httptest.NewServer(platform.NewAuth(secret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/status" {
				platform.JSON(w, 200, map[string]any{"name": name, "mode": "pair", "cluster_id": "group", "master": "backend-2", "members": []string{"backend-1", "backend-2"}, "ha": map[string]any{"primary": "backend-2", "read_only": name == "backend-1"}})
				return
			}
			var op struct{ Actor string }
			if json.NewDecoder(r.Body).Decode(&op) != nil || op.Actor != "user" {
				t.Error("操作员未由控制器指定", op)
			}
			platform.JSON(w, 200, name)
		}))
		defer servers[i].Close()
	}
	for _, role := range []string{"admin", "operator", "readonly"} {
		c := controller(t, role, servers[0].URL)
		c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: servers[1].URL})
		group := c.managementOptions(c.synchronizationSnapshot(t.Context(), true))[0]
		for _, action := range []string{"stats", "test", "refresh", "query", "preview", "apply"} {
			path := "/api/node?node=backend-1&path=/api/routing/" + action
			runtime := action == "stats" || action == "test" || action == "refresh"
			expected := "backend-1"
			if !runtime {
				expected = "backend-2"
				path += "&scope=management&group=" + url.QueryEscape(group.Key)
			}
			r := httptest.NewRequest("POST", path, strings.NewReader(`{"Actor":"spoof"}`))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, r)
			if role != "admin" && action != "query" && action != "stats" {
				if w.Code != 403 {
					t.Fatal(action, role, w.Code)
				}
			} else if w.Code != 200 || w.Header().Get("X-HM-Sync-Node") != expected {
				t.Fatal(action, role, w.Code, w.Body.String())
			}
		}
	}
}
