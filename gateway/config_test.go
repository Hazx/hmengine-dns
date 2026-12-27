// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"testing"

	"hmengine-dns/gateway/internal/platform"
)

func TestExampleConfigurationAndLegacyCredentialRejection(t *testing.T) {
	var cfg Config
	if err := platform.Load("config.example.yaml", &cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(t.TempDir(), "legacy.yaml")
	if err := os.WriteFile(legacy, []byte("http:\n  credentials:\n    - token: obsolete\n      role: admin\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := platform.Load(legacy, &Config{}); err == nil {
		t.Fatal("旧凭据字段未被明确拒绝")
	}
	if err := os.WriteFile(legacy, []byte("allowed_cidrs: [10.0.0.0/8]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := platform.Load(legacy, &Config{}); err == nil {
		t.Fatal("旧的网关本地 DNS 来源规则仍被接受")
	}
	if len(cfg.HTTP.AllowedCIDRs) == 0 {
		t.Fatal("网关管理 API 的默认来源规则丢失")
	}
	cfg.InternalPassword = ""
	if _, err := New(cfg); err == nil {
		t.Fatal("内部密码为空仍允许启动")
	}
}
