// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
)

func recordRelations(s model.State, record model.Record, now int64) any {
	return resolver.RecordRelations(s, record, now)
}

func recordImpacts(old, next model.State, now int64) []string {
	return resolver.RecordImpacts(old, next, now)
}

// 合并以视图、域名、类型和规范化记录值为键。四项只发一次，其余只发差异字段。
type importDifference struct {
	Kind    string            `json:"kind"`
	Name    string            `json:"name"`
	View    string            `json:"view,omitempty"`
	Type    string            `json:"type"`
	Value   string            `json:"value"`
	Changes map[string][2]any `json:"changes,omitempty"`
}

func recordImportDiff(old, next model.State, touched map[int]bool) any {
	previous := make(map[string]*model.Record, len(old.Records))
	for i := range old.Records {
		v := &old.Records[i]
		previous[v.ID] = v
	}
	rows := make([]importDifference, 0, len(touched))
	for i, v := range next.Records {
		before := previous[v.ID]
		row := importDifference{Name: v.Name, View: v.View, Type: v.Type, Value: v.Value}
		switch {
		case before == nil:
			row.Kind = "added"
		case *before == v:
			if !touched[i] {
				continue
			}
			row.Kind = "unchanged"
		case !touched[i] && !before.Disabled && v.Disabled:
			row.Kind = "conflict"
		case !touched[i] && before.TTL != v.TTL:
			row.Kind = "ttl"
		default:
			row.Kind = "updated"
		}
		if row.Kind != "unchanged" {
			row.Changes = make(map[string][2]any)
			add := func(field string, a, b any) {
				if before == nil {
					if b == "" || b == false || b == int64(0) {
						return
					}
					a = nil
				} else if a == b {
					return
				}
				row.Changes[field] = [2]any{a, b}
			}
			var b model.Record
			if before != nil {
				b = *before
			}
			add("ttl", b.TTL, v.TTL)
			add("disabled", b.Disabled, v.Disabled)
			add("expires_at", b.ExpiresAt, v.ExpiresAt)
			add("force_resolve", b.ForceResolve, v.ForceResolve)
			add("owner", b.Owner, v.Owner)
			add("project", b.Project, v.Project)
			add("remark", b.Remark, v.Remark)
		}
		rows = append(rows, row)
	}
	return rows
}
