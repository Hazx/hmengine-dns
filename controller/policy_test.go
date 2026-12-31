// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"hmengine-dns/controller/internal/platform"
)

func TestPolicyAPIManagementBoundary(t *testing.T) {
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]any{"policy_schema": 1, "name": "backend-1", "master": "backend-1", "mode": "standalone", "cluster_id": "test"})
			return
		}
		var cmd struct{ Actor string }
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil || cmd.Actor != "user" {
			t.Error("未采用会话用户", err, cmd)
		}
		platform.JSON(w, 200, map[string]bool{"ok": true})
	}))
	defer server.Close()
	for _, role := range []string{"admin", "operator", "readonly"} {
		c := controller(t, role, server.URL)
		group := c.managementOptions(c.synchronizationSnapshot(t.Context(), true))[0].Key
		call := func(op, scope, mode string) int {
			body, _ := json.Marshal(map[string]string{"actor": "other", "mode": mode})
			req := httptest.NewRequest("POST", "/api/node?node=backend-1&scope=management&group="+url.QueryEscape(scope)+"&path=/api/policies/"+op, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, req)
			return w.Code
		}
		for _, op := range []string{"query", "match", "compare", "check", "stats", "preview", "apply"} {
			expected := 200
			if role != "admin" && (op == "preview" || op == "apply") {
				expected = 403
			}
			if code := call(op, group, ""); code != expected {
				t.Fatal(role, op, code)
			}
		}
		if call("apply", "", "") == 200 || call("preview", "wrong", "") == 200 {
			t.Fatal("不应跨组写入")
		}
		if (call("query", group, "export") == 200) != (role == "admin") {
			t.Fatal("导出权限错误")
		}
	}
}

func TestPolicyMixedVersionGate(t *testing.T) {
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			t.Error("错误下发命令", r.URL.Path)
		}
		platform.JSON(w, 200, map[string]string{"name": "backend-1", "master": "backend-1", "mode": "standalone", "cluster_id": "test"})
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	group := c.managementOptions(c.synchronizationSnapshot(t.Context(), true))[0]
	if c.policyReport(t.Context(), group, policyProbe{Sync: true}, true).Ready {
		t.Fatal("旧版本不能接受策略写入")
	}
}
