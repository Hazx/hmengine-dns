// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

type helpTopic struct {
	Title    string
	Children []helpTopic
	Blocks   []json.RawMessage
}

// 从侧栏取栏目键，防止新增栏目时同时漏掉帮助文件、页面入口和镜像清单。
func TestHelpCoverage(t *testing.T) {
	app, err := assets.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	nav := regexp.MustCompile(`(?s)const\s+pages\s*=\s*\[(.*?)\];`).FindSubmatch(app)
	if nav == nil {
		t.Fatal("找不到侧栏栏目定义")
	}
	keys := regexp.MustCompile(`\[\s*"([^"]+)"\s*,`).FindAllSubmatch(nav[1], -1)
	index, err := assets.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(".dockerignore")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]int{}
	for _, line := range strings.Fields(string(manifest)) {
		if strings.HasPrefix(line, "!web/help-") && strings.HasSuffix(line, ".json") {
			listed[line[1:]]++
		}
	}
	docs, err := fs.Glob(assets, "web/help-*.json")
	if err != nil {
		t.Fatal(err)
	}
	registered := strings.Count(string(index), `name="page-help"`)
	if len(keys) == 0 || len(keys) != registered || len(keys) != len(docs) || len(keys) != len(listed) {
		t.Errorf("帮助数量不符，侧栏 %d，页面入口 %d，内嵌文档 %d，构建清单 %d", len(keys), registered, len(docs), len(listed))
	}
	seen := map[string]bool{}
	for _, match := range keys {
		key := string(match[1])
		if seen[key] {
			t.Errorf("栏目键重复 %q", key)
		}
		seen[key] = true
		name := "web/help-" + key + ".json"
		if listed[name] != 1 {
			t.Errorf("构建清单中的 %s 应恰好出现一次", name)
		}
		if _, err := fs.Stat(assets, name); err != nil {
			t.Error(err)
		}
	}
}

// 检查文档入口、可展示内容与示例表格。
func TestPageHelp(t *testing.T) {
	docs, err := fs.Glob(assets, "web/help-*.json")
	if err != nil || len(docs) == 0 {
		t.Fatalf("读取帮助文件 %v: %v", docs, err)
	}
	index, err := assets.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range docs {
		t.Run(file, func(t *testing.T) {
			key := strings.TrimSuffix(strings.TrimPrefix(file, "web/help-"), ".json")
			resource := `data-page="` + key + `" content="/help-` + key + `.json?v={{.BuildID}}"`
			if strings.Count(string(index), resource) != 1 {
				t.Fatalf("帮助资源 %s 必须恰好登记一次", file)
			}
			data, err := assets.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct{ Sections []helpTopic }
			if err = json.Unmarshal(data, &doc); err != nil || len(doc.Sections) == 0 {
				t.Fatalf("无效的帮助文档 %s: %v", file, err)
			}
			names := map[string]bool{}
			var visit func([]helpTopic)
			visit = func(topics []helpTopic) {
				for _, topic := range topics {
					if topic.Title == "" || len(topic.Blocks)+len(topic.Children) == 0 {
						t.Errorf("空帮助条目 %q", topic.Title)
					}
					names[topic.Title] = true
					for _, raw := range topic.Blocks {
						if len(raw) > 0 && raw[0] == '"' {
							continue
						}
						var b struct {
							Rows               [][]string
							Headers            []string
							Copy               []int
							Steps              []string
							Tip, Warning, Code string
						}
						if err := json.Unmarshal(raw, &b); err != nil {
							t.Fatalf("%s: %v", topic.Title, err)
						}
						if len(b.Rows)+len(b.Steps) == 0 && b.Tip == "" && b.Warning == "" && b.Code == "" {
							t.Errorf("%s 中的内容无法显示", topic.Title)
						}
						width := len(b.Headers)
						if width == 0 {
							width = 2
						}
						for _, row := range b.Rows {
							if len(row) != width {
								t.Errorf("%s 表格列数不符", topic.Title)
							}
						}
						for _, col := range b.Copy {
							if col < 0 || col >= width {
								t.Errorf("%s 复制列超出范围", topic.Title)
							}
						}
					}
					visit(topic.Children)
				}
			}
			visit(doc.Sections)
			if key == "records" {
				for _, typ := range []string{"A", "AAAA", "CNAME", "TXT", "MX", "SRV", "PTR", "SOA", "NS"} {
					if !names[typ+" 记录"] {
						t.Errorf("缺少 %s 记录的示例", typ)
					}
				}
			}
		})
	}
}
