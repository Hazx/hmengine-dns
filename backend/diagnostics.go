// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"net/http"

	"hmengine-dns/backend/internal/diagnostic"
	"hmengine-dns/backend/internal/platform"
)

func (b *Backend) diagnosticViews(w http.ResponseWriter, r *http.Request) {
	state := b.Engine.State()
	sample := sampleSources(viewSegments(state, state))
	views := []map[string]string{{"name": ""}}
	for _, v := range state.Views {
		if !v.Disabled {
			views = append(views, map[string]string{"name": v.Name, "sample": sample[v.Name]})
		}
	}
	platform.JSON(w, 200, map[string]any{"views": views})
}

func (b *Backend) diagnostics(w http.ResponseWriter, r *http.Request) {
	var req diagnostic.Request
	if e := platform.Decode(w, r, &req); e != nil {
		platform.Error(w, 400, e)
		return
	}
	if req.Mode == "query" && (b.paused.Load() || !b.Store.Healthy.Load()) {
		platform.Error(w, 503, errors.New("解析服务暂停或存储异常"))
		return
	}
	if b.diagnosticBusy.Add(1) > 3 {
		b.diagnosticBusy.Add(-1)
		platform.Error(w, 429, errors.New("节点诊断并发已达上限"))
		return
	}
	defer b.diagnosticBusy.Add(-1)
	rows, err := b.Engine.Diagnostics(r.Context(), req, platform.IP(r.RemoteAddr))
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	platform.JSON(w, 200, rows)
}
