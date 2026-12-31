// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/audit"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type auditRecovery struct {
	Mode, ID, Actor, Event, Hash, Token string
	Expected                            uint64
	Before                              bool
	Indices                             []int
	At                                  int64
}

// 只从保留的事件读取历史值。逐项调用各模块已有的校验和联动计划，最终只提交一笔命令。
func (b *Backend) auditRestore(w http.ResponseWriter, r *http.Request) {
	var q auditRecovery
	fail := func(e error) { platform.Error(w, 409, e) }
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if q.Actor == "" || q.ID == "" || len(q.ID) > 128 || len(q.Event) > 128 || len(q.Hash) != 64 || len(q.Indices) == 0 || len(q.Indices) > 200 || !slices.Contains([]string{"preview", "apply", "result"}, q.Mode) {
		fail(errors.New("恢复请求参数或选择范围无效"))
		return
	}
	if b.auditBusy.Add(1) > 4 {
		b.auditBusy.Add(-1)
		platform.Error(w, 429, errors.New("审计操作繁忙"))
		return
	}
	defer b.auditBusy.Add(-1)
	now := time.Now().Unix()
	if q.Mode == "preview" {
		q.At = now
	}
	token, mode := q.Token, q.Mode
	q.Token = ""
	q.Mode = ""
	fingerprint := model.Hash(q)
	if mode != "preview" && b.recordResult(w, q.ID, q.Actor, fingerprint, mode == "result") {
		return
	}
	old := b.Store.State.Load()
	if old.Revision != q.Expected || q.At > now || now-q.At > 120 {
		fail(errors.New("版本变化或预览已过期，请重新核对"))
		return
	}
	ev, changes, currentBranch, err := b.Store.AuditDetail(r.Context(), q.Event, q.Hash)
	if err != nil {
		fail(err)
		return
	}
	if !currentBranch || ev.Revision == 0 || ev.Result != "success" {
		fail(errors.New("仅可恢复当前分支已核实的业务变更"))
		return
	}
	next := commonCandidate(*old)
	var warnings []string
	seen := map[string]bool{}
	for _, i := range q.Indices {
		if r.Context().Err() != nil {
			return
		}
		if i < 0 || i >= len(changes) {
			fail(errors.New("请选择有效变更项"))
			return
		}
		c := changes[i]
		raw := c.After
		if q.Before {
			raw = c.Before
		}
		if !audit.Present(raw) {
			fail(errors.New("该侧没有历史值，不能通过恢复删除配置"))
			return
		}
		id, label := c.Identity()
		if seen[c.Kind+"/"+id] {
			fail(errors.New("同一对象不能重复选择"))
			return
		}
		seen[c.Kind+"/"+id] = true
		var notes []string
		next, notes, err = b.auditChange(next, c.Kind, id, raw, q)
		if err != nil {
			fail(fmt.Errorf("%s：%w", label, err))
			return
		}
		warnings = append(warnings, notes...)
	}
	if err = model.Normalize(&next); err != nil {
		fail(err)
		return
	}
	if err = validateZoneDelta(*old, next, now); err != nil {
		fail(err)
		return
	}
	delta := model.Diff(*old, next)
	if len(delta) == 0 {
		fail(errors.New("当前配置已与所选历史值一致"))
		return
	}
	category := audit.Category(changes[q.Indices[0]].Kind)
	for _, index := range q.Indices {
		if audit.Category(changes[index].Kind) != category {
			category = "business"
			break
		}
	}
	cmd := store.Command{RecoveryKind: category, ID: q.ID, Actor: q.Actor, Expected: q.Expected, State: next, Time: now, TrackRecordHistory: true, RecordFingerprint: fingerprint, Related: q.Event, HighRisk: true}
	if err = b.Store.CheckCapacity(cmd); err != nil {
		fail(err)
		return
	}
	proof := hmac.New(sha256.New, []byte(b.Config.InternalPassword))
	proof.Write([]byte(model.Hash([]any{"audit/1", b.Config.ClusterID, b.Config.Name, fingerprint, old, delta, warnings})))
	verified := hex.EncodeToString(proof.Sum(nil))
	if mode == "preview" {
		if len(delta) > 2000 {
			fail(errors.New("关联变更超过 2000 项，请缩小范围"))
			return
		}
		libraryResponse(w, map[string]any{"token": verified, "at": q.At, "changes": delta, "warnings": warnings, "dns_changed": model.DNSChanged(*old, next, false), "fingerprint": fingerprint})
		return
	}
	if !hmac.Equal([]byte(token), []byte(verified)) {
		fail(errors.New("预览与本次恢复不一致，请重新预览"))
		return
	}
	b.commitState(w, r, cmd)
}

