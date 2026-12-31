// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"hmengine-dns/controller/internal/platform"
)

//go:embed web/*
var assets embed.FS

type webVersion struct {
	Version string `json:"version"`
	BuildID string `json:"build_id"`
}

// 按文件名顺序计算，确保相同资源在不同节点和重启后得到相同标识。
func webBuildID(web fs.FS) (string, error) {
	hash := sha256.New()
	err := fs.WalkDir(web, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(web, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%d:%s%d:", len(path), path, len(data))
		hash.Write(data)
		return nil
	})
	return fmt.Sprintf("%x", hash.Sum(nil)[:16]), err
}

func registerWeb(mux *http.ServeMux) {
	web, err := fs.Sub(assets, "web")
	if err != nil {
		panic(err)
	}
	id, err := webBuildID(web)
	if err != nil {
		panic(err)
	}
	version := webVersion{Version, id}
	index := template.Must(template.ParseFS(web, "index.html"))
	var page bytes.Buffer
	if err := index.Execute(&page, version); err != nil {
		panic(err)
	}
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, http.StatusOK, version)
	})
	files := http.FileServer(http.FS(web))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
			return
		}
		path := r.URL.Path
		if path == "/" || path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(page.Bytes()))
			return
		}
		// 升级切换期间仍可能收到旧页面的请求，不能把新内容长期缓存到旧 URL。
		if (strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".css")) && r.URL.RawQuery == "v="+id {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
