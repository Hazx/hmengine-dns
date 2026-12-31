// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"strings"

	"hmengine-dns/backend/internal/model"
)

func unlinkedMatch(r model.Record, kind, valueKey string) bool {
	return r.CommonRecordID == "" && r.Type == kind && valueKey != "" &&
		model.CommonValueKey(model.CommonRecord{Type: r.Type, Value: r.Value}) == valueKey
}

// 从常用条目或未关联的普通记录出发。显式选择只按 ID 提交，绝不因同值直接关联。
func (idx *commonIndex) candidates(q libraryQuery, now int64) (map[string]any, error) {
	out := map[string]any{"revision": idx.snapshot.Revision, "now": now}
	var kind, key string
	switch {
	case q.ID != "" && q.DomainID == "":
		entry := idx.entries[q.ID]
		if entry == nil || entry.Disabled {
			return nil, errors.New("请选择一条已启用的常用记录")
		}
		kind, key = entry.Type, idx.keys[entry.ID]
	case q.DomainID != "" && q.ID == "":
		for i := range idx.snapshot.Records {
			r := &idx.snapshot.Records[i]
			if r.ID == q.DomainID && r.CommonRecordID == "" {
				kind, key = r.Type, model.CommonValueKey(model.CommonRecord{Type: r.Type, Value: r.Value})
				out["record"] = r
				break
			}
		}
		if key == "" {
			return nil, errors.New("原域名记录已被关联或不存在，请刷新后重试")
		}
		if q.Mode == "candidates" {
			choices := []*libraryRow{}
			for id, entry := range idx.entries {
				if entry.Type == kind && idx.keys[id] == key {
					choices = append(choices, entry)
				}
			}
			q.sortRows(choices)
			out["alternatives"] = choices
		}
	default:
		return nil, errors.New("请指定常用记录或域名记录")
	}
	match, err := recordMatcher(q.Search)
	if err != nil {
		return nil, err
	}
	selected := recordSelection(q.IDs)
	outside := []string{}
	rows := []*model.Record{}
	fac := newFacets()
	for i := range idx.snapshot.Records {
		r := &idx.snapshot.Records[i]
		if !unlinkedMatch(*r, kind, key) {
			continue
		}
		fac.add(r.Owner, r.Project, r.CreatedBy)
		if q.Filter.matches(*r, recordStatus(*r, now)) && match(*r) {
			rows = append(rows, r)
		} else if selected[r.ID] {
			outside = append(outside, r.ID)
		}
	}
	out["matched"] = len(rows)
	if q.Mode == "candidate_ids" {
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		out["ids"] = ids
		return out, nil
	}
	fac.put(out)
	out["views"] = idx.snapshot.Views
	out["outside"] = outside
	sortPage(rows, q.Sort, q.Direction, now)
	page, start, end := q.bounds(len(rows))
	out["page"], out["records"] = page, rows[start:end]
	return out, nil
}

func bindLibrary(s *model.State, q commonRequest) error {
	selected := recordSelection(q.IDs)
	if len(selected) == 0 || len(selected) != len(q.IDs) || selected[""] {
		return errors.New("请选择未关联的域名记录")
	}
	id := q.Target
	if q.Action == "create" {
		id = q.Record.ID
	}
	for _, item := range s.CommonRecords {
		if item.ID != id {
			continue
		}
		if item.Disabled {
			return errors.New("停用的常用记录不能新增关联")
		}
		kind := strings.ToUpper(item.Type)
		key := model.CommonValueKey(item)
		for i := range s.Records {
			r := &s.Records[i]
			if !selected[r.ID] {
				continue
			}
			if !unlinkedMatch(*r, kind, key) {
				return fmt.Errorf("%s 已有关联或记录类型、记录值不匹配，请重新选择", r.Name)
			}
			r.CommonRecordID = id
			delete(selected, r.ID)
		}
		if len(selected) > 0 {
			return errors.New("存在已删除的域名记录，请重新选择")
		}
		return nil
	}
	return errors.New("目标常用记录不存在")
}
