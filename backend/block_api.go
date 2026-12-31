// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
	"net/http"
	"time"
)

func blockReply(w http.ResponseWriter, v any) {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > 16<<20 {
		platform.Error(w, 413, errors.New("屏蔽规则明细超过 16MB，请缩小范围后重试"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}
func (b *Backend) blockAPI(w http.ResponseWriter, r *http.Request) {
	old := b.Store.State.Load()
	now := time.Now().Unix()
	switch r.URL.Path {
	case "/api/blocks/match":
		var q blockCheck
		if err := platform.Decode(w, r, &q); err != nil {
			platform.Error(w, 400, err)
			return
		}
		if q.Expected != 0 && q.Expected != old.Revision {
			platform.Error(w, 409, store.ErrConflict)
			return
		}
		data, err := matchBlocks(old, q, now)
		if err != nil {
			platform.Error(w, 400, err)
			return
		}
		blockReply(w, data)
		return
	case "/api/blocks/query", "/api/blocks/stats":
		var q blockQuery
		if err := platform.Decode(w, r, &q); err != nil {
			platform.Error(w, 400, err)
			return
		}
		if r.URL.Path == "/api/blocks/stats" {
			q.Mode = "stats"
		}
		if q.Mode == "result" {
			if q.ID == "" || q.Actor == "" || len(q.Fingerprint) != 64 {
				platform.Error(w, 400, errors.New("缺少操作标识、操作者或变更摘要"))
				return
			}
			b.recordResult(w, q.ID, q.Actor, q.Fingerprint, true)
			return
		}
		if q.Mode != "" && q.Mode != "stats" && q.Expected != old.Revision && !(q.Mode == "detail" && q.Latest) {
			platform.Error(w, 409, store.ErrConflict)
			return
		}
		data, err := b.queryBlocks(r.Context(), old, q, now)
		if err != nil {
			platform.Error(w, 400, err)
			return
		}
		blockReply(w, data)
		return
	}
	var q blockCommand
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if q.ID == "" || len(q.ID) > 128 || q.Actor == "" {
		platform.Error(w, 400, errors.New("缺少操作标识或操作员"))
		return
	}
	unsigned := q
	unsigned.Token = ""
	fingerprint := model.Hash([]any{"blocks/1", unsigned})
	previewing := r.URL.Path == "/api/blocks/preview"
	if !previewing && b.recordResult(w, q.ID, q.Actor, fingerprint, false) {
		return
	}
	if q.Expected != old.Revision {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	if q.Action == "restore" {
		v, err := b.Store.HistoricalBlock(r.Context(), q.Event, q.Rule.ID, q.Before)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		q.Rule = v
	}
	next, preview, err := blockPlan(*old, q, now)
	if err != nil && !(previewing && preview.Blocked) {
		platform.Error(w, 400, err)
		return
	}
	report := b.enrichBlockPreview(old, &next, preview, now)
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Expected: q.Expected, State: next, HighRisk: report.HighRisk, Related: relatedEvent(q.Action, q.Event), BlockAction: q.Action, BlockImpact: report.ImpactTotal, RecordFingerprint: fingerprint, Time: now, TrackRecordHistory: true}
	if previewing {
		if !report.Blocked && report.Changed > 0 {
			if err := b.Store.CheckCapacity(cmd); err != nil {
				code := 400
				if errors.Is(err, store.ErrConflict) {
					code = 409
				}
				platform.Error(w, code, err)
				return
			}
		}
		report.Fingerprint = fingerprint
		blockReply(w, report)
		return
	}
	if report.Blocked || report.Changed == 0 || q.Token == "" || q.Token != report.Token {
		platform.Error(w, 409, errors.New("屏蔽规则或影响范围已变化，请重新预览"))
		return
	}
	if r.Context().Err() == nil {
		b.commitState(w, r, cmd)
	}
}

type blockReport struct {
	blockPreview
	Impact        []blockImpact   `json:"impact"`
	ImpactTotal   int             `json:"impact_total"`
	Coverage      []blockRelation `json:"coverage"`
	CoverageTotal int             `json:"coverage_total"`
	Normalized    []model.Block   `json:"normalized"`
}

func (b *Backend) enrichBlockPreview(old, next *model.State, p blockPreview, now int64) blockReport {
	r := blockReport{blockPreview: p, Impact: []blockImpact{}, Coverage: []blockRelation{}, Normalized: []model.Block{}}
	if p.Blocked || len(p.Changes) == 0 {
		return r
	}
	a := b.blockSnapshot(old, now)
	updated := analyzeBlocks(next, now)
	changed := map[string]bool{}
	seen := map[[2]string]bool{}
	for _, change := range p.Changes {
		if change.After != nil && len(r.Normalized) < 25 {
			r.Normalized = append(r.Normalized, *change.After)
		}
		if change.Before != nil && change.After != nil {
			x, y := change.Before, change.After
			if x.Name == y.Name && x.View == y.View && x.Disabled == y.Disabled && x.ExpiresAt == y.ExpiresAt && blockAction(x.Action) == blockAction(y.Action) {
				continue
			}
		}
		changed[change.ID] = true
		scan := updated
		if change.After == nil || !change.After.Active(now) {
			scan = a
		}
		if rule := scan.byID[change.ID]; rule != nil {
			if warnings := riskWarnings(old, *rule); len(warnings) > 0 {
				r.HighRisk = true
				if len(r.Warnings) < 30 {
					r.Warnings = append(r.Warnings, warnings...)
				}
			}
			if scan.coverage[change.ID] == "orphan" && len(r.Warnings) < 30 {
				r.Warnings = append(r.Warnings, rule.Name+" 没有更宽的有效屏蔽规则，例外当前不改变结果")
			}
		}
		for _, v := range scan.relations[change.ID] {
			if seen[[2]string{v.ID, change.ID}] {
				continue
			}
			seen[[2]string{change.ID, v.ID}] = true
			r.CoverageTotal++
			if len(r.Coverage) < 500 {
				r.Coverage = append(r.Coverage, v)
			}
		}
	}
	if len(changed) > 0 {
		blockImpacts(old, a, updated, changed, "", now, func(item blockImpact) {
			r.ImpactTotal++
			if len(r.Impact) < 500 {
				r.Impact = append(r.Impact, item)
			}
			if item.Change == "added" || item.Change == "released" {
				r.HighRisk = true
			}
		})
	}
	r.Token = model.Hash([]any{p.Token, r.ImpactTotal, r.Impact, r.CoverageTotal, r.Coverage, r.HighRisk})
	return r
}

func hasManagedBlocks(rows []model.Block) bool {
	for _, r := range rows {
		if r != (model.Block{ID: r.ID, Name: r.Name, Remark: r.Remark, View: r.View, Disabled: r.Disabled, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, CreatedBy: r.CreatedBy}) {
			return true
		}
	}
	return false
}
