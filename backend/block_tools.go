// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"hmengine-dns/backend/internal/model"
	"strings"
)

func blockToolsData(s *model.State, q blockQuery, now int64, out map[string]any) (map[string]any, error) {
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	matches := func(fields ...string) bool {
		return needle == "" || strings.Contains(strings.ToLower(strings.Join(fields, "\n")), needle)
	}
	var rows []any
	switch q.Mode {
	case "options":
		type count struct {
			Total    int   `json:"total"`
			Enabled  int   `json:"enabled"`
			Disabled int   `json:"disabled"`
			Expired  int   `json:"expired"`
			Last     int64 `json:"last"`
		}
		for _, key := range []string{"source", "category"} {
			stats := map[string]count{}
			for _, v := range s.Blocks {
				names := v.SourceNames()
				if key == "category" {
					names = []string{v.Category}
				} else if len(names) == 0 {
					names = []string{"手动添加"}
				}
				for _, name := range names {
					x := stats[name]
					x.Total++
					if v.Disabled {
						x.Disabled++
					} else if !v.Active(now) {
						x.Expired++
					} else {
						x.Enabled++
					}
					stats[name] = x
				}
			}
			if key == "source" {
				for _, batch := range s.BlockBatches {
					x := stats[batch.Source]
					x.Last = max(x.Last, batch.Time)
					stats[batch.Source] = x
				}
			}
			out[key+"_stats"] = stats
		}
		return out, nil
	case "recycle":
		out["views"] = model.ViewSnapshots(s.Views)
		out["retention_days"] = s.BlockRetention()
		for i := len(s.BlockRecycleBin) - 1; i >= 0; i-- {
			d := s.BlockRecycleBin[i]
			v := d.Rule
			if d.DeletedAt+int64(s.BlockRetention())*86400 > now && matches(v.Name, v.Owner, v.View, v.Source, v.Category, v.Remark, d.DeletedBy) {
				rows = append(rows, d)
			}
		}
	case "batches":
		for i := len(s.BlockBatches) - 1; i >= 0; i-- {
			bt := s.BlockBatches[i]
			bt.Items = nil
			if matches(bt.ID, bt.Source, bt.Actor) {
				rows = append(rows, bt)
			}
		}
	case "batch", "batch_export":
		for _, bt := range s.BlockBatches {
			if bt.ID != q.ID {
				continue
			}
			for _, it := range bt.Items {
				rule := it.After
				if rule == nil {
					rule = it.Before
				}
				if rule != nil && matches(rule.Name, rule.Remark, rule.Source, rule.View) {
					rows = append(rows, it)
				}
			}
			bt.Items = nil
			out["batch"] = bt
			break
		}
		if out["batch"] == nil {
			return nil, errors.New("找不到此导入批次")
		}
		if q.Mode == "batch_export" {
			out["rows"] = rows
			return out, nil
		}
	}
	page, start, end := libraryQuery{Page: q.Page, Size: q.Size}.bounds(len(rows))
	out["page"], out["total"], out["rows"] = page, len(rows), rows[start:end]
	return out, nil
}
