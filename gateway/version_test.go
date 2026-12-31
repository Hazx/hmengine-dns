// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"hmengine-dns/gateway/internal/platform"
)

func TestStatusReportsProgramVersion(t *testing.T) {
	token := "version-test-token-1234567890"
	g, err := New(Config{InternalPassword: token, Name: "version-test", Backends: []platform.Node{{Name: "backend", URL: "http://127.0.0.1:1"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/status", nil)
	if err := platform.NewAuth(token, nil).SignRequest(req); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, req)
	var result map[string]any
	if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || result["version"] != Version {
		t.Fatal(w.Code, result)
	}
}
