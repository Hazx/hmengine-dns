// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import "hmengine-dns/backend/internal/model"

// LocalBlockGraph 只读当前快照，复用解析器的视图回退及最接近祖先的通配符查找。
// 检查不访问上游，不读取网关缓存，也不触发真实请求计数。
type LocalBlockGraph struct{ graph *recordGraph }

func LocalBlockRecords(s model.State, now int64) LocalBlockGraph {
	s.Blocks = nil
	return LocalBlockGraph{buildRecordGraph(s, now, false)}
}

func (l LocalBlockGraph) Lookup(name, view string) ([]*model.Record, string) {
	entries, _ := l.graph.index.lookup(view, name)
	var records []*model.Record
	var target string
	for _, entry := range entries {
		r := l.graph.byRR[entry.rr]
		if r == nil {
			continue
		}
		records = append(records, r)
		if r.Type == "CNAME" {
			target = relationTarget(entry.rr)
		}
	}
	return records, target
}

func (l LocalBlockGraph) Chain(name, view string) []string {
	chain := []string{name}
	for len(chain) <= 16 {
		_, next := l.Lookup(name, view)
		if next == "" {
			break
		}
		for _, n := range chain {
			if n == next {
				return append(chain, next)
			}
		}
		chain = append(chain, next)
		name = next
	}
	return chain
}
