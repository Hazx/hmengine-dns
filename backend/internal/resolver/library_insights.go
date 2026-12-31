// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"github.com/miekg/dns"
	"strings"

	"hmengine-dns/backend/internal/model"
)

// LibraryDependency 以记录 ID 去重。MX 和 SRV 指向的主机由客户端单独查询。
type LibraryDependency struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	View    string `json:"view,omitempty"`
	Project string `json:"project,omitempty"`
	Value   string `json:"value"`
	Depth   int    `json:"depth"`
	Via     string `json:"via"`
	Soon    bool   `json:"soon,omitempty"`
}

type LibraryDirect struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	View     string `json:"view,omitempty"`
	Project  string `json:"project,omitempty"`
	State    string `json:"state"`
	Force    bool   `json:"force"`
	Wildcard string `json:"wildcard,omitempty"`
	Rule     string `json:"rule,omitempty"`
	Result   string `json:"result"`
}

type CommonGraph struct {
	Direct   []LibraryDirect     `json:"direct"`
	Indirect []LibraryDependency `json:"indirect"`
}

// CommonRelations 在管理快照上只建一次索引。同一域名多个目标不会重复统计引用。
func CommonRelations(s model.State, id string, now int64) CommonGraph {
	g := buildRecordGraph(s, now, true)
	var out CommonGraph
	direct := map[string]bool{}
	// 同一常用记录指向相同的目标。按作用域复用目标查询，避免反复展开同一大记录集。
	traces := map[[3]string]string{}
	for _, r := range s.Records {
		if id == "" || r.CommonRecordID != id {
			continue
		}
		direct[r.ID] = true
		entries, _ := g.index.lookup(r.View, r.Name)
		row := LibraryDirect{ID: r.ID, Name: r.Name, View: r.View, Project: r.Project, Force: r.ForceResolve,
			State: relationRow(r, now).State, Rule: g.restriction(r.Name, r.View, dns.StringToType[r.Type])}
		if isActiveRecord(r, now) && r.ExpiresAt > 0 && r.ExpiresAt <= now+7*86400 {
			row.State = "即将到期"
		}
		if strings.HasPrefix(r.Name, "*.") {
			row.Wildcard = "此项为通配记录，精确名称和更近的祖先优先"
		} else if len(entries) > 0 && g.byRR[entries[0].rr].Name != r.Name {
			row.Wildcard = "当前匹配 " + g.byRR[entries[0].rr].Name
		} else if r.Name != "." {
			parent := relationParent(r.Name)
			wild := "*." + parent
			if parent == "." {
				wild = "*."
			}
			if len(g.index.records[r.View+"/"+wild])+len(g.index.records["/"+wild]) > 0 {
				row.Wildcard = "同级通配 " + wild
			}
		}
		zone := g.zone(r.Name, r.View)
		key := [3]string{r.View, zone, row.State}
		if previous, ok := traces[key]; ok && row.Rule == "" {
			row.Result = previous
		} else {
			graph := RecordGraph{Zone: zone, Rule: row.Rule}
			g.trace(&graph, r, now)
			row.Result = graph.Result
			if row.Rule == "" {
				if len(graph.Chain) > 0 {
					var path []string
					for _, step := range graph.Chain {
						path = append(path, step.Name)
						if step.Type != "CNAME" {
							break
						}
					}
					row.Result = strings.Join(path, " → ") + " · " + row.Result
				}
				traces[key] = row.Result
			}
		}
		out.Direct = append(out.Direct, row)
	}
	out.Indirect = g.libraryDependencies(s, direct, now)
	return out
}

func CommonDependencies(s model.State, ids map[string]bool, now int64) []LibraryDependency {
	if len(ids) == 0 {
		return nil
	}
	return buildRecordGraph(s, now, true).libraryDependencies(s, ids, now)
}

func (g *recordGraph) libraryDependencies(s model.State, ids map[string]bool, now int64) []LibraryDependency {
	type step struct {
		root, via *model.Record
		scope     string
		depth     int
	}
	queue := []step{}
	seen := map[string]bool{}
	visited := map[[4]string]bool{}
	enqueue := func(root, via *model.Record, scope string, depth int) {
		key := [4]string{via.Name, via.View, scope, root.Type}
		if !visited[key] && depth < 16 {
			visited[key] = true
			queue = append(queue, step{root, via, scope, depth})
		}
	}
	for i := range s.Records {
		r := &s.Records[i]
		if !ids[r.ID] || !isActiveRecord(*r, now) {
			continue
		}
		seen[r.ID] = true
		enqueue(r, r, r.View, 0)
	}
	var out []LibraryDependency
	for len(queue) > 0 {
		hop := queue[0]
		queue = queue[1:]
		for _, ref := range g.references(hop.via.Name, hop.via.View, hop.scope) {
			if ref.Type != "CNAME" && hop.root.Type != "A" && hop.root.Type != "AAAA" && hop.root.Type != "CNAME" {
				continue
			}
			if hop.depth > 0 && hop.scope == "" && ref.View != "" && !g.reaches(hop.via.Name, ref.View, *hop.root) {
				continue
			}
			if !seen[ref.ID] {
				seen[ref.ID] = true
				out = append(out, LibraryDependency{ID: ref.ID, Name: ref.Name, View: ref.View, Project: ref.Project, Type: ref.Type, Value: ref.Value, Via: hop.via.Name, Depth: hop.depth + 1, Soon: ref.ExpiresAt > 0 && ref.ExpiresAt <= now+7*86400})
			}
			if ref.Type == "CNAME" {
				scope := hop.scope
				if scope == "" {
					scope = ref.View
				}
				enqueue(hop.root, ref, scope, hop.depth+1)
			}
		}
	}
	return out
}
