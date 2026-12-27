// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"hmengine-dns/backend/internal/model"
)

type libraryFilter struct {
	recordFilter
	Duplicate        *bool
	MinRefs, MaxRefs *int
}
type libraryQuery struct {
	Mode, ID, Type, Exclude string
	Search, Sort, Direction string
	Expected                uint64
	Filter                  libraryFilter
	Page, Size              int
	IDs, Recent             []string
}

type libraryRow struct {
	*model.CommonRecord
	References int  `json:"references"`
	Duplicate  bool `json:"duplicate"`
}

// 每次发布的业务快照不可变。索引只在管理查询时按需更新，DNS 请求不持有此锁。
type commonIndex struct {
	snapshot *model.State
	entries  map[string]*libraryRow
	links    map[string][]*model.Record
	domains  map[string][]string
	stats    map[string]int
}

func (b *Backend) libraryIndex(s *model.State) *commonIndex {
	b.libraryMu.Lock()
	defer b.libraryMu.Unlock()
	if b.library != nil && b.library.snapshot == s {
		return b.library
	}
	idx := &commonIndex{snapshot: s, entries: make(map[string]*libraryRow, len(s.CommonRecords)), links: map[string][]*model.Record{}, domains: map[string][]string{},
		stats: map[string]int{"enabled": 0, "disabled": 0, "unlinked": 0, "references": 0}}
	for i := range s.Records {
		r := &s.Records[i]
		if id := r.CommonRecordID; id != "" {
			idx.links[id] = append(idx.links[id], r)
			idx.domains[r.Name] = append(idx.domains[r.Name], id)
			idx.stats["references"]++
		}
	}
	first := map[string]*libraryRow{}
	for i := range s.CommonRecords {
		c := &s.CommonRecords[i]
		row := &libraryRow{CommonRecord: c, References: len(idx.links[c.ID])}
		idx.entries[c.ID] = row
		if c.Disabled {
			idx.stats["disabled"]++
		} else {
			idx.stats["enabled"]++
		}
		if row.References == 0 {
			idx.stats["unlinked"]++
		}
		key := model.CommonValueKey(*c)
		if other := first[key]; other != nil && key != "" {
			row.Duplicate = true
			other.Duplicate = true
		} else {
			first[key] = row
		}
	}
	if b.Store == nil || b.Store.State.Load() == s {
		b.library = idx
	}
	return idx
}

type facets struct {
	owners, projects, operators map[string]bool
}

func newFacets() facets { return facets{map[string]bool{}, map[string]bool{}, map[string]bool{}} }
func (f facets) add(owner, project, actor string) {
	f.owners[owner] = true
	f.projects[project] = true
	f.operators[actor] = true
}
func (f facets) put(out map[string]any) {
	for key, m := range map[string]map[string]bool{"owners": f.owners, "projects": f.projects, "operators": f.operators} {
		values := []string{}
		for v := range m {
			if v != "" {
				values = append(values, v)
			}
		}
		slices.Sort(values)
		out[key] = values
	}
}
func (q libraryQuery) bounds(n int) (int, int, int) {
	size := q.Size
	if !slices.Contains([]int{25, 50, 100, 200}, size) {
		size = 25
	}
	page := max(1, min(q.Page, (n+size-1)/size))
	start := (page - 1) * size
	return page, start, min(n, start+size)
}
func (q libraryQuery) sortRows(rows []*libraryRow) {
	col := collate.New(language.Chinese, collate.Numeric, collate.IgnoreCase)
	text := func(c *libraryRow) string {
		switch q.Sort {
		case "name":
			if c.Name != "" {
				return c.Name
			}
			return c.Value
		case "type":
			return c.Type
		case "owner":
			return c.Owner
		case "project":
			return c.Project
		case "remark":
			return c.Remark
		case "created_by":
			return c.CreatedBy
		default:
			return c.Value
		}
	}
	slices.SortFunc(rows, func(a, b *libraryRow) int {
		var d int
		switch q.Sort {
		case "created_at", "updated_at", "":
			x, y := a.CreatedAt, b.CreatedAt
			if q.Sort == "updated_at" {
				x, y = a.UpdatedAt, b.UpdatedAt
			}
			if (x == 0) != (y == 0) {
				if x == 0 {
					return 1
				}
				return -1
			}
			d = cmp.Compare(x, y)
		case "references":
			d = cmp.Compare(a.References, b.References)
		case "status":
			if a.Disabled != b.Disabled {
				if a.Disabled {
					d = 1
				} else {
					d = -1
				}
			}
		default:
			x, y := text(a), text(b)
			if (x == "") != (y == "") {
				if x == "" {
					return 1
				}
				return -1
			}
			d = col.CompareString(x, y)
		}
		if q.Direction != "asc" {
			d = -d
		}
		if d == 0 {
			d = cmp.Compare(b.CreatedAt, a.CreatedAt)
		}
		if d == 0 {
			d = cmp.Compare(a.ID, b.ID)
		}
		return d
	})
}

