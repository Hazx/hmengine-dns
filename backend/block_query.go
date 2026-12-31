// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"errors"
	"golang.org/x/net/idna"
	"hmengine-dns/backend/internal/model"
	"slices"
	"strconv"
	"strings"
)

type blockQuery struct {
	Mode, ID, Actor, Fingerprint, Sort, Search string
	Expected                                   uint64
	Page, Size                                 int
	Desc, Latest                               bool
	Filter                                     map[string]string
	IDs                                        []string
	Gateways                                   []model.BlockGateway
}
type blockRow struct {
	model.Block
	Match    string `json:"match"`
	Coverage string `json:"coverage"`
	Impact   int    `json:"impact"`
	Hits     uint64 `json:"hits"`
	LastHit  int64  `json:"last_hit"`
	Status   string `json:"status"`
}

// 仅复用同一个不可变快照，跨过规则有效期后重新计算覆盖关系。
func (b *Backend) blockSnapshot(s *model.State, now int64) *blockAnalysis {
	b.blockMu.Lock()
	defer b.blockMu.Unlock()
	if b.blockState != s || b.blockInfo == nil || b.blockInfo.until > 0 && b.blockInfo.until <= now {
		b.blockInfo = analyzeBlocks(s, now)
		b.blockState = s
	}
	return b.blockInfo
}

func blockSummary(q blockQuery, a *blockAnalysis, now int64) (map[string]any, map[string]model.RuleHits, map[string]any) {
	all := map[string]model.RuleHits{}
	nodes, detail := []any{}, []any{}
	ready, available := 0, 0
	partial := false
	for _, g := range q.Gateways {
		reason := g.Error
		ok := !g.Pending && g.Version == a.version
		if ok {
			ready++
		} else if reason == "" {
			reason = "等待同步当前规则快照"
		}
		if !g.Unavailable {
			available++
		}
		short := g.Partial || g.Unavailable || g.Started == 0 || now-g.Started < 86400 || !ok
		partial = partial || short
		nodes = append(nodes, map[string]any{"name": g.Gateway, "version": g.Version, "expected_version": a.version, "updated_at": g.Applied, "checked_at": g.Checked, "healthy": g.Healthy, "ready": ok, "reason": reason, "partial": short})
		var selected model.RuleHits
		for _, m := range g.Rules {
			r := a.byID[m.ID]
			if r == nil || m.Generation != r.Generation || r.Name != m.Name || r.View != m.View || blockAction(r.Action) != blockAction(m.Action) {
				continue
			}
			v := all[m.ID]
			v.Hits += m.Hits
			v.LastHit = max(v.LastHit, m.LastHit)
			v.Direct += m.Direct
			v.CNAME += m.CNAME
			all[m.ID] = v
			if m.ID == q.ID {
				selected = m
			}
		}
		detail = append(detail, map[string]any{"name": g.Gateway, "hits": selected.Hits, "direct": selected.Direct, "cname": selected.CNAME, "last_hit": selected.LastHit, "hours": selected.Hours, "top": selected.Top, "top_enabled": g.TopEnabled, "started_at": g.Started, "partial": short, "unavailable": g.Unavailable})
	}
	sync := map[string]any{"total": len(nodes), "available": available, "ready": ready, "partial": partial || available == 0, "nodes": nodes, "version": a.version}
	hist := all[q.ID]
	stats := map[string]any{"hits": hist.Hits, "direct": hist.Direct, "cname": hist.CNAME, "last_hit": hist.LastHit, "nodes": detail}
	return sync, all, stats
}

