// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminComesFromConfigAndCannotBeChangedOverHTTP(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:1")
	h := c.Handler()
	login := func(password string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"name":"admin","password":"`+password+`"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := login("wrong-password"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := login("a-fixed-admin-password")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"role":"admin"`) {
		t.Fatal(w.Code, w.Body)
	}
	cookie := w.Result().Cookies()[0]
	for _, route := range []string{"/api/users/admin", "/api/admin", "/api/password", "/api/me", "/api/config"} {
		for _, method := range []string{"PUT", "PATCH", "POST", "DELETE"} {
			r := httptest.NewRequest(method, route, strings.NewReader(`{"name":"renamed","password":"replacement-password","role":"readonly"}`))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(cookie)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code >= 200 && w.Code < 300 {
				t.Fatalf("允许修改内置账户 %s %s", method, route)
			}
		}
	}
	if w := login("a-fixed-admin-password"); w.Code != 200 {
		t.Fatal("HTTP 请求改变了 admin 密码")
	}
	if c.Config.AdminPassword != "" {
		t.Fatal("运行配置保留了 admin 明文")
	}
	for _, u := range c.Config.Users {
		if u.Name == "admin" && u.Role != "admin" {
			t.Fatal("内置账户权限被改变")
		}
	}
	r := httptest.NewRequest("GET", "/api/nodes", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), c.Config.InternalPassword) || strings.Contains(w.Body.String(), "a-fixed-admin-password") {
		t.Fatal("配置密码泄漏到网页")
	}
}

func TestAdminConfigurationValidation(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:1")
	base := c.Config
	// New 返回的配置包含内置账户；模拟配置文件时只保留显式的普通用户。
	base.Users = append([]User(nil), base.Users[:len(base.Users)-1]...)
	base.AdminPassword = "a-fixed-admin-password"
	for _, password := range []string{"", "short", strings.Repeat("a", 73), strings.Repeat(" ", 12)} {
		cfg := base
		cfg.AdminPassword = password
		if _, err := New(cfg); err == nil {
			t.Fatal("接受无效 admin 密码")
		}
	}
	cfg := base
	cfg.Users = append(append([]User(nil), base.Users...), User{Name: "admin", Role: "readonly", PasswordHash: base.Users[0].PasswordHash})
	if _, err := New(cfg); err == nil {
		t.Fatal("允许 users 覆盖内置 admin")
	}
	cfg = base
	cfg.InternalPassword = "wrong"
	if _, err := New(cfg); err == nil {
		t.Fatal("接受无效内部密码")
	}
}
