// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hmengine-dns/gateway/internal/platform"
)

func TestPublicLicenseFilesAndModules(t *testing.T) {
	bundle, err := loadNotices()
	if err != nil {
		t.Fatal(err)
	}
	credit := programAbout().Copyright
	if credit == "" || !strings.Contains(bundle.Files["COPYRIGHT"], credit) || !strings.Contains(bundle.Files["LICENSING.md"], credit) {
		t.Fatalf("程序与随附授权文件的版权署名不一致 %q", credit)
	}
	dockerfile, err := os.ReadFile("Dockerfile")
	if err != nil || !strings.Contains(string(dockerfile), `io.hmengine.dns.copyright="`+credit+`"`) {
		t.Fatalf("镜像标签缺少程序版权署名 %q: %v", credit, err)
	}
	expected := []string{"COPYRIGHT", "LICENSE", "LICENSING.md", "THIRD-PARTY-NOTICES.md"}
	if componentName == "controller" {
		expected = append(expected, "WEB-NOTICES.md")
	}
	files, err := filepath.Glob("licenses/*.txt")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := filepath.Glob("licenses/*/*.txt")
	if err != nil {
		t.Fatal(err)
	}
	expected = append(expected, files...)
	expected = append(expected, sub...)
	if len(expected) != len(bundle.Files) {
		t.Fatalf("内嵌许可文件数 %d，期望 %d", len(bundle.Files), len(expected))
	}
	for _, name := range expected {
		data, err := os.ReadFile(name)
		if err != nil || len(data) == 0 || string(data) != bundle.Files[filepath.ToSlash(name)] {
			t.Errorf("内嵌许可与原文不一致 %s: %v", name, err)
		}
	}
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(string(mod), "\n") {
		cols := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require "))
		if len(cols) >= 2 && strings.HasPrefix(cols[1], "v") && strings.Contains(cols[0], "/") {
			want[cols[0]] = cols[1]
		}
	}
	if len(want) == 0 || len(want) != len(bundle.Modules) {
		t.Fatalf("模块清单与 go.mod 不匹配 %d/%d", len(bundle.Modules), len(want))
	}
	for _, m := range bundle.Modules {
		if want[m.Name] != m.Version || m.Version == "" || m.License == "" || len(m.Files) == 0 ||
			m.Source != "https://proxy.golang.org/"+m.Name+"/@v/"+m.Version+".zip" ||
			m.URL != "https://pkg.go.dev/mod/"+m.Name+"@"+m.Version {
			t.Errorf("模块声明不完整 %+v", m)
		}
		delete(want, m.Name)
		for _, name := range m.Files {
			if !strings.HasPrefix(name, "licenses/") || bundle.Files[name] == "" {
				t.Errorf("声明缺少原文 %q", name)
			}
		}
	}
	var out bytes.Buffer
	if err := printNotices(&out); err != nil {
		t.Fatal(err)
	}
	for name, text := range bundle.Files {
		if name != "COPYRIGHT" && name != "LICENSE" && name != "LICENSING.md" && !strings.Contains(out.String(), text) {
			t.Errorf("命令行缺少声明 %s", name)
		}
	}
}

func TestAboutSourceAddress(t *testing.T) {
	old := SourceURL
	defer func() { SourceURL = old }()
	for _, s := range []string{"file:///tmp/build", "https://user:secret@example.org/src", "https://example.org/repo?token=secret", "http://example.org/path#hash", "//example.org", "javascript:alert(1)"} {
		SourceURL = s
		if programAbout().SourceURL != "" {
			t.Fatal("不应显示非公开源码地址")
		}
	}
	SourceURL = "https://example.org/src/releases/1.0.tar.gz"
	if programAbout().SourceURL != SourceURL {
		t.Fatal("合法地址未保留")
	}
}

func TestAboutRouteAccess(t *testing.T) {
	secret := "test-gateway-token-1234567890"
	g, err := New(Config{InternalPassword: secret, Name: "test", Backends: []platform.Node{{Name: "backend", URL: "http://127.0.0.1:1"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	h := g.Handler()
	for _, path := range []string{"/api/about", "/api/notices"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatalf("未签名请求应被拒绝，实际 %d", w.Code)
		}
		req = httptest.NewRequest("GET", path, nil)
		if err := platform.NewAuth(secret, nil).SignRequest(req); err != nil {
			t.Fatal(err)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK || !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("授权查询未正确隔离 %s (%d)", path, w.Code)
		}
		if path == "/api/about" {
			var got programInfo
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got != programAbout() || got.Version != Version || got.License != "AGPL-3.0-only" || got.Component != "gateway" {
				t.Fatalf("构建标识不匹配 %+v", got)
			}
		} else {
			var got noticeBundle
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Files["LICENSE"] == "" || len(got.Modules) == 0 {
				t.Fatal("许可响应不完整", err)
			}
		}
	}
}