func blockSearch(f map[string]string) (func(*blockRow) bool, error) {
	text := strings.ToLower(strings.TrimSpace(f["search"]))
	field, value, has := strings.Cut(text, ":")
	value = strings.TrimSpace(value)
	if !has {
		field = ""
	}
	if field == "match" || field == "domain" {
		var err error
		value, err = model.BlockName(value)
		if err != nil || field == "match" && blockKind(value) != "exact" {
			return nil, errors.New("请输入有效域名，match: 仅接受具体域名")
		}
	}
	bounds := map[string]int64{}
	for _, p := range []string{"created", "updated", "expires", "last", "hits"} {
		low, high := p+"_from", p+"_to"
		if p == "hits" {
			low, high = "min_hits", "max_hits"
		}
		for _, k := range []string{low, high} {
			if f[k] == "" {
				continue
			}
			v, err := strconv.ParseInt(f[k], 10, 64)
			if err != nil || v < 0 {
				return nil, errors.New("筛选时间或命中范围无效")
			}
			bounds[k] = v
		}
		if f[high] != "" && bounds[low] > bounds[high] {
			return nil, errors.New("筛选范围起点大于终点")
		}
	}
	within := func(k string, v int64) bool {
		lo, hi := k+"_from", k+"_to"
		return (f[lo] == "" && f[hi] == "") || v > 0 && v >= bounds[lo] && (f[hi] == "" || v <= bounds[hi])
	}
	contains := func(what, term string) bool { return strings.Contains(strings.ToLower(what), strings.ToLower(term)) }
	return func(r *blockRow) bool {
		if f["match"] != "" && r.Match != f["match"] || f["action"] != "" && r.Action != f["action"] ||
			f["view"] != "" && !(f["view"] == "@default" && r.View == "") && f["view"] != r.View ||
			f["category"] != "" && !(f["category"] == "@empty" && r.Category == "") && f["category"] != r.Category ||
			f["source"] != "" && !slices.Contains(r.SourceNames(), f["source"]) && !(r.Source == "" && f["source"] == "手动添加") ||
			f["owner"] != "" && f["owner"] != r.Owner || f["actor"] != "" && f["actor"] != r.CreatedBy ||
			f["status"] != "" && f["status"] != r.Status && !(f["status"] == "enabled" && r.Status == "expiring") ||
			!contains(r.SourceID, f["source_id"]) || !contains(r.Batch, f["batch"]) ||
			f["coverage"] != "" && f["coverage"] != r.Coverage || f["impact"] != "" && (f["impact"] == "yes") != (r.Impact > 0) ||
			f["hits"] != "" && (f["hits"] == "yes") != (r.Hits > 0) || r.Hits < uint64(bounds["min_hits"]) || f["max_hits"] != "" && r.Hits > uint64(bounds["max_hits"]) ||
			!within("created", r.CreatedAt) || !within("updated", r.UpdatedAt) || !within("last", r.LastHit) || !within("expires", r.ExpiresAt) {
			return false
		}
		if text == "" {
			return true
		}
		switch field {
		case "domain":
			return r.Name == value
		case "match":
			base := blockBase(r.Name)
			return r.Name == value || r.Match == "tree" && value == base || r.Match != "exact" && strings.HasSuffix(value, "."+base)
		case "owner":
			return contains(r.Owner, value)
		case "source":
			return contains(r.Source+"\n"+r.OtherSources, value) || r.Source == "" && contains("手动添加", value)
		case "category":
			return contains(r.Category, value) || r.Category == "" && contains("未分类", value)
		case "batch":
			return contains(r.Batch, value)
		}
		if contains(strings.Join([]string{r.Name, r.View, r.Category, r.Source, r.OtherSources, r.SourceID, r.Batch, r.Remark, r.Owner, r.CreatedBy}, "\n"), text) {
			return true
		}
		if strings.Contains(r.Name, "xn--") {
			u, _ := idna.Lookup.ToUnicode(blockBase(r.Name))
			return contains(strings.TrimSuffix(r.Name, blockBase(r.Name))+u, text)
		}
		return false
	}, nil
}

// 命中数仅代表已采集的网关。缺失样本时可以证明命中过，不能证明没有命中或已达到统计上限。
func validateBlockHitFilter(f map[string]string, available int, partial bool) error {
	if f["hits"] == "" && f["min_hits"] == "" && f["max_hits"] == "" && f["last_from"] == "" && f["last_to"] == "" {
		return nil
	}
	if available == 0 {
		return errors.New("网关命中统计不可用，请移除命中次数及最近命中时间条件后重试")
	}
	if f["hits"] != "" && f["hits"] != "yes" && f["hits"] != "no" {
		return errors.New("命中筛选条件无效")
	}
	if partial && (f["hits"] == "no" || f["max_hits"] != "" || f["last_to"] != "") {
		return errors.New("网关统计覆盖不完整，请移除无命中、最多命中及最近命中截止时间条件后重试")
	}
	return nil
}

func compareBlocks(k string, x, y *blockRow) int {
	switch k {
	case "created_at", "":
		return cmp.Compare(x.CreatedAt, y.CreatedAt)
	case "expires_at":
		return cmp.Compare(x.ExpiresAt, y.ExpiresAt)
	case "updated_at":
		return cmp.Compare(x.UpdatedAt, y.UpdatedAt)
	case "hits":
		return cmp.Compare(x.Hits, y.Hits)
	case "last_hit":
		return cmp.Compare(x.LastHit, y.LastHit)
	case "impact":
		return cmp.Compare(x.Impact, y.Impact)
	}
	val := func(r *blockRow) string {
		switch k {
		case "match":
			return r.Match
		case "view":
			return r.View
		case "action":
			return r.Action
		case "category":
			return r.Category
		case "source":
			return r.Source
		case "source_id":
			return r.SourceID
		case "owner":
			return r.Owner
		case "created_by":
			return r.CreatedBy
		case "remark":
			return r.Remark
		case "coverage":
			return r.Coverage
		case "batch":
			return r.Batch
		case "status":
			return r.Status
		}
		return r.Name
	}
	return cmp.Compare(val(x), val(y))
}

