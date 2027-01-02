// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

func (b *Backend) policiesAPI(w http.ResponseWriter, r *http.Request) {
	var q policyRequest
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/policies/")
	old := b.Store.State.Load()
	if op == "query" && q.Mode == "" {
		libraryResponse(w, policyList(*old))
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
	fingerprint := model.Hash([]any{"policies/1", b.Config.ClusterID, q})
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
		case "deleted", "restored":
			b.deletedList(w, r, *old, policyHistoryKind(q.Kind), q.Page, q.Mode == "restored")
			return
		case "history":
			rows, e := b.Store.PolicyHistory(r.Context(), q.Target, q.Page)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, map[string]any{"items": rows[:min(25, len(rows))], "more": len(rows) > 25})
		case "export":
			selected := recordSelection(q.IDs)
			var out []model.Policy
			rows := model.AccessIDs(old.Policies)
			if q.Kind == "source" {
				rows = old.Sources()
			}
			for _, r := range rows {
				if len(q.IDs) != 0 && !selected[r.ID] {
					continue
				}
				delete(selected, r.ID)
				r.ID = ""
				r.CreatedBy = ""
				r.CreatedAt = 0
				r.UpdatedAt = 0
				r.Generation = 0
				r.Legacy = false
				out = append(out, r)
			}
			if len(selected) != 0 {
				fail(errors.New("导出范围已变化"))
				return
			}
			libraryResponse(w, map[string]any{"format": "hmengine-dns-policies/1", "kind": q.Kind, "rules": out, "default": old.SourceAction()})
		case "detail":
			for _, r := range append(old.Sources(), model.AccessIDs(old.Policies)...) {
				if r.ID == q.Target {
					libraryResponse(w, map[string]any{"links": policyLinks(*old, r, 500)})
					return
				}
			}
			fail(errors.New("策略不存在"))
		default:
			fail(errors.New("无效的查询方式"))
		}
		return
	case "match", "compare", "check":
		s := *old
		if q.Draft != nil {
			d := *q.Draft
			d.Actor = q.Actor
			d.ID = "preview"
			if d.Action == "restore" {
				fail(errors.New("请选择编辑草稿"))
				return
			}
			var e error
			s, _, e = policyPlan(s, d, now)
			if e != nil {
				fail(e)
				return
			}
		}
		if op == "check" {
			libraryResponse(w, map[string]any{"issues": checkPolicies(s, now)})
			return
		}
		out, e := b.policyMatch(s, q, op == "compare", now)
		if e != nil {
			fail(e)
			return
		}
		result := map[string]any{"items": out}
		if q.Draft != nil {
			previous, e := b.policyMatch(*old, q, op == "compare", now)
			if e != nil {
				fail(e)
				return
			}
			result["previous"] = previous
		}
		libraryResponse(w, result)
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
		v, err := deletedConfig[model.Policy](b, r.Context(), *old, policyHistoryKind(q.Kind), q.Event, q.Target)
		if err != nil {
			fail(err)
			return
		}
		q.Action = "restore"
		q.Rules = []model.Policy{v}
	} else if q.Action == "restore" {
		v, e := b.Store.HistoricalPolicy(r.Context(), q.Event, q.Target, q.Before)
		if e != nil {
			fail(e)
			return
		}
		if v.ID == "source-default" {
			q.Action = "source_default"
			q.Kind = "source"
			q.Default = v.Action
		} else {
			q.Rules = []model.Policy{v}
		}
	}
	next, p, e := policyPlan(*old, q, now)
	if e != nil {
		fail(e)
		return
	}
	p.Fingerprint = fingerprint
	p.Token = model.Hash([]any{fingerprint, model.Hash(*old), model.DNSHash(next), p.Warnings, p.HighRisk, p.Ranges, p.Impact})
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Expected: old.Revision, Time: now, State: next, TrackRecordHistory: true, HighRisk: p.HighRisk, Related: relatedEvent(q.Action, q.Event), PolicyAction: q.Action, RecordFingerprint: fingerprint}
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
		platform.Error(w, 409, errors.New("策略内容或影响范围已变化，请重新预览"))
		return
	}
	if r.Context().Err() == nil {
		b.commitState(w, r, cmd)
	}
}

func policyList(s model.State) any {
	views := []map[string]any{}
	groups := []map[string]any{}
	for _, v := range s.Views {
		views = append(views, map[string]any{"name": v.Name, "disabled": v.Disabled})
	}
	for _, g := range s.Groups {
		groups = append(groups, map[string]any{"name": g.Name, "disabled": g.Disabled})
	}
	ranges := map[string]policyRange{}
	for _, p := range s.Sources() {
		n, e := netip.ParsePrefix(p.CIDR)
		if e == nil {
			lo, hi := n.Masked().Addr(), endIP(n)
			ranges[p.ID] = policyRange{Start: lo.String(), End: hi.String(), Count: ipv4Count(lo, hi)}
		}
	}
	return map[string]any{"source_default": s.SourceAction(), "sources": s.Sources(), "rules": model.AccessIDs(s.Policies), "ranges": ranges, "views": views, "groups": groups, "revision": s.Revision, "dns_revision": s.DNSRevision, "version": s.AccessSnapshot().Version(), "now": time.Now().Unix()}
}
