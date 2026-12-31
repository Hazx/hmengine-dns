// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"hmengine-dns/controller/internal/platform"
)

func TestNodeLicenseProxy(t *testing.T) {
	var queries atomic.Int32
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		if r.Method != "GET" || (r.URL.Path != "/api/about" && r.URL.Path != "/api/notices") {
			t.Errorf("意外的上游请求 %s %s", r.Method, r.URL.Path)
		}
		platform.JSON(w, 200, map[string]string{"path": r.URL.Path})
	}))
	defer target.Close()
	c := controller(t, "readonly", target.URL)
	c.Config.Gateways = []platform.Node{{Name: "gateway-1", URL: target.URL}}
	h := c.Handler()
	for _, node := range []string{"gateway-1", "backend-1"} {
		for _, path := range []string{"/api/about", "/api/notices"} {
			base := "/api/node?node=" + node + "&path=" + path
			for _, tc := range []struct {
				method, suffix string
				login          bool
				status         int
			}{
				{"GET", "", false, 401},
				{"POST", "", true, 400},
				{"GET", "/other", true, 400},
				{"GET", "&scope=management", true, 400},
				{"GET", "", true, 200},
			} {
				req := httptest.NewRequest(tc.method, base+tc.suffix, nil)
				req.Header.Set("Content-Type", "application/json")
				if tc.login {
					req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != tc.status {
					t.Errorf("%s %s %s: got %d want %d", node, path, tc.method, w.Code, tc.status)
				}
			}
		}
	}
	if queries.Load() != 4 {
		t.Fatal("仅允许已登录只读查询访问目标节点", queries.Load())
	}
}
