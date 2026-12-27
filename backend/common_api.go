// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"net/http"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type commonRequest struct {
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
		snapshot := b.Store.State.Load()
		if q.Mode != "" && q.Expected != snapshot.Revision {
			platform.Error(w, 409, store.ErrConflict)
			return
		}
		data, err := b.queryLibrary(r.Context(), snapshot, q)
		if err != nil {
			platform.Error(w, 400, err)
			return
		}
		platform.JSON(w, 200, data)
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
	next, preview, err := commonPlan(*old, q, time.Now().Unix())
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	if r.URL.Path == "/api/common_records/preview" {
		platform.JSON(w, 200, preview)
		return
	}
	if preview.Blocked || preview.Changed == 0 || q.Token == "" || q.Token != preview.Token {
		platform.Error(w, 409, errors.New("常用记录或关联范围发生变化，请重新预览"))
		return
	}
	if r.Context().Err() != nil {
		return
	}
	b.commitState(w, r, store.Command{ID: q.ID, Actor: q.Actor, Expected: q.Expected, State: next, CommonAction: q.Action, CommonTarget: q.Target})
}
