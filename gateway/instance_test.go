// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"testing"

	"hmengine-dns/gateway/internal/platform"
)

func TestInstanceRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instance")
	open := func() *Gateway {
		cfg := Config{Name: "gw", InstanceFile: path, InternalPassword: "test-instance-password-1234", Backends: []platform.Node{{Name: "db", URL: "http://127.0.0.1:18053"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}}
		g, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	a, b := open(), open()
	if e := a.bindInstance(); e != nil {
		t.Fatal(e)
	}
	if e := b.bindInstance(); e != nil {
		t.Fatal(e)
	}
	first, second := a.Links.Summary(), b.Links.Summary()
	if first["instance_id"] != second["instance_id"] || first["boot_id"] == second["boot_id"] {
		t.Fatal("持久标识和本次启动标识应独立")
	}
	if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if b.bindInstance() == nil {
		t.Fatal("接收无效实例")
	}
}
