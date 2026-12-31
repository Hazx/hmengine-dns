// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWebBuildID(t *testing.T) {
	web := fstest.MapFS{
		"index.html": {Data: []byte("index")},
		"app.js":     {Data: []byte("js")},
		"style.css":  {Data: []byte("css")},
	}
	build := func() string {
		t.Helper()
		id, err := webBuildID(web)
		if err != nil || len(id) != 32 {
			t.Fatalf("build_id = %q, err = %v", id, err)
		}
		return id
	}
	id := build()
	if build() != id {
		t.Fatal("相同资源的标识不稳定")
	}
	for name, file := range web {
		file.Data = append(file.Data, '!')
		if build() == id {
			t.Fatalf("%s 修改后标识未更新", name)
		}
		file.Data = file.Data[:len(file.Data)-1]
	}
}

func TestWebVersionAndCache(t *testing.T) {
	c := controller(t, "readonly", "http://127.0.0.1:8053")
	h := c.Handler()
	get := func(path, cache string, authenticated bool) string {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		if authenticated {
			req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != cache || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("%s: %d, %v", path, w.Code, w.Header())
		}
		return w.Body.String()
	}
	var info map[string]string
	raw := get("/api/version", "no-store", false)
	if err := json.Unmarshal([]byte(raw), &info); err != nil || len(info) != 2 || info["version"] != Version || len(info["build_id"]) != 32 {
		t.Fatal(raw)
	}
	before := c.sessions["test"]
	if get("/api/version", "no-store", true) != raw || c.sessions["test"] != before {
		t.Fatal("版本检测影响会话")
	}
	page := get("/", "no-store", false)
	id := info["build_id"]
	if get("/index.html", "no-store", false) != page || get("/?_hm_update=1", "no-store", false) != page ||
		!strings.Contains(page, `data-version="`+Version+`"`) || !strings.Contains(page, `data-build-id="`+id+`"`) {
		t.Fatal("页面与版本接口不一致")
	}
	links := regexp.MustCompile(`(?:href|src)="([^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(links) == 0 {
		t.Fatal("页面缺少资源")
	}
	for _, link := range links {
		path, query, _ := strings.Cut(link[1], "?")
		if query != "v="+id {
			t.Fatal("资源版本不匹配", link[1])
		}
		data := get(link[1], "public, max-age=31536000, immutable", false)
		if data == "" || get(path, "no-store", false) != data || get(path+"?v=old", "no-store", false) != data {
			t.Fatal("旧页面请求的资源异常", path)
		}
	}
}
