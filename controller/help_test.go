// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
)

type helpTopic struct {
	Title    string
	Children []helpTopic
	Blocks   []json.RawMessage
}

// 同时检查随程序交付的正文与页面入口，防止文档脱离发布清单或出现无法展示的条目。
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
			if !strings.Contains(string(index), resource) {
				t.Fatalf("未登记帮助资源 %s", file)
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