func (b *Backend) auditChange(s model.State, kind, id string, raw []byte, q auditRecovery) (model.State, []string, error) {
	now := q.At
	bad := func(e error) (model.State, []string, error) { return s, nil, e }
	invalid := errors.New("历史对象标识不一致或不支持此项恢复")
	switch kind {
	case "record":
		var v model.Record
		if json.Unmarshal(raw, &v) != nil || v.ID != id {
			return bad(invalid)
		}
		if v.ExpiresAt > 0 && v.ExpiresAt <= time.Now().Unix() && !v.Disabled {
			return bad(errors.New("记录已到期，请先在业务页面核对有效期"))
		}
		if !slices.ContainsFunc(s.Records, func(x model.Record) bool { return x.ID == id }) {
			next, p, e := recordPlan(s, recordRequest{Action: "recover", IDs: []string{id}, Actor: q.Actor, ID: q.ID}, now)
			if e != nil {
				return bad(e)
			}
			if !slices.ContainsFunc(next.Records, func(x model.Record) bool { return x == v }) {
				return bad(errors.New("回收站值与历史值不同，请先单独恢复已删除记录"))
			}
			return next, p.Warnings, nil
		}
		next, p, e := recordPlan(s, recordRequest{Action: "restore", Record: v, Actor: q.Actor, ID: q.ID}, now)
		return next, p.Warnings, e
	case "common_record":
		var v model.CommonRecord
		if json.Unmarshal(raw, &v) != nil || v.ID != id {
			return bad(invalid)
		}
		req := commonRequest{Action: "restore", Actor: q.Actor, ID: q.ID, Record: v}
		if !slices.ContainsFunc(s.CommonRecords, func(x model.CommonRecord) bool { return x.ID == id }) {
			req.Action = "recycle_restore"
			req.IDs = []string{id}
		}
		next, p, e := commonPlan(s, req, now)
		if e != nil {
			return bad(e)
		}
		if p.Blocked {
			return bad(errors.New("存在关联冲突，请在常用记录中核对"))
		}
		if req.Action == "recycle_restore" && !slices.ContainsFunc(next.CommonRecords, func(x model.CommonRecord) bool { return x == v }) {
			return bad(invalid)
		}
		return next, p.Warnings, nil
	case "block":
		var v model.Block
		if json.Unmarshal(raw, &v) != nil || v.ID != id {
			return bad(invalid)
		}
		req := blockCommand{Action: "restore", Actor: q.Actor, ID: q.ID, Rule: v}
		if !slices.ContainsFunc(s.Blocks, func(x model.Block) bool { return x.ID == id }) {
			req.Action = "undelete"
			req.IDs = []string{id}
		}
		next, p, e := blockPlan(s, req, now)
		if e != nil {
			return bad(e)
		}
		if p.Blocked {
			return bad(errors.New("无法恢复屏蔽规则 · " + strings.Join(p.Warnings, "、")))
		}
		if req.Action == "undelete" && !slices.ContainsFunc(next.Blocks, func(x model.Block) bool {
			x.Generation = v.Generation
			x.UpdatedAt = v.UpdatedAt
			return x == v
		}) {
			return bad(invalid)
		}
		report := b.enrichBlockPreview(&s, &next, p, now)
		if report.ImpactTotal > 0 {
			p.Warnings = append(p.Warnings, fmt.Sprintf("影响 %d 条内网记录", report.ImpactTotal))
		}
		return next, p.Warnings, nil
	case "zone":
		var v model.Zone
		if json.Unmarshal(raw, &v) != nil || v.ID != id {
			return bad(invalid)
		}
		next, changes, e := zonePlan(s, zoneRequest{Action: "restore", Target: id, ID: q.ID, Actor: q.Actor, Zones: []model.Zone{v}}, now)
		if e != nil {
			return bad(e)
		}
		impact := zoneImpact(s, next, changes, now)
		return next, []string{fmt.Sprintf("区域影响 %d 项关联", len(impact))}, nil
	case "view":
		var v model.ViewSnapshot
		if json.Unmarshal(raw, &v) != nil || v.ID != id {
			return bad(invalid)
		}
		next, p, e := viewPlan(s, viewRequest{Action: "restore", Target: id, ID: q.ID, Actor: q.Actor, Views: []model.ViewSnapshot{v}}, now)
		return next, p.Warnings, e
	case "policy", "source_rule", "source_default":
		var v model.Policy
		if json.Unmarshal(raw, &v) != nil || v.ID != id {
			return bad(invalid)
		}
		req := policyRequest{Kind: "domain", Action: "restore", Target: id, ID: q.ID, Actor: q.Actor, Rules: []model.Policy{v}}
		if kind != "policy" {
			req.Kind = "source"
		}
		if kind == "source_default" {
			req.Action = "source_default"
			req.Default = v.Action
			req.Rules = nil
		}
		next, p, e := policyPlan(s, req, now)
		return next, p.Warnings, e
	case "group", "forward", "bootstrap_dns":
		cfg := routingPart(s)
		cfg.RoutingIDs()
		found := false
		if kind == "group" {
			for j, g := range cfg.Groups {
				if g.ID == id {
					var v model.Group
					if json.Unmarshal(raw, &v) != nil || v.ID != id {
						return bad(invalid)
					}
					cfg.Groups[j] = v
					found = true
				}
			}
		}
		if kind == "forward" {
			for j, f := range cfg.Forwards {
				if f.ID == id {
					var v model.Forward
					if json.Unmarshal(raw, &v) != nil || v.ID != id {
						return bad(invalid)
					}
					cfg.Forwards[j] = v
					found = true
				}
			}
		}
		if kind == "bootstrap_dns" {
			found = json.Unmarshal(raw, &cfg.BootstrapDNS) == nil
		}
		if !found {
			return bad(invalid)
		}
		next, _, warnings, e := routingPlan(s, routingRequest{ID: q.ID, Actor: q.Actor, Config: &routingConfig{Groups: cfg.Groups, Forwards: append([]model.Forward{}, cfg.Forwards...), Bootstrap: cfg.BootstrapDNS}}, now, b.Config.DNSListen)
		return next, warnings, e
	}
	return bad(invalid)
}
