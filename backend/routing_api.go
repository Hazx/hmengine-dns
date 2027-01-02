// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type routingRequest struct {
	Event                                string `json:"event,omitempty"`
	ID, Actor, Token, Fingerprint        string
	Mode, Kind, Target                   string
	Expected                             uint64
	Page                                 int
	Config                               *routingConfig
	Name, Type, Source                   string
	Minutes                              int
	Detail                               bool
	Endpoint, Group, Tier, Address, Host string
}

func (b *Backend) routingAPI(w http.ResponseWriter, r *http.Request) {
	var q routingRequest
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/routing/")
	switch op {
	case "stats":
		if q.Minutes == 0 {
			q.Minutes = 1440
		}
		if !slices.Contains([]int{15, 30, 60, 180, 360, 720, 1440}, q.Minutes) || q.Detail && len(q.Endpoint) != 64 {
			platform.Error(w, 400, errors.New("统计范围或上游标识无效"))
			return
		}
		libraryResponse(w, b.Engine.RoutingStats(q.Minutes, q.Detail, q.Endpoint))
		return
	case "refresh", "test":
		b.routingManual(w, r, op, q)
		return
	case "query":
		if q.Mode == "result" {
			b.recordResult(w, q.ID, q.Actor, q.Fingerprint, true)
			return
		}
	case "apply", "preview":
		if q.ID == "" || len(q.ID) > 128 || q.Actor == "" || q.Mode != "" {
			platform.Error(w, 400, errors.New("操作标识、操作者或写入参数无效"))
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	token := q.Token
	q.Token = ""
	fingerprint := model.Hash([]any{"routing/1", q})
	if op == "apply" && b.recordResult(w, q.ID, q.Actor, fingerprint, false) {
		return
	}
	old := b.Store.State.Load()
	if op == "query" && q.Mode == "" {
		s := routingPart(*old)
		warnings := routingLegacy(s)
		s.RoutingIDs()
		if s.Forwards == nil {
			s.Forwards = []model.Forward{}
		}
		libraryResponse(w, map[string]any{"revision": old.Revision, "dns_revision": old.DNSRevision, "groups": s.Groups, "forwards": s.Forwards, "views": old.Views, "bootstrap_dns": s.BootstrapDNS, "query_timeout_ms": b.Engine.Timeout.Milliseconds(), "legacy_warnings": warnings})
		return
	}
	if old.Revision != q.Expected {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	if op == "query" {
		switch q.Mode {
		case "deleted", "restored":
			if q.Kind != "group" && q.Kind != "forward" {
				platform.Error(w, 400, errors.New("无效的上游配置类型"))
				return
			}
			b.deletedList(w, r, *old, q.Kind, q.Page, q.Mode == "restored")
		case "history":
			if q.Kind != "forward" && q.Kind != "group" && q.Kind != "bootstrap_dns" {
				platform.Error(w, 400, errors.New("不支持的历史类型"))
				return
			}
			items, err := b.Store.RoutingHistory(r.Context(), q.Kind, q.Target, q.Page)
			if err != nil {
				platform.Error(w, 400, err)
				return
			}
			libraryResponse(w, map[string]any{"items": items[:min(len(items), 25)], "more": len(items) > 25})
		case "match":
			view := *old
			if q.Config != nil {
				next, _, _, err := routingPlan(*old, q, time.Now().Unix(), b.Config.DNSListen)
				if err != nil {
					platform.Error(w, 400, err)
					return
				}
				view = next
			}
			result, err := b.Engine.RoutingMatch(view, q.Name, q.Type, q.Source)
			if err != nil {
				platform.Error(w, 400, err)
				return
			}
			libraryResponse(w, result)
		default:
			platform.Error(w, 400, errors.New("未知的转发查询方式"))
		}
		return
	}
	if q.Event != "" {
		if err := b.deletedRouting(r.Context(), *old, &q); err != nil {
			platform.Error(w, 400, err)
			return
		}
	}
	now := time.Now().Unix()
	next, changes, warnings, err := routingPlan(*old, q, now, b.Config.DNSListen)
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	// 绑定操作者、操作 ID、基线与全部输入。提交时间由后端记录，不影响预览令牌。
	verified := model.Hash([]any{b.Config.ClusterID, fingerprint, model.Hash(*old), warnings})
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Time: now, Expected: q.Expected, State: next, RecordFingerprint: fingerprint, TrackRecordHistory: true, Routing: true, Related: q.Event, HighRisk: q.Event != ""}
	if op == "preview" {
		if len(changes) > 0 {
			if err = b.Store.CheckCapacity(cmd); err != nil {
				status := 400
				if errors.Is(err, store.ErrConflict) {
					status = 409
				}
				platform.Error(w, status, err)
				return
			}
		}
		libraryResponse(w, map[string]any{"token": verified, "fingerprint": fingerprint, "changes": changes, "warnings": warnings,
			"dns_changed": model.DNSHash(routingPart(*old)) != model.DNSHash(routingPart(next))})
		return
	}
	if len(changes) == 0 || token != verified {
		platform.Error(w, 409, errors.New("无有效变更或预览失效，请重新预览"))
		return
	}
	// Normalize 和存储层可更新部分切片，在进入写入流程前与当前解析快照分离。
	cmd.State = commonCandidate(next)
	b.commitState(w, r, cmd)
}

// 手动请求只允许已有目标。独立限流和并发控制，不占用正常上游并发额度。
func (b *Backend) routingManual(w http.ResponseWriter, r *http.Request, op string, q routingRequest) {
	if q.Actor == "" || q.ID == "" || len(q.ID) > 128 || len(q.Name) > 255 || len(q.Host) > 255 || len(q.Type) > 16 {
		platform.Error(w, 400, errors.New("手动诊断参数无效"))
		return
	}
	b.routingMu.Lock()
	if b.routingBusy >= 3 || time.Now().Before(b.routingNext) {
		b.routingMu.Unlock()
		platform.Error(w, 429, errors.New("手动操作过于频繁，请稍后重试"))
		return
	}
	b.routingBusy++
	b.routingNext = time.Now().Add(300 * time.Millisecond)
	b.routingMu.Unlock()
	defer func() { b.routingMu.Lock(); b.routingBusy--; b.routingMu.Unlock() }()
	event := store.Event{ID: "manual-" + model.Hash([]string{q.Actor, q.ID}), Actor: q.Actor, Action: "routing." + op, Fingerprint: model.Hash(q), Time: time.Now().Unix(), Result: "requested"}
	if prev, e := b.Store.GetEvent(event.ID); e != nil || prev != nil {
		platform.Error(w, 409, errors.New("操作标识已使用或审计存储不可用"))
		return
	}
	if err := b.Store.LocalEvent(event); err != nil {
		platform.Error(w, 409, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), min(10*time.Second, max(b.Engine.Timeout, 3*time.Second)))
	defer cancel()
	var out any
	var err error
	if op == "test" {
		out, err = b.Engine.RoutingTest(ctx, q.Group, q.Tier, q.Address, q.Name, q.Type)
	} else {
		err = b.Engine.RefreshRoutingHost(ctx, q.Host)
		out = map[string]bool{"ok": err == nil}
	}
	event.Result = "success"
	if report, ok := out.(interface{ Successful() bool }); ok && !report.Successful() {
		event.Result = "upstream_failed"
	}
	if err != nil {
		event.Result = "failed"
	}
	if e := b.Store.FinishEvent(event); e != nil {
		platform.Error(w, 503, fmt.Errorf("操作已执行，审计结果写入失败：%w", e))
		return
	}
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	libraryResponse(w, out)
}
