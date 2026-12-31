// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"testing"

	"hmengine-dns/controller/internal/platform"
)

func TestExampleConfigurationIncludesFixedAdmin(t *testing.T) {
	var cfg Config
	if err := platform.Load("config.example.yaml", &cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err == nil {
		t.Fatal("示例凭据不应允许直接启动")
	}
	cfg.AdminPassword = "unique-admin-password"
	if _, err := New(cfg); err == nil {
		t.Fatal("示例内部密码不应允许直接启动")
	}
	cfg.InternalPassword = "secret-backend-token-12345678"
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Config.Users) != 1 || c.Config.Users[0].Name != "admin" || c.Config.Users[0].Role != "admin" {
		t.Fatal("示例配置没有建立固定管理员")
	}
	for _, name := range []string{"admin", "Admin", "ADMIN"} {
		copy := cfg
		copy.Users = []User{{Name: name, Role: "readonly", PasswordHash: c.Config.Users[0].PasswordHash}}
		if _, err := New(copy); err == nil {
			t.Fatal("允许普通用户覆盖内置管理员", name)
		}
	}
}
