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
	cfg.InternalPassword = ""
	if _, err := New(cfg); err == nil {
		t.Fatal("内部密码为空仍允许启动")
	}
}
