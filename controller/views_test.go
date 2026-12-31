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

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func TestViewsAPIManagementBoundary(t *testing.T) {
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			platform.JSON(w, 200, map[string]string{"name": "backend-1", "master": "backend-1", "mode": "standalone", "cluster_id": "test"})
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
			req := httptest.NewRequest("POST", "/api/node?node=backend-1&scope=management&group="+url.QueryEscape(scope)+"&path=/api/views/"+op, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, req)
			return w.Code
		}
		for _, op := range []string{"query", "match", "compare", "check", "preview", "apply"} {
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

func TestViewOrderDiffAndBackup(t *testing.T) {
	raw := []byte(`{"name":"office","cidrs":["192.0.2.0/24"]}`)
	var v model.View
	if json.Unmarshal(raw, &v) != nil {
		t.Fatal("读取旧视图")
	}
	wire, _ := json.Marshal(v)
	if !bytes.Equal(raw, wire) {
		t.Fatal("旧版备份摘要被改变")
	}
	old := model.Default()
	old.Views = []model.View{{Name: "corp", CIDRs: []string{"192.0.0.0/8"}}, v}
	next := old
	next.Views = []model.View{old.Views[1], old.Views[0]}
	changes := model.Diff(old, next)
	if len(changes) != 2 || model.DNSHash(old) == model.DNSHash(next) {
		t.Fatal("仅调整顺序也必须可恢复", changes)
	}
	next.Views[1].Owner = "owner"
	next.Views[1].ID = model.ViewKey(next.Views[1])
	next.Views[1].CreatedBy = "user"
	buf, _ := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: next, SHA256: model.Hash(next)})
	var backup model.Backup
	if err := json.Unmarshal(buf, &backup); err != nil || backup.Validate() != nil || backup.State.Views[1].Owner != "owner" {
		t.Fatal(string(buf))
	}
}
