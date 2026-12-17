package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"hmengine-dns/controller/internal/platform"
)

func controller(t *testing.T, role string, nodeURL string) *Controller {
	t.Helper()
	hash, _ := bcrypt.GenerateFromPassword([]byte("a-secure-password"), bcrypt.MinCost)
	c, e := New(Config{InternalPassword: "secret-backend-token-12345678", AdminPassword: "a-fixed-admin-password", HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}, Backends: []platform.Node{{Name: "backend-1", URL: nodeURL}}, Users: []User{{Name: "user", Role: role, PasswordHash: string(hash)}}, Retention: 5 * time.Second, Interval: time.Second})
	if e != nil {
		t.Fatal(e)
	}
	c.sessions["test"] = session{User: "user", Role: role, Expires: time.Now().Add(time.Hour)}
	return c
}
func TestControllerAuthOriginAndCredentialIsolation(t *testing.T) {
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer target.Close()
	c := controller(t, "readonly", target.URL)
	h := c.Handler()
	cases := []struct {
		method, path, origin string
		cookie               bool
		code                 int
	}{{"GET", "/api/nodes", "", false, 401}, {"GET", "/api/nodes", "", true, 200}, {"PUT", "/api/node?node=backend-1&path=/api/state", "", true, 403}, {"POST", "/api/logout", "http://attacker.invalid", true, 403}, {"GET", "/api/node?node=backend-1&path=http://attacker.invalid", "", true, 400}}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.cookie {
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "secret-backend-token") {
			t.Fatal("凭据泄漏到网页")
		}
	}
}
func TestLoginBrandAndHistoryBounds(t *testing.T) {
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/metrics" {
			w.Write([]byte(`{"requests":10,"errors":0}`))
		} else {
			w.Write([]byte(`{"master":"backend-1"}`))
		}
	}))
	defer target.Close()
	c := controller(t, "admin", target.URL)
	c.Config.Remark = "上海机房"
	h := c.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/brand", nil))
	if !strings.Contains(w.Body.String(), "HMengine-DNS（上海机房）") {
		t.Fatal(w.Body)
	}
	var brand map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &brand); err != nil {
		t.Fatal(err)
	}
	if brand["version"] != Version || brand["title"] != "HMengine-DNS（上海机房）" || brand["remark"] != "上海机房" {
		t.Fatal("品牌接口的标题、平台备注或版本不符合约定", brand)
	}
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"name":"user","password":"a-secure-password"}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 || !w.Result().Cookies()[0].HttpOnly {
		t.Fatal(w.Code, w.Body)
	}
	for n := 0; n < 10; n++ {
		c.CollectOnce(context.Background())
	}
	if len(c.history["backend-1"]) > 6 {
		t.Fatal("历史采样越界")
	}
	raw, e := json.Marshal(c.history)
	if e != nil || len(raw) == 0 {
		t.Fatal(e)
	}
}

func TestCollectionFailureEmitsOneAlertAndRecovery(t *testing.T) {
	var failed atomic.Bool
	failed.Store(true)
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if failed.Load() {
			w.WriteHeader(503)
			return
		}
		if r.URL.Path == "/api/metrics" {
			w.Write([]byte(`{"requests":10,"errors":0,"p95_ms_upper_bound":1}`))
		} else {
			w.Write([]byte(`{"master":"backend-1"}`))
		}
	}))
	defer target.Close()
	c := controller(t, "admin", target.URL)
	for n := 0; n < 3; n++ {
		c.CollectOnce(context.Background())
	}
	failed.Store(false)
	c.CollectOnce(context.Background())
	counts := map[string]int{}
	for _, event := range c.events {
		counts[event["kind"].(string)]++
	}
	if counts["collect_error"] != 1 || counts["collect_error_recovered"] != 1 {
		t.Fatal(counts)
	}
}
