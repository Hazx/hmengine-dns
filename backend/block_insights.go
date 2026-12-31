// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"golang.org/x/net/publicsuffix"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
	"net/netip"
	"slices"
	"strings"
	"time"
)

func blockKind(name string) string {
	if strings.HasPrefix(name, "**.") {
		return "tree"
	}
	if strings.HasPrefix(name, "*.") {
		return "sub"
	}
	return "exact"
}
func blockBase(n string) string { return strings.TrimPrefix(strings.TrimPrefix(n, "**."), "*.") }
func blockAction(a string) string {
	if a == "allow" {
		return "allow"
	}
	return "block"
}

type blockRelation struct {
	RelatedID string `json:"related_id,omitempty"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	View      string `json:"view"`
	Relation  string `json:"relation"`
}
type blockAnalysis struct {
	byID       map[string]*model.Block
	index, all *model.BlockIndex
	version    string
	relations  map[string][]blockRelation
	coverage   map[string]string
	until      int64
}

func (a *blockAnalysis) addRelation(r, parent *model.Block) {
	if parent.ID == r.ID || parent.View != "" && r.View != "" && parent.View != r.View {
		return
	}
	partial := parent.View != "" && r.View == "" || parent.ExpiresAt != 0 && (r.ExpiresAt == 0 || parent.ExpiresAt < r.ExpiresAt)
	rel, rev := "被此规则覆盖", "覆盖此规则"
	if partial {
		rel, rev = "部分重叠（范围、视图或期限）", "部分重叠（范围、视图或期限）"
	}
	if r.Action == "allow" || parent.Action == "allow" {
		rel, rev = "例外与屏蔽范围重叠", "例外与屏蔽范围重叠"
		if r.Action == "allow" && parent.Action == "allow" {
			rel, rev = "全局例外", "指定视图例外"
		}
		if parent.Action == "allow" && r.Action != "allow" {
			rel, rev = "当前视图的同名屏蔽优先", "此视图的同名屏蔽优先"
		}
	}
	a.relations[r.ID] = append(a.relations[r.ID], blockRelation{r.ID, parent.ID, parent.Name, parent.View, rel})
	a.relations[parent.ID] = append(a.relations[parent.ID], blockRelation{parent.ID, r.ID, r.Name, r.View, rev})
	if r.Action == "allow" {
		if parent.Action != "allow" {
			a.coverage[r.ID] = "partial"
		}
	} else if partial || parent.Action == "allow" {
		if a.coverage[r.ID] != "covered" {
			a.coverage[r.ID] = "partial"
		}
	} else {
		a.coverage[r.ID] = "covered"
	}
	if parent.Action == "allow" {
		// 指定视图中的同名精确屏蔽优先于全局例外，它本身不构成可放行的范围。
		if r.Action != "allow" && r.Name != parent.Name {
			a.coverage[parent.ID] = "partial"
		}
	} else if a.coverage[parent.ID] == "" {
		a.coverage[parent.ID] = "covers"
	}
}
func analyzeBlocks(s *model.State, now int64) *blockAnalysis {
	p := model.NewBlockPolicy(*s)
	idx, _ := p.Compile()
	a := &blockAnalysis{byID: map[string]*model.Block{}, index: idx, version: p.Version(), coverage: map[string]string{}, relations: map[string][]blockRelation{}}
	byName := make(map[string][]*model.Block)
	for i := range s.Blocks {
		r := &s.Blocks[i]
		a.byID[r.ID] = r
		if r.Disabled {
			p.Rules = append(p.Rules, model.BlockRule{ID: r.ID, Name: r.Name, View: r.View, Action: r.Action, ExpiresAt: r.ExpiresAt})
		}
		if !r.Active(now) {
			continue
		}
		if r.ExpiresAt > 0 && (a.until == 0 || a.until > r.ExpiresAt) {
			a.until = r.ExpiresAt
		}
		byName[r.Name] = append(byName[r.Name], r)
		if r.Action == "allow" {
			a.coverage[r.ID] = "orphan"
		}
	}
	a.all, _ = p.Compile()
	for i := range s.Blocks {
		r := &s.Blocks[i]
		if !r.Active(now) {
			continue
		}
		kind := blockKind(r.Name)
		for _, other := range byName[r.Name] {
			if other.View == "" {
				a.addRelation(r, other)
			}
		}
		for base, n := blockBase(r.Name), blockBase(r.Name); n != ""; {
			for _, parent := range byName["**."+n] {
				if n != base || kind != "tree" {
					a.addRelation(r, parent)
				}
			}
			// 同根的 *. 与 **. 已在上面的 **. 分支建立双向关系。
			if n != base {
				for _, parent := range byName["*."+n] {
					a.addRelation(r, parent)
				}
			}
			_, n, _ = strings.Cut(n, ".")
		}
	}
	return a
}

type blockImpact struct {
	PreviousID string   `json:"previous_id,omitempty"`
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	View       string   `json:"view"`
	Type       string   `json:"type"`
	Value      string   `json:"value"`
	Forced     bool     `json:"forced"`
	Chain      []string `json:"chain"`
	Change     string   `json:"change"`
	Rule       string   `json:"rule"`
	RuleID     string   `json:"rule_id"`
	Previous   string   `json:"previous,omitempty"`
}

func blockWinner(a *blockAnalysis, names []string, view string, now int64) *model.BlockRule {
	var allow *model.BlockRule
	for _, name := range names {
		if rule := a.index.Decide(name, view, now); rule != nil {
			if rule.Action != "allow" {
				return rule
			}
			if allow == nil {
				allow = rule
			}
		}
	}
	return allow
}
func deniedBy(r *model.BlockRule) bool { return r != nil && r.Action != "allow" }

// 对具体名称和通配符记录分别查找，记录实际生效的视图和解析链。
// 通配符规则与通配符记录重叠时仅添加代表范围，不枚举虚构的域名集合。
func blockImpacts(s *model.State, a, next *blockAnalysis, changed map[string]bool, target string, now int64, visit func(blockImpact)) {
	if len(s.Records) == 0 {
		return
	}
	graph := resolver.LocalBlockRecords(*s, now)
	scopes := map[string]bool{"": true}
	names := map[string]bool{}
	wildcard := false
	for _, r := range s.Records {
		if !r.Disabled && (r.ExpiresAt == 0 || r.ExpiresAt > now) {
			names[r.Name] = true
			wildcard = wildcard || strings.HasPrefix(r.Name, "*.")
			scopes[r.View] = true
		}
	}
	for _, x := range []*blockAnalysis{a, next} {
		if x == nil {
			continue
		}
		for _, r := range x.byID {
			if !r.Active(now) {
				continue
			}
			scopes[r.View] = true
			if wildcard {
				base := blockBase(r.Name)
				if blockKind(r.Name) != "sub" {
					names[base] = true
				}
				if blockKind(r.Name) != "exact" {
					names["*."+base] = true
				}
			}
		}
	}
	views := sortedBlockKeys(scopes)
	for _, n := range sortedBlockKeys(names) {
		for _, view := range views {
			rs, _ := graph.Lookup(n, view)
			if len(rs) == 0 {
				continue
			}
			chain := graph.Chain(n, view)
			old := blockWinner(a, chain, view, now)
			winner := old
			if next != nil {
				winner = blockWinner(next, chain, view, now)
			}
			oldID, newID := "", ""
			if old != nil {
				oldID = old.ID
			}
			if winner != nil {
				newID = winner.ID
			}
			if target != "" && oldID != target && newID != target {
				continue
			}
			if next != nil && !changed[oldID] && !changed[newID] {
				continue
			}
			if old == nil && winner == nil {
				continue
			}
			status := "retained"
			if !deniedBy(old) && deniedBy(winner) {
				status = "added"
			} else if deniedBy(old) && !deniedBy(winner) {
				status = "released"
			} else if !deniedBy(winner) {
				status = "allowed"
			}
			if next == nil {
				if deniedBy(old) {
					status = "blocked"
				} else {
					status = "allowed"
				}
			}
			for _, r := range rs {
				item := blockImpact{ID: r.ID, Name: r.Name, View: view, Type: r.Type, Value: r.Value, Forced: r.ForceResolve, Chain: chain, Change: status, RuleID: newID}
				if winner != nil {
					item.Rule = winner.Name
				}
				if old != nil {
					item.Previous, item.PreviousID = old.Name, old.ID
				}
				visit(item)
			}
		}
	}
}

func sortedBlockKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

type blockCheck struct {
	Name, IP, View string
	Expected       uint64
}

func matchBlocks(s *model.State, q blockCheck, now int64) (map[string]any, error) {
	n, err := model.BlockName(q.Name)
	if err != nil || blockKind(n) != "exact" {
		return nil, errors.New("请输入完整域名，不能使用通配符")
	}
	view := q.View
	if ip := strings.TrimSpace(q.IP); ip != "" {
		addr, e := netip.ParseAddr(ip)
		if e != nil || addr.Zone() != "" {
			return nil, errors.New("请输入有效的客户端 IP 地址")
		}
		view = model.SelectView(*s, addr)
	}
	if view != "" && !slices.ContainsFunc(s.Views, func(v model.View) bool { return v.Name == view }) {
		return nil, errors.New("解析视图不存在")
	}
	a := analyzeBlocks(s, now)
	chain := resolver.LocalBlockRecords(*s, now).Chain(n, view)
	steps := []any{}
	blocked := false
	for _, name := range chain {
		winner := ""
		if hit := a.index.Decide(name, view, now); hit != nil {
			winner = hit.ID
			blocked = blocked || hit.Action != "allow"
		}
		rows := []any{}
		for _, cand := range a.all.Candidates(name, view) {
			b := *a.byID[cand.ID]
			reason := "优先级较低"
			switch {
			case b.Disabled:
				reason = "已停用"
			case !b.Active(now):
				reason = "已到期"
			case b.ID == winner:
				reason = "优先生效"
			}
			b.Action = blockAction(b.Action)
			rows = append(rows, struct {
				model.Block
				Reason string `json:"reason"`
			}{b, reason})
		}
		steps = append(steps, map[string]any{"name": name, "winner": winner, "rules": rows})
		if blocked {
			break
		}
	}
	return map[string]any{"view": view, "steps": steps, "blocked": blocked, "revision": s.Revision}, nil
}

func riskWarnings(s *model.State, r model.Block) []string {
	var warnings []string
	base := blockBase(r.Name)
	if blockKind(r.Name) != "exact" {
		domain := strings.TrimSuffix(base, ".")
		if suffix, _ := publicsuffix.PublicSuffix(domain); suffix == domain {
			warnings = append(warnings, "规则 "+r.Name+" 涵盖整个公共后缀或顶级域，可能中断大量域名解析")
		}
	}
	for _, z := range s.Zones {
		if z.View != "" && r.View != "" && z.View != r.View {
			continue
		}
		if (blockKind(r.Name) != "exact" && model.Under(z.Name, base)) || z.Name == r.Name {
			warnings = append(warnings, "规则 "+r.Name+" 涉及本地解析区域 "+z.Name)
		}
	}
	return warnings
}

const blockSoon = int64(7 * 24 * time.Hour / time.Second)