func (idx *commonIndex) matcher(q libraryQuery) (func(*libraryRow) bool, error) {
	search := strings.TrimSpace(strings.ToLower(q.Search))
	prefix, term, hasPrefix := strings.Cut(search, ":")
	term = strings.TrimSpace(term)
	if !hasPrefix {
		prefix = ""
	}
	match, err := recordMatcher(search)
	if err != nil {
		return nil, err
	}
	f := q.Filter
	if (f.MinRefs != nil && *f.MinRefs < 0) || (f.MaxRefs != nil && *f.MaxRefs < 0) || (f.MinRefs != nil && f.MaxRefs != nil && *f.MinRefs > *f.MaxRefs) {
		return nil, errors.New("关联数量范围无效")
	}
	var reverse map[string]bool
	if prefix == "domain" {
		reverse = recordSelection(idx.domains[model.Name(term)])
	}
	return func(c *libraryRow) bool {
		if f.MinRefs != nil && c.References < *f.MinRefs || f.MaxRefs != nil && c.References > *f.MaxRefs || f.Duplicate != nil && *f.Duplicate != c.Duplicate {
			return false
		}
		v := model.Record{Type: c.Type, Value: c.Value, Name: c.Name, ID: c.ID, Owner: c.Owner, Project: c.Project, Remark: c.Remark, CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Disabled: c.Disabled}
		if c.References > 0 {
			v.CommonRecordID = c.ID
		}
		if !f.matches(v, recordStatus(v, 0)) {
			return false
		}
		switch prefix {
		case "name":
			return strings.EqualFold(c.Name, term)
		case "domain":
			return reverse[c.ID]
		}
		return match(v)
	}, nil
}

