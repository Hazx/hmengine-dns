// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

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

func TestSessionIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, configured string
		want             time.Duration
	}{
		{name: "default", want: 72 * time.Hour},
		{name: "custom", configured: "30m", want: 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(Config{
				AdminPassword:      "a-fixed-admin-password",
				InternalPassword:   "secret-backend-token-12345678",
				HTTP:               platform.HTTPConfig{Listen: "127.0.0.1:0"},
				Backends:           []platform.Node{{Name: "backend-1", URL: "http://127.0.0.1:1"}},
				SessionIdleTimeout: tc.configured,
			})
			if err != nil {
				t.Fatal(err)
			}
			h := c.Handler()
			request := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(method, "https://controller.test"+path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				if cookie != nil {
					r.AddCookie(cookie)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			checkDeadline := func(before time.Time, token string) {
				t.Helper()
				expires := c.sessions[token].Expires
				if expires.Before(before.Add(tc.want)) || expires.After(time.Now().Add(tc.want)) {
					t.Fatalf("会话到期时间 %v 与配置时长 %v 不符", expires, tc.want)
				}
			}
			checkCookie := func(w *httptest.ResponseRecorder) *http.Cookie {
				t.Helper()
				cookies := w.Result().Cookies()
				if w.Code != 200 || len(cookies) != 1 {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				cookie := cookies[0]
				if cookie.Name != "hm_dns" || cookie.MaxAge != int(tc.want/time.Second) ||
					!cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
					t.Fatalf("会话 Cookie 不符合配置: %v", cookie)
				}
				var info struct {
					Remaining int64 `json:"idle_remaining_ms"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || info.Remaining <= 0 ||
					info.Remaining > tc.want.Milliseconds() {
					t.Fatalf("剩余会话时长不正确: %s", w.Body)
				}
				return cookie
			}

			before := time.Now()
			login := request("POST", "/api/login", `{"name":"admin","password":"a-fixed-admin-password"}`, nil)
			cookie := checkCookie(login)
			checkDeadline(before, cookie.Value)

			s := c.sessions[cookie.Value]
			s.Expires = time.Now().Add(time.Minute)
			c.sessions[cookie.Value] = s
			for _, path := range []string{"/api/me", "/api/history"} {
				w := request("GET", path, "", cookie)
				if w.Code != 200 || len(w.Result().Cookies()) != 0 || c.sessions[cookie.Value].Expires != s.Expires {
					t.Fatalf("查询 %s 影响了会话期限: %d %s", path, w.Code, w.Body)
				}
			}
			before = time.Now()
			active := request("POST", "/api/session/activity", "", cookie)
			if renewed := checkCookie(active); renewed.Value != cookie.Value {
				t.Fatal("续期更换了会话标识")
			}
			checkDeadline(before, cookie.Value)

			s.Expires = time.Now().Add(-time.Second)
			c.sessions[cookie.Value] = s
			expired := request("POST", "/api/session/activity", "", cookie)
			if expired.Code != 401 || !strings.Contains(expired.Body.String(), "长时间未操作") ||
				len(expired.Result().Cookies()) != 0 {
				t.Fatalf("已到期会话发生续期: %d %s", expired.Code, expired.Body)
			}
			if _, ok := c.sessions[cookie.Value]; ok {
				t.Fatal("已到期会话未回收")
			}
			if w := request("GET", "/api/me", "", cookie); w.Code != 401 {
				t.Fatalf("旧会话仍可访问: %d %s", w.Code, w.Body)
			}
		})
	}
	for _, invalid := range []string{"3d", "0s", "-1s", "500ms"} {
		if _, err := New(Config{SessionIdleTimeout: invalid}); err == nil ||
			!strings.Contains(err.Error(), "session_idle_timeout") {
			t.Errorf("无效时长 %q 未被拒绝: %v", invalid, err)
		}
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
