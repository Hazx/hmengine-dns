// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const authTestPassword = "a-shared-password-for-auth-tests"

func TestInternalRequestAuthenticationAndReplay(t *testing.T) {
	var calls atomic.Int32
	auth := NewAuth(authTestPassword, nil)
	h := auth.Wrap(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.Write([]byte("ok")) })
	request := func() *http.Request {
		r := httptest.NewRequest("POST", "http://node/api/resolve?a=1", strings.NewReader("dns-wire"))
		r.Header.Set("Content-Type", "application/dns-message")
		r.Header.Set("X-DNS-Client-IP", "10.0.0.1")
		if err := auth.SignRequest(r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, tc := range []struct {
		name  string
		alter func(*http.Request)
	}{
		{"missing", func(r *http.Request) { r.Header.Del(SignatureHeader) }},
		{"wrong-password", func(r *http.Request) { _ = NewAuth("a-different-valid-password", nil).SignRequest(r) }},
		{"method", func(r *http.Request) { r.Method = "PUT" }},
		{"path", func(r *http.Request) { r.URL.Path = "/api/state" }},
		{"query", func(r *http.Request) { r.URL.RawQuery = "a=2" }},
		{"host", func(r *http.Request) { r.Host = "another-node" }},
		{"source", func(r *http.Request) { r.Header.Set("X-DNS-Client-IP", "10.0.0.2") }},
		{"content-type", func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }},
		{"body", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("changed")) }},
		{"expired", func(r *http.Request) {
			r.Header.Set(TimeHeader, strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10))
			r.Header.Set(SignatureHeader, requestSignature(auth.key, r, []byte("dns-wire")))
		}},
		{"future", func(r *http.Request) {
			r.Header.Set(TimeHeader, strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
			r.Header.Set(SignatureHeader, requestSignature(auth.key, r, []byte("dns-wire")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request()
			tc.alter(r)
			w := httptest.NewRecorder()
			h(w, r)
			if w.Code != 401 {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("未认证请求进入业务处理")
	}
	r := request()
	w := httptest.NewRecorder()
	h(w, r)
	if w.Code != 200 || w.Header().Get(SignatureHeader) == "" {
		t.Fatal(w.Code, w.Header())
	}
	r.Body = io.NopCloser(strings.NewReader("dns-wire"))
	w = httptest.NewRecorder()
	h(w, r)
	if w.Code != 401 || calls.Load() != 1 {
		t.Fatal("重复请求未被拒绝", w.Code, calls.Load())
	}
}

func TestInternalResponseAuthentication(t *testing.T) {
	auth := NewAuth(authTestPassword, nil)
	wrapped := auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-DNS-Version", "data-v1")
		w.Header().Set("X-DNS-Cluster", "cluster-a")
		w.Header().Set("X-DNS-View", "office")
		w.WriteHeader(503)
		_, _ = w.Write([]byte("authenticated failure"))
	})
	var firstHeader http.Header
	var firstBody []byte
	for _, mode := range []string{"valid", "unsigned", "body", "status", "version", "cluster", "view", "type", "other-request"} {
		t.Run(mode, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capture := httptest.NewRecorder()
				wrapped(capture, r)
				if firstHeader == nil {
					firstHeader = capture.Header().Clone()
					firstBody = append([]byte(nil), capture.Body.Bytes()...)
				}
				body := capture.Body.Bytes()
				code := capture.Code
				header := capture.Header()
				switch mode {
				case "unsigned":
					header.Del(SignatureHeader)
				case "body":
					body = []byte("tampered")
				case "status":
					code = 200
				case "version":
					header.Set("X-DNS-Version", "data-v2")
				case "cluster":
					header.Set("X-DNS-Cluster", "another-cluster")
				case "view":
					header.Set("X-DNS-View", "another-view")
				case "type":
					header.Set("Content-Type", "application/json")
				case "other-request":
					header = firstHeader.Clone()
					body = firstBody
				}
				for k, v := range header {
					w.Header()[k] = v
				}
				w.WriteHeader(code)
				_, _ = w.Write(body)
			}))
			defer s.Close()
			client := &http.Client{Transport: NewTransport(authTestPassword, nil)}
			resp, err := client.Get(s.URL + "/api/status")
			if mode == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != 503 || string(body) != "authenticated failure" {
					t.Fatal(resp.StatusCode, string(body))
				}
			} else if err == nil {
				resp.Body.Close()
				t.Fatal("接受了伪造或不匹配的响应")
			}
		})
	}
}

func TestInternalAuthenticationBoundsAndACL(t *testing.T) {
	for _, p := range []string{"", strings.Repeat(" ", 24), "short", strings.Repeat("a", 1025)} {
		if ValidatePassword(p) == nil {
			t.Fatal("无效密码未被拒绝")
		}
	}
	r := httptest.NewRequest("POST", "http://node/api/state", bytes.NewReader(make([]byte, requestLimit+1)))
	w := httptest.NewRecorder()
	NewAuth(authTestPassword, nil).Wrap(func(http.ResponseWriter, *http.Request) { t.Fatal("大请求进入业务") })(w, r)
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
	r = httptest.NewRequest("GET", "http://node/api/status", nil)
	r.RemoteAddr = "192.0.2.1:1234"
	if err := NewAuth(authTestPassword, nil).SignRequest(r); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	NewAuth(authTestPassword, []string{"127.0.0.0/8"}).Wrap(func(http.ResponseWriter, *http.Request) { t.Fatal("绕过 ACL") })(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestConcurrentReplayExecutesOnlyOnce(t *testing.T) {
	auth := NewAuth(authTestPassword, nil)
	var calls atomic.Int32
	h := auth.Wrap(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); JSON(w, 200, map[string]bool{"ok": true}) })
	original := httptest.NewRequest("POST", "http://node/api/control", strings.NewReader(`{"action":"pause"}`))
	if err := auth.SignRequest(original); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for n := 0; n < 32; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := original.Clone(original.Context())
			r.Body = io.NopCloser(strings.NewReader(`{"action":"pause"}`))
			w := httptest.NewRecorder()
			h(w, r)
			if w.Code == 200 {
				accepted.Add(1)
			} else if w.Code != 401 {
				t.Errorf("非预期状态 %d", w.Code)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 || accepted.Load() != 1 {
		t.Fatal("并发重放执行了多次", calls.Load(), accepted.Load())
	}
}
