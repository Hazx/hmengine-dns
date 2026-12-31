// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"testing"

	"hmengine-dns/backend/internal/platform"
)

func TestExampleConfigurationAndPasswordValidation(t *testing.T) {
	var cfg Config
	if err := platform.Load("config.example.yaml", &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = t.TempDir()
	if b, err := Open(cfg); err == nil {
		b.Close()
		t.Fatal("示例密码仍可直接启动")
	}
	cfg.InternalPassword = testToken
	b, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	cfg.InternalPassword = ""
	if b, err := Open(cfg); err == nil {
		b.Close()
		t.Fatal("内部密码为空仍允许启动")
	}
}
