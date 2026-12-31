// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type commonRequest struct {
	PTRMode                  string `json:"ptr_mode,omitempty"`
	Type, From, To           string
	Subnet, All              bool
	DisableExpired           []string `json:"disable_expired,omitempty"`
	RetentionDays            int      `json:"retention_days,omitempty"`
	ID, Actor, Action, Token string
	Source, Target, Text     string
	Event                    string
	Before                   bool
	Expected                 uint64
	IDs                      []string
	Record                   model.CommonRecord
	Import                   *model.CommonImport
}

func (b *Backend) commonAPI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/common_records/query" {
		var q libraryQuery
		if err := platform.Decode(w, r, &q); err != nil {
			platform.Error(w, 400, err)
			return
		}
		if q.Mode == "result" {
			if q.ID == "" || q.Actor == "" || len(q.Fingerprint) != 64 {
				platform.Error(w, 400, errors.New("缺少操作标识、操作者或变更摘要"))
				return
			}
			b.recordResult(w, q.ID, q.Actor, q.Fingerprint, true)
			return
		}
		snapshot := b.Store.State.Load()
		if (q.Mode != "" || q.SameValue != "") && !(q.Mode == "detail" && q.Latest) && q.Expected != snapshot.Revision {
			platform.Error(w, 409, store.ErrConflict)
			return
		}
		data, err := b.queryLibrary(r.Context(), snapshot, q)
		if err != nil {
			platform.Error(w, 400, err)
			return
		}
		libraryResponse(w, data)
		return
	}
	var q commonRequest
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if q.ID == "" || len(q.ID) > 128 || q.Actor == "" {
		platform.Error(w, 400, errors.New("缺少操作标识或操作员"))
		return
	}
	// 先查提交回执，再检查版本。历史恢复按原请求计算摘要，不能使用展开后的状态。
	unsigned := q
	unsigned.Token = ""
	fingerprint := model.Hash([]any{"common/1", unsigned})
	previewing := r.URL.Path == "/api/common_records/preview"
	if !previewing && b.recordResult(w, q.ID, q.Actor, fingerprint, false) {
		return
	}
	old := b.Store.State.Load()
	if q.Expected != old.Revision {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	if q.Action == "restore" {
		v, err := b.Store.HistoricalCommon(r.Context(), q.Event, q.Record.ID, q.Before)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		q.Record = v
	}
	now := time.Now().Unix()
	next, preview, err := commonPlan(*old, q, now)
	if err != nil && !(previewing && preview.Blocked) {
		platform.Error(w, 400, err)
		return
	}
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Expected: q.Expected, State: next, Related: relatedEvent(q.Action, q.Event), CommonAction: q.Action, CommonTarget: q.Target, RecordFingerprint: fingerprint, Time: now, TrackRecordHistory: true}
	if previewing {
		if !preview.Blocked && preview.Changed > 0 {
			if err := b.Store.CheckCapacity(cmd); err != nil {
				status := 400
				if errors.Is(err, store.ErrConflict) {
					status = 409
				}
				platform.Error(w, status, err)
				return
			}
		}
		preview.Fingerprint = fingerprint
		libraryResponse(w, preview)
		return
	}
	if preview.Blocked || preview.Changed == 0 || q.Token == "" || q.Token != preview.Token {
		platform.Error(w, 409, errors.New("常用记录或关联范围发生变化，请重新预览"))
		return
	}
	if r.Context().Err() != nil {
		return
	}
	b.commitState(w, r, cmd)
}

// 与控制器代理的响应上限保持一致，避免截断后误读为部分预览。
func libraryResponse(w http.ResponseWriter, value any) {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 16<<20 {
		platform.Error(w, http.StatusRequestEntityTooLarge, errors.New("本次常用记录明细超过 16MB，请缩小查询范围或分批处理"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}
