// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
)

const (
	componentName     = "backend"
	projectName       = "HMengine-DNS"
	projectCopyright  = "Copyright (c) 2026-2027 Hazx"
	projectLicense    = "AGPL-3.0-only"
	projectRepository = "https://github.com/Hazx/hmengine-dns"
	projectContact    = "hazx632823367@gmail.com"
)

// 由 Docker 构建入口通过 -ldflags 注入。独立编译未提供的字段保持为空。
var Revision, SourceDigest, SourceURL, SourceArchive, BuildTime string

type programInfo struct {
	Project       string `json:"project"`
	Component     string `json:"component"`
	Version       string `json:"version"`
	Copyright     string `json:"copyright"`
	License       string `json:"license"`
	Repository    string `json:"repository"`
	Revision      string `json:"revision"`
	SourceDigest  string `json:"source_digest"`
	SourceURL     string `json:"source_url"`
	SourceArchive string `json:"source_archive"`
	BuildTime     string `json:"build_time"`
	GoVersion     string `json:"go_version"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	Contact       string `json:"contact"`
}

func programAbout() programInfo {
	link := SourceURL
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(link, "?#\\ \t\r\n") {
		link = ""
	}
	return programInfo{
		Project: projectName, Component: componentName, Version: Version,
		Copyright: projectCopyright, License: projectLicense, Repository: projectRepository,
		Revision: Revision, SourceDigest: SourceDigest, SourceURL: link, SourceArchive: SourceArchive,
		BuildTime: BuildTime, GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		Contact: projectContact,
	}
}

// 仅嵌入随本组件发布的公开文件，接口不接受文件路径。
//
//go:embed LICENSE COPYRIGHT LICENSING.md THIRD-PARTY-NOTICES.md
//go:embed licenses/Apache-2.0.txt licenses/GCC-exception-3.1.txt licenses/GPL-3.0.txt licenses/LGPL-2.1.txt licenses/Unicode-3.0.txt
//go:embed licenses/armon-go-metrics/LICENSE.txt
//go:embed licenses/dustin-go-humanize/LICENSE.txt licenses/dustin-go-humanize/NOTICE.txt
//go:embed licenses/fatih-color/LICENSE.txt
//go:embed licenses/go/COPYRIGHTS.txt licenses/go/LICENSE.txt licenses/go/NOTICES.txt licenses/go/PATENTS.txt
//go:embed licenses/go-yaml-v3/LICENSE.txt licenses/go-yaml-v3/NOTICE.txt
//go:embed licenses/google-uuid/LICENSE.txt
//go:embed licenses/hashicorp-go-hclog/LICENSE.txt licenses/hashicorp-go-hclog/NOTICE.txt
//go:embed licenses/hashicorp-go-immutable-radix/LICENSE.txt
//go:embed licenses/hashicorp-go-metrics/LICENSE.txt
//go:embed licenses/hashicorp-go-msgpack-v2/LICENSE.txt
//go:embed licenses/hashicorp-golang-lru/LICENSE.txt
//go:embed licenses/hashicorp-raft/LICENSE.txt
//go:embed licenses/mattn-go-colorable/LICENSE.txt
//go:embed licenses/mattn-go-isatty/LICENSE.txt
//go:embed licenses/miekg-dns/AUTHORS.txt licenses/miekg-dns/COPYRIGHT.txt licenses/miekg-dns/LICENSE.txt
//go:embed licenses/modernc-libc/AUTHORS.txt licenses/modernc-libc/COPYRIGHT-MUSL.txt licenses/modernc-libc/LICENSE-GO.txt licenses/modernc-libc/LICENSE.txt licenses/modernc-libc/NOTICES.txt
//go:embed licenses/modernc-mathutil/AUTHORS.txt licenses/modernc-mathutil/LICENSE.txt
//go:embed licenses/modernc-memory/AUTHORS.txt licenses/modernc-memory/LICENSE-GO.txt licenses/modernc-memory/LICENSE-LOGO.txt licenses/modernc-memory/LICENSE-MMAP-GO.txt licenses/modernc-memory/LICENSE.txt
//go:embed licenses/modernc-sqlite/AUTHORS.txt licenses/modernc-sqlite/LICENSE.txt licenses/modernc-sqlite/NOTICE.txt
//go:embed licenses/ncruces-go-strftime/LICENSE.txt
//go:embed licenses/remyoudompheng-bigfft/LICENSE.txt
var legalFiles embed.FS

type moduleNotice struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	License string   `json:"license"`
	Source  string   `json:"source"`
	URL     string   `json:"url"`
	Files   []string `json:"files"`
}

type noticeBundle struct {
	Files   map[string]string `json:"files"`
	Modules []moduleNotice    `json:"modules"`
}

// 第三方声明表是模块、版本和许可原文的唯一索引。测试核对 go.mod 和所有链接。
func noticeModules(markdown string) []moduleNotice {
	link := regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	var modules []moduleNotice
	for _, line := range strings.Split(markdown, "\n") {
		cols := strings.Split(line, "|")
		if len(cols) != 7 {
			continue
		}
		m := link.FindStringSubmatch(cols[1])
		src := link.FindStringSubmatch(cols[2])
		if m == nil || src == nil {
			continue
		}
		entry := moduleNotice{Name: m[1], URL: m[2], Version: src[1], Source: src[2], License: strings.TrimSpace(cols[4])}
		for _, ref := range link.FindAllStringSubmatch(cols[5], -1) {
			entry.Files = append(entry.Files, ref[2])
		}
		modules = append(modules, entry)
	}
	return modules
}

func loadNotices() (noticeBundle, error) {
	bundle := noticeBundle{Files: make(map[string]string)}
	err := fs.WalkDir(legalFiles, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := legalFiles.ReadFile(path)
		if err != nil {
			return err
		}
		bundle.Files[path] = string(data)
		return nil
	})
	if err != nil {
		return noticeBundle{}, err
	}
	bundle.Modules = noticeModules(bundle.Files["THIRD-PARTY-NOTICES.md"])
	return bundle, nil
}

// 只有查看原文时才读取整包，后续请求共享只读的编码结果。
var noticesJSON = sync.OnceValues(func() ([]byte, error) {
	bundle, err := loadNotices()
	if err != nil {
		return nil, err
	}
	return json.Marshal(bundle)
})

func aboutHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(programAbout())
}

func noticesHTTP(w http.ResponseWriter, _ *http.Request) {
	data, err := noticesJSON()
	if err != nil {
		http.Error(w, "无法读取授权材料", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func printNotices(out io.Writer) error {
	bundle, err := loadNotices()
	if err != nil {
		return err
	}
	names := []string{"THIRD-PARTY-NOTICES.md"}
	if _, ok := bundle.Files["WEB-NOTICES.md"]; ok {
		names = append(names, "WEB-NOTICES.md")
	}
	var texts []string
	for name := range bundle.Files {
		if strings.HasPrefix(name, "licenses/") {
			texts = append(texts, name)
		}
	}
	sort.Strings(texts)
	for _, name := range append(names, texts...) {
		if _, err := fmt.Fprintf(out, "--- %s ---\n%s\n", name, bundle.Files[name]); err != nil {
			return err
		}
	}
	return nil
}

func printSource(out io.Writer, info programInfo) {
	fmt.Fprintln(out, "Repository    ", info.Repository)
	if info.Revision != "" {
		fmt.Fprintln(out, "Revision      ", info.Revision)
	}
	if info.SourceArchive != "" {
		fmt.Fprintln(out, "Archive       ", info.SourceArchive)
	}
	if info.SourceDigest != "" {
		fmt.Fprintln(out, "Archive SHA256", info.SourceDigest)
	}
	if info.SourceURL != "" {
		fmt.Fprintln(out, "Source        ", info.SourceURL)
	} else {
		fmt.Fprintln(out, "对应源码请向此构建的提供者获取。 / Ask the distributor for the source of this build.")
	}
}

var (
	showAbout     = flag.Bool("about", false, "显示程序、版权、构建与授权摘要并退出")
	showLicense   = flag.Bool("license", false, "显示 GNU AGPL 第 3 版英文原文并退出")
	showNotices   = flag.Bool("notices", false, "显示第三方声明和随附的许可原文并退出")
	showSource    = flag.Bool("source", false, "显示对应源码获取方式和归档摘要并退出")
	showBuildInfo = flag.Bool("build-info", false, "以 JSON 输出构建信息并退出")
)

// 在读取节点配置、连接数据库或开放监听之前处理。
func infoCommand() bool {
	var err error
	switch {
	case *showAbout:
		info := programAbout()
		fmt.Printf("%s %s %s\n%s | %s\nPlatform       %s/%s\nGo version     %s\n",
			info.Project, info.Component, info.Version, info.Copyright, info.License, info.OS, info.Arch, info.GoVersion)
		if info.BuildTime != "" {
			fmt.Println("Build time    ", info.BuildTime)
		}
		printSource(os.Stdout, info)
		fmt.Printf("License        -license\nNotices        -notices\nSource         -source\nCommercial     %s\n", info.Contact)
	case *showLicense:
		var text []byte
		text, err = legalFiles.ReadFile("LICENSE")
		if err == nil {
			_, err = os.Stdout.Write(text)
		}
	case *showNotices:
		err = printNotices(os.Stdout)
	case *showSource:
		printSource(os.Stdout, programAbout())
	case *showBuildInfo:
		err = json.NewEncoder(os.Stdout).Encode(programAbout())
	default:
		return false
	}
	if err != nil {
		log.Fatal(err)
	}
	return true
}

func logLicense() {
	log.Printf("%s | %s | %s", projectCopyright, projectLicense, projectRepository)
}