func (b *Backend) queryLibrary(ctx context.Context, s *model.State, q libraryQuery) (map[string]any, error) {
	idx := b.libraryIndex(s)
	out := map[string]any{"revision": s.Revision, "total": len(s.CommonRecords), "stats": idx.stats}
	now := time.Now().Unix()
	switch q.Mode {
	case "detail", "history", "links", "link_ids", "link_export", "link_options":
		row := idx.entries[q.ID]
		if row == nil {
			return nil, errors.New("常用记录已不存在，请刷新列表")
		}
		out["record"] = row
		if q.Mode == "history" {
			history, err := b.Store.CommonHistory(ctx, q.ID, q.Page)
			if err != nil {
				return nil, err
			}
			out["history"] = history
			return out, nil
		}
		return out, idx.queryLinks(out, q, now)
	case "selection", "export":
		selected := recordSelection(q.IDs)
		if q.Mode == "selection" && len(selected) == 0 {
			return nil, errors.New("请选择常用记录")
		}
		rows := []*libraryRow{}
		items := []*model.CommonRecord{}
		for i := range s.CommonRecords {
			v := &s.CommonRecords[i]
			if len(selected) > 0 && !selected[v.ID] {
				continue
			}
			if q.Mode == "selection" {
				rows = append(rows, idx.entries[v.ID])
			} else {
				items = append(items, v)
			}
		}
		if len(selected) > 0 && len(selected) != len(rows)+len(items) {
			return nil, errors.New("选择的常用记录已变化，请刷新后重试")
		}
		if q.Mode == "selection" {
			out["common_records"] = rows
		} else {
			out["common_records"] = items
		}
		return out, nil
	case "", "ids", "picker", "options":
	default:
		return nil, errors.New("常用记录查询方式无效")
	}
	match, err := idx.matcher(q)
	if err != nil {
		return nil, err
	}
	fac := newFacets()
	rows := make([]*libraryRow, 0, len(idx.entries))
	eligible := func(row *libraryRow) bool {
		return row != nil && !row.Disabled && row.ID != q.Exclude && row.Type == q.Type
	}
	n := 0
	for _, row := range idx.entries {
		if q.Mode == "picker" && !eligible(row) {
			continue
		}
		n++
		if q.Mode == "picker" || q.Mode == "options" {
			fac.add(row.Owner, row.Project, row.CreatedBy)
		}
		if q.Mode != "options" && match(row) {
			rows = append(rows, row)
		}
	}
	out["total"] = n
	if q.Mode == "options" || q.Mode == "picker" {
		fac.put(out)
	}
	if q.Mode == "options" {
		return out, nil
	}
	if q.Mode == "ids" {
		ids := make([]string, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		slices.Sort(ids)
		out["ids"] = ids
		return out, nil
	}
	if q.Mode == "picker" {
		recent := []*libraryRow{}
		seen := map[string]bool{}
		for _, id := range q.Recent {
			if v := idx.entries[id]; eligible(v) && !seen[id] {
				seen[id] = true
				recent = append(recent, v)
			}
			if len(recent) == 5 {
				break
			}
		}
		out["recent"] = recent
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.sortRows(rows)
	page, start, end := q.bounds(len(rows))
	out["page"], out["matched"], out["common_records"] = page, len(rows), rows[start:end]
	return out, nil
}

func (idx *commonIndex) queryLinks(out map[string]any, q libraryQuery, now int64) error {
	all := idx.links[q.ID]
	stats := map[string]int{"enabled": 0, "disabled": 0, "expired": 0}
	out["total"], out["stats"] = len(all), stats
	match, err := recordMatcher(q.Search)
	if err != nil {
		return err
	}
	selected := recordSelection(q.IDs)
	fac := newFacets()
	rows := make([]*model.Record, 0, len(all))
	for _, v := range all {
		status := recordStatus(*v, now)
		if status == "soon" {
			stats["enabled"]++
		} else {
			stats[status]++
		}
		switch q.Mode {
		case "detail":
			continue
		case "link_options":
			fac.add(v.Owner, v.Project, v.CreatedBy)
		case "link_export":
			if len(selected) > 0 && !selected[v.ID] || len(selected) == 0 && !(q.Filter.matches(*v, status) && match(*v)) {
				continue
			}
			copy := *v
			copy.CommonRecordID = ""
			rows = append(rows, &copy)
		default:
			if q.Filter.matches(*v, status) && match(*v) {
				rows = append(rows, v)
			}
		}
	}
	switch q.Mode {
	case "link_options":
		fac.put(out)
		out["views"] = idx.snapshot.Views
	case "links":
		sortPage(rows, q.Sort, q.Direction, now)
		page, start, end := q.bounds(len(rows))
		out["page"], out["matched"], out["records"] = page, len(rows), rows[start:end]
	case "link_ids":
		ids := make([]string, len(rows))
		for i, v := range rows {
			ids[i] = v.ID
		}
		out["ids"] = ids
	case "link_export":
		if len(selected) > 0 && len(rows) != len(selected) {
			return errors.New("关联范围已变化，请重新选择")
		}
		out["records"] = rows
	}
	return nil
}
