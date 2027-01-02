// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

func (b *Backend) viewsAPI(w http.ResponseWriter, r *http.Request) {
	var q viewRequest
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/views/")
	old := b.Store.State.Load()
	if op == "query" && q.Mode == "" {
		libraryResponse(w, viewList(*old))
		return
	}
	if op == "query" && q.Mode == "result" {
		b.recordResult(w, q.ID, q.Actor, q.Fingerprint, true)
		return
	}
	if q.Draft != nil && (op != "match" && op != "compare" && op != "check" || q.Draft.Draft != nil) {
		platform.Error(w, 400, errors.New("仅支持单层匹配草稿"))
		return
	}
	token := q.Token
	q.Token = ""
	fingerprint := model.Hash([]any{"views/1", b.Config.ClusterID, q})
	if op == "apply" && b.recordResult(w, q.ID, q.Actor, fingerprint, false) {
		return
	}
	if q.Expected != old.Revision {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	now := time.Now().Unix()
	fail := func(e error) { platform.Error(w, 400, e) }
	switch op {
	case "query":
		switch q.Mode {
		case "suggest":
			order, e := suggestedViews(old.Views)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, map[string]any{"ids": order})
		case "deleted", "restored":
			b.deletedList(w, r, *old, "view", q.Page, q.Mode == "restored")
			return
		case "history":
			rows, e := b.Store.ViewHistory(r.Context(), q.Target, q.Page)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, map[string]any{"items": rows[:min(25, len(rows))], "more": len(rows) > 25})
		case "export":
			selected := recordSelection(q.IDs)
			out := []model.View{}
			for _, v := range old.Views {
				if len(q.IDs) > 0 && !selected[model.ViewKey(v)] {
					continue
				}
				delete(selected, model.ViewKey(v))
				v.ID, v.CreatedBy, v.CreatedAt, v.UpdatedAt = "", "", 0, 0
				out = append(out, v)
			}
			if len(selected) > 0 {
				fail(errors.New("导出范围已变化"))
				return
			}
			libraryResponse(w, map[string]any{"format": "hmengine-dns-views/1", "views": out})
		default:
			out, e := viewDetail(*old, q, now)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, out)
		}
		return
	case "match", "compare", "check":
		s := *old
		var preview viewPreview
		if q.Draft != nil {
			draft := *q.Draft
			if draft.Action != "save" && draft.Action != "reorder" && draft.Action != "import" {
				fail(errors.New("请选择编辑、导入或排序草稿"))
				return
			}
			draft.ID = "preview"
			draft.Actor = q.Actor
			var err error
			s, preview, err = viewPlan(s, draft, now)
			if err != nil {
				fail(err)
				return
			}
		}
		if op == "check" {
			libraryResponse(w, map[string]any{"issues": checkViews(s, now), "warnings": preview.Warnings})
			return
		}
		if op == "match" {
			out, e := b.viewMatch(s, q)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, out)
			return
		}
		names := []string{}
		if len(q.IDs) == 0 {
			names = append(names, "")
			for _, v := range s.Views {
				names = append(names, v.Name)
			}
		} else {
			wanted := recordSelection(q.IDs)
			if wanted["@default"] {
				names = append(names, "")
				delete(wanted, "@default")
			}
			for _, v := range s.Views {
				if id := model.ViewKey(v); wanted[id] {
					names = append(names, v.Name)
					delete(wanted, id)
				}
			}
			if len(wanted) != 0 {
				fail(errors.New("请重新选择对比视图"))
				return
			}
		}
		typeNames := []string{q.Type}
		if q.Type == "" || q.Type == "addresses" {
			typeNames = []string{"A", "AAAA"}
		}
		results := map[string][]any{}
		for _, typ := range typeNames {
			rows, err := b.Engine.PreviewViews(s, q.Name, typ, names)
			if err != nil {
				fail(err)
				return
			}
			results[typ] = rows
		}
		libraryResponse(w, map[string]any{"types": typeNames, "results": results})
		return
	case "preview", "apply":
	default:
		http.NotFound(w, r)
		return
	}
	if q.Actor == "" || q.ID == "" || len(q.ID) > 128 {
		fail(errors.New("缺少操作 ID 或操作者"))
		return
	}
	if q.Action == "restore_deleted" {
		v, err := deletedConfig[model.ViewSnapshot](b, r.Context(), *old, "view", q.Event, q.Target)
		if err != nil {
			fail(err)
			return
		}
		q.Action = "restore"
		q.Views = []model.ViewSnapshot{v}
	} else if q.Action == "restore" {
		v, e := b.Store.HistoricalView(r.Context(), q.Event, q.Target, q.Before)
		if e != nil {
			fail(e)
			return
		}
		q.Views = []model.ViewSnapshot{v}
	}
	next, p, e := viewPlan(*old, q, now)
	if e != nil {
		fail(e)
		return
	}
	p.Fingerprint = fingerprint
	p.Token = model.Hash([]any{fingerprint, model.Hash(*old), model.DNSHash(next), p.Warnings, p.HighRisk, p.Ranges, p.Impact})
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Expected: old.Revision, Time: now, State: next, TrackRecordHistory: true, HighRisk: p.HighRisk, Related: relatedEvent(q.Action, q.Event), ViewAction: q.Action, RecordFingerprint: fingerprint}
	if op == "preview" {
		if len(p.Changes) > 0 {
			if e = b.Store.CheckCapacity(cmd); e != nil {
				if errors.Is(e, store.ErrConflict) {
					platform.Error(w, 409, e)
				} else {
					fail(e)
				}
				return
			}
		}
		libraryResponse(w, p)
		return
	}
	if len(p.Changes) == 0 || token != p.Token {
		platform.Error(w, 409, errors.New("视图内容或影响范围已变化，请重新预览"))
		return
	}
	if r.Context().Err() == nil {
		b.commitState(w, r, cmd)
	}
}

// 当一个名称已被别的视图使用时，回收站原归属不能按显示名称复用。
func blockedViewReuse(views []model.View, view, id string) bool {
	if id == "" || view == "" {
		return false
	}
	return !slices.ContainsFunc(views, func(v model.View) bool { return v.Name == view && model.ViewKey(v) == id })
}
