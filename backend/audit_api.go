// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hmengine-dns/backend/internal/audit"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

func relatedEvent(action, id string) string {
	if (action == "restore" || action == "source_default") && len(id) <= 128 {
		return id
	}
	return ""
}

func (b *Backend) auditQuery(w http.ResponseWriter, r *http.Request) {
	if b.auditBusy.Add(1) > 4 {
		b.auditBusy.Add(-1)
		platform.Error(w, 429, errors.New("审计查询繁忙"))
		return
	}
	defer b.auditBusy.Add(-1)
	var q audit.Query
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	var response any
	var err error
	switch q.Mode {
	case "list":
		response, err = b.Store.AuditRows(ctx, q)
	case "export":
		response, err = b.Store.AuditExport(ctx, q.Keys)
	case "info":
		var report map[string]any
		report, err = b.Store.AuditInfo(ctx)
		if err == nil {
			report["retention_hours"] = b.Config.AuditRetention.Hours()
			response = report
		}
	case "detail":
		ev, changes, currentBranch, e := b.Store.AuditDetail(ctx, q.ID, q.Hash)
		if e != nil {
			err = e
			break
		}

		st := b.Store.State.Load()
		v := audit.Detail{Page: max(q.Page, 1), Revision: st.Revision, Note: ev.Detail, Result: ev.Result}
		if ev.Revision > 0 && !currentBranch {
			v.Note = "当前分支无法确认该审计依据，仅供查看和导出。" + v.Note
		}
		size := min(max(q.Size, 1), 200)
		if v.Page > 1000000 {
			err = errors.New("无效页码")
			break
		}
		needle := strings.ToLower(strings.TrimSpace(q.Search))
		current := currentObjects(*st)
		for i, c := range changes {
			if q.Kind != "" && q.Kind != c.Kind || q.Change != "" && q.Change != c.Operation() {
				continue
			}
			id, label := c.Identity()
			if needle != "" && !strings.Contains(strings.ToLower(label+" "+id+" "+string(c.Before)+" "+string(c.After)), needle) {
				continue
			}
			v.Total++
			if v.Total <= (v.Page-1)*size || len(v.Changes) >= size {
				continue
			}
			key := c.Kind + "/" + id
			cur, exists := current[key]
			delta := audit.Delta{Index: i, Change: c, Object: label, Target: id, Op: c.Operation()}
			if exists {
				delta.Current, _ = json.Marshal(cur)
			}
			switch c.Kind {
			case "record", "common_record", "block", "group", "forward", "zone", "view", "policy", "source_rule", "source_default", "bootstrap_dns":
				eligible := currentBranch && (exists || c.Kind == "zone" || c.Kind == "view" || current["bin/"+key] != nil)
				delta.CanBefore = eligible && audit.Present(c.Before)
				delta.CanAfter = eligible && audit.Present(c.After)
			}
			v.Changes = append(v.Changes, delta)
		}
		response = v
	default:
		err = errors.New("未知审计查询")
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	if q.Packed && q.Mode == "list" {
		var data bytes.Buffer
		z, _ := gzip.NewWriterLevel(&data, gzip.BestSpeed)
		if e := json.NewEncoder(z).Encode(response); e != nil {
			platform.Error(w, 500, e)
			return
		}
		if e := z.Close(); e != nil {
			platform.Error(w, 500, e)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(data.Bytes())
		return
	}
	libraryResponse(w, response)
}

// 返回单项的当前配置。已删除对象只在可核对原始标识的回收站内允许恢复。
func currentObjects(s model.State) map[string]any {
	out := make(map[string]any)
	for i := range s.Records {
		v := &s.Records[i]
		out["record/"+v.ID] = v
	}
	for i := range s.CommonRecords {
		v := &s.CommonRecords[i]
		out["common_record/"+v.ID] = v
	}
	for i := range s.Blocks {
		v := &s.Blocks[i]
		out["block/"+v.ID] = v
	}
	for _, v := range s.RecycleBin {
		out["bin/record/"+v.Record.ID] = true
	}
	for _, v := range s.CommonRecycleBin {
		out["bin/common_record/"+v.Record.ID] = true
	}
	for _, v := range s.BlockRecycleBin {
		out["bin/block/"+v.Rule.ID] = true
	}
	for _, v := range model.ViewSnapshots(s.Views) {
		out["view/"+v.ID] = v
	}
	for _, v := range model.ZoneIDs(s.Zones) {
		out["zone/"+v.ID] = v
	}
	for _, v := range s.Sources() {
		out["source_rule/"+v.ID] = v
	}
	for _, v := range model.AccessIDs(s.Policies) {
		out["policy/"+v.ID] = v
	}
	out["source_default/source-default"] = model.Policy{ID: "source-default", Action: s.SourceAction()}
	s.RoutingIDs()
	for _, v := range s.Groups {
		out["group/"+v.ID] = v
	}
	for _, v := range s.Forwards {
		out["forward/"+v.ID] = v
	}
	out["bootstrap_dns/"] = s.EffectiveBootstrap()
	return out
}
