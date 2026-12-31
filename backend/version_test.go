// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"hmengine-dns/backend/internal/platform"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProgramVersionDoesNotReplaceDNSVersion(t *testing.T) {
	b, err := Open(baseConfig(t, "version-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, endpoint := range []string{"/api/status", "/heartbeat"} {
		req := httptest.NewRequest(http.MethodGet, endpoint, nil)
		if err := platform.NewAuth(testToken, nil).SignRequest(req); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		b.Handler().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		var result map[string]any
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if endpoint == "/heartbeat" {
			if result["program_version"] != Version || result["version"] != b.Engine.Version() {
				t.Fatal("心跳程序版本与 DNS 版本混淆", result)
			}
		} else if result["version"] != Version {
			t.Fatal("节点状态缺少实际程序版本", result)
		}
	}
}