func (b *Backend) queryBlocks(ctx context.Context, s *model.State, q blockQuery, now int64) (map[string]any, error) {
	out := map[string]any{"revision": s.Revision, "now": now}
	out["categories"], out["sources"] = s.EffectiveBlockCategories(), s.EffectiveBlockSources()
	switch q.Mode {
	case "history":
		rows, err := b.Store.BlockHistory(ctx, q.ID, q.Page)
		if err != nil {
			return nil, err
		}
		out["rows"], out["more"] = rows[:min(len(rows), 25)], len(rows) > 25
		return out, nil
	case "options", "recycle", "batches", "batch", "batch_export":
		return blockToolsData(s, q, now, out)
	case "", "detail", "export", "ids", "selection", "stats":
	default:
		return nil, errors.New("不支持的规则查询方式")
	}
	a := b.blockSnapshot(s, now)
	sync, hits, stats := blockSummary(q, a, now)
	out["sync"] = sync
	if q.Mode == "stats" {
		out["stats"] = stats
		return out, nil
	}
	if q.Filter == nil {
		q.Filter = map[string]string{}
	}
	match, err := blockSearch(q.Filter)
	if err != nil {
		return nil, err
	}
	if err := validateBlockHitFilter(q.Filter, sync["available"].(int), sync["partial"].(bool)); err != nil {
		return nil, err
	}
	counts := map[string]int{"total": len(s.Blocks)}
	owners, actors := map[string]bool{}, map[string]bool{}
	rows := make([]*blockRow, 0, len(s.Blocks))
	selected, inside, outside := []string{}, []string{}, []string{}
	selection := recordSelection(q.IDs)
	nextChange := int64(0)
	impacts := map[string]int{}
	if q.Filter["impact"] != "" || q.Sort == "impact" {
		blockImpacts(s, a, nil, nil, "", now, func(item blockImpact) { impacts[item.RuleID]++ })
	}
	for i := range s.Blocks {
		r := s.Blocks[i]
		if q.Mode == "detail" && q.ID != r.ID {
			continue
		}
		r.Action = blockAction(r.Action)
		status := "enabled"
		switch {
		case r.Disabled:
			status = "disabled"
		case r.ExpiresAt > 0 && r.ExpiresAt <= now:
			status = "expired"
		case r.ExpiresAt > 0 && r.ExpiresAt <= now+blockSoon:
			status = "expiring"
			counts["enabled"]++
		}
		counts[status]++
		if r.Action == "allow" {
			counts["allow"]++
		}
		if r.Owner != "" {
			owners[r.Owner] = true
		}
		if r.CreatedBy != "" {
			actors[r.CreatedBy] = true
		}
		if r.Active(now) && r.ExpiresAt > 0 {
			t := r.ExpiresAt
			if t > now+blockSoon {
				t -= blockSoon
			}
			if nextChange == 0 || nextChange > t {
				nextChange = t
			}
		}
		h := hits[r.ID]
		row := &blockRow{r, blockKind(r.Name), a.coverage[r.ID], impacts[r.ID], h.Hits, h.LastHit, status}
		if q.Mode == "detail" {
			impacts := []blockImpact{}
			blockImpacts(s, a, nil, nil, r.ID, now, func(item blockImpact) { impacts = append(impacts, item) })
			row.Impact = len(impacts)
			out["rule"], out["impact"], out["coverage"], out["stats"] = row, impacts, a.relations[r.ID], stats
			return out, nil
		}
		matched := match(row)
		if selection[r.ID] {
			selected = append(selected, r.ID)
			if matched {
				inside = append(inside, r.ID)
			} else {
				outside = append(outside, r.ID)
			}
		}
		if q.Mode == "selection" || q.Mode == "export" && len(selection) > 0 {
			matched = selection[r.ID]
		}
		if matched {
			rows = append(rows, row)
		}
	}
	if q.Mode == "detail" {
		return nil, errors.New("该规则已不存在，请刷新")
	}
	if q.Mode == "export" && len(selection) != len(selected) {
		return nil, errors.New("部分选中规则已不存在，请刷新后重试")
	}
	slices.SortFunc(rows, func(x, y *blockRow) int {
		c := compareBlocks(q.Sort, x, y)
		if c == 0 {
			return cmp.Compare(x.ID, y.ID)
		}
		if q.Desc || q.Sort == "" {
			return -c
		}
		return c
	})
	if q.Mode == "ids" {
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		out["ids"] = ids
		return out, nil
	}
	out["total"], out["inside"], out["outside"], out["selected"] = len(rows), inside, outside, selected
	if q.Mode == "export" || q.Mode == "selection" {
		out["rows"] = rows
		return out, nil
	}
	views := []string{}
	for _, v := range s.Views {
		views = append(views, v.Name)
	}
	out["counts"], out["next_change"], out["views"], out["owners"], out["actors"] = counts, nextChange, views, sortedBlockKeys(owners), sortedBlockKeys(actors)
	page, start, end := libraryQuery{Page: q.Page, Size: q.Size}.bounds(len(rows))
	out["rows"], out["page"] = rows[start:end], page
	return out, nil
}
