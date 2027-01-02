// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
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

type zoneRequest struct {
	ID, Actor, Action, Token, Fingerprint                           string
	Mode, Target, Event, Name, Type, Source, Search, Scope, Network string
	Before                                                          bool
	Expected                                                        uint64
	Page, Size                                                      int
	IDs                                                             []string
	Zones                                                           []model.Zone
	Owner, Project, Remark                                          *string
}

func decodeZone(v any) (model.Zone, bool) {
	var z model.Zone
	raw, e := json.Marshal(v)
	ok := e == nil && json.Unmarshal(raw, &z) == nil && z.Name != ""
	return z, ok
}
func normalizeZone(z *model.Zone) error {
	if strings.Contains(z.Name, "/") {
		network, e := model.ReverseZone(z.Name)
		if e != nil {
			return e
		}
		z.Name = network
	}
	name, err := model.ZoneName(z.Name)
	if err != nil {
		return err
	}
	z.Name = name
	host := func(raw string) (string, error) {
		if raw == "" {
			return "", nil
		}
		return model.RoutingSuffix(raw)
	}
	z.NS = slices.Clone(z.NS)
	for i, ns := range z.NS {
		if z.NS[i], err = host(ns); err != nil {
			return fmt.Errorf("NS 第 %d 行无效", i+1)
		}
	}
	if z.SOA != nil {
		v := *z.SOA
		if v.Server, err = host(v.Server); err != nil {
			return errors.New("SOA 主名称服务器无效")
		}
		if v.Mailbox, err = host(strings.Replace(v.Mailbox, "@", ".", 1)); err != nil {
			return errors.New("SOA 邮箱无效")
		}
		z.SOA = &v
	}
	return z.ValidateSettings()
}

// 保留全局备份和旧客户端读取能力，避免以旧表单覆盖新版区域管理字段或伪造 PTR 关联。
func protectZones(old, next model.State) error {
	if model.Hash(old.Zones) != model.Hash(next.Zones) {
		for _, zs := range [][]model.Zone{old.Zones, next.Zones} {
			for _, z := range zs {
				if model.Hash(z) != model.Hash(model.Zone{Name: z.Name, View: z.View}) {
					return errors.New("请使用解析区域专用接口修改区域")
				}
			}
		}
		for _, z := range next.Zones {
			if _, err := model.ZoneName(z.Name); err != nil {
				return err
			}
		}
	}
	links := map[string]string{}
	for _, r := range old.Records {
		if r.ReverseOf != "" {
			links[r.ID] = r.ReverseOf
		}
	}
	for _, r := range next.Records {
		if r.ReverseOf != links[r.ID] {
			return errors.New("请使用域名记录接口维护 PTR 关联")
		}
		delete(links, r.ID)
	}
	if len(links) > 0 {
		return errors.New("请从域名记录页面删除关联 PTR")
	}
	return nil
}

func zonePlan(old model.State, q zoneRequest, now int64) (model.State, []model.Change, error) {
	fail := func(e error) (model.State, []model.Change, error) { return model.State{}, nil, e }
	next := old
	next.Zones = slices.Clone(old.Zones)
	pos := map[string]int{}
	keys := map[[2]string]int{}
	for j, z := range old.Zones {
		pos[model.ZoneKey(z)] = j
		keys[[2]string{z.View, z.Name}] = j
	}
	switch q.Action {
	case "save", "import", "restore":
		if len(q.Zones) == 0 {
			return fail(errors.New("请提供区域"))
		}
		seen := map[[2]string]int{}
		used := map[string]bool{}
		for j, z := range q.Zones {
			if err := normalizeZone(&z); err != nil {
				return fail(fmt.Errorf("第 %d 条：%w", j+1, err))
			}
			k := [2]string{z.View, z.Name}
			if previous := seen[k]; previous > 0 {
				return fail(fmt.Errorf("第 %d 条与第 %d 条的区域名称和视图重复（%s）", j+1, previous, z.Name))
			}
			seen[k] = j + 1
			if q.Action == "import" {
				z.ID = ""
				if at, ok := keys[k]; ok {
					z.ID = model.ZoneKey(old.Zones[at])
				}
			}
			i, exists := pos[z.ID]
			if z.ID != "" && !exists && q.Action != "restore" {
				return fail(errors.New("原区域已不存在，请刷新"))
			}
			if exists {
				if used[z.ID] {
					return fail(errors.New("不能重复编辑同一区域"))
				}
				used[z.ID] = true
				prior := old.Zones[i]
				prior.ID = z.ID
				z.CreatedAt, z.CreatedBy, z.UpdatedAt = prior.CreatedAt, prior.CreatedBy, prior.UpdatedAt
				if model.Hash(prior) == model.Hash(z) {
					continue
				}
				z.UpdatedAt = now
				next.Zones[i] = z
			} else {
				if q.Action != "restore" {
					z.ID = "z-" + model.Hash([]any{q.ID, j})[:24]
					z.CreatedAt = now
					z.CreatedBy = q.Actor
				}
				z.UpdatedAt = now
				next.Zones = append(next.Zones, z)
			}
		}
	case "delete", "disable", "enable", "modify":
		selected := recordSelection(q.IDs)
		if len(selected) == 0 {
			return fail(errors.New("请选择区域"))
		}
		kept := next.Zones[:0]
		for _, z := range next.Zones {
			id := model.ZoneKey(z)
			if !selected[id] {
				kept = append(kept, z)
				continue
			}
			delete(selected, id)
			if q.Action == "delete" {
				continue
			}
			prev := model.Hash(z)
			if q.Action == "modify" {
				if q.Owner != nil {
					z.Owner = *q.Owner
				}
				if q.Project != nil {
					z.Project = *q.Project
				}
				if q.Remark != nil {
					z.Remark = *q.Remark
				}
			} else {
				z.Disabled = q.Action == "disable"
			}
			if prev != model.Hash(z) {
				if !z.Disabled {
					if _, err := model.ZoneName(z.Name); err != nil {
						return fail(err)
					}
				}
				z.ID = id
				z.UpdatedAt = now
			}
			kept = append(kept, z)
		}
		if len(selected) > 0 {
			return fail(errors.New("所选区域已发生变化"))
		}
		next.Zones = kept
	default:
		return fail(errors.New("未知区域操作"))
	}
	// 仅对本次候选副本规范化，绝不改写提供解析的共享切片。
	candidate := model.Default()
	candidate.Zones = next.Zones
	candidate.Views = old.Views
	if err := model.Normalize(&candidate); err != nil {
		return fail(err)
	}
	next.Zones = candidate.Zones
	if err := validateZoneDelta(old, next, now); err != nil {
		return fail(err)
	}
	diff := model.Diff(model.State{Zones: old.Zones}, model.State{Zones: next.Zones})
	return next, diff, nil
}

func (b *Backend) zonesAPI(w http.ResponseWriter, r *http.Request) {
	var q zoneRequest
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	old := b.Store.State.Load()
	op := strings.TrimPrefix(r.URL.Path, "/api/zones/")
	now := time.Now().Unix()
	fail := func(err error) { platform.Error(w, 400, err) }
	if op == "query" && q.Mode == "" {
		libraryResponse(w, map[string]any{"revision": old.Revision, "views": old.Views, "zones": zoneList(*old), "now": now})
		return
	}
	if op == "query" && q.Mode == "result" {
		b.recordResult(w, q.ID, q.Actor, q.Fingerprint, true)
		return
	}
	token := q.Token
	q.Token = ""
	fingerprint := model.Hash([]any{"zone/1", b.Config.ClusterID, q})
	if op == "apply" && b.recordResult(w, q.ID, q.Actor, fingerprint, false) {
		return
	}
	if q.Expected != old.Revision {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	switch op {
	case "query":
		switch q.Mode {
		case "network":
			name, e := model.ReverseZone(q.Network)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, map[string]string{"name": name})
		case "deleted", "restored":
			b.deletedList(w, r, *old, "zone", q.Page, q.Mode == "restored")
			return
		case "history":
			rows, e := b.Store.ZoneHistory(r.Context(), q.Target, q.Page)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, map[string]any{"items": rows[:min(25, len(rows))], "more": len(rows) > 25})
		case "records", "relations", "authority":
			res, e := zoneDetail(*old, q, now)
			if e != nil {
				fail(e)
				return
			}
			libraryResponse(w, res)
		case "export":
			chosen := recordSelection(q.IDs)
			list := []model.Zone{}
			for _, z := range old.Zones {
				if len(q.IDs) == 0 || chosen[model.ZoneKey(z)] {
					delete(chosen, model.ZoneKey(z))
					z.ID, z.CreatedBy, z.CreatedAt, z.UpdatedAt = "", "", 0, 0
					list = append(list, z)
				}
			}
			if len(chosen) > 0 {
				fail(errors.New("导出范围已变化"))
				return
			}
			libraryResponse(w, map[string]any{"format": "hmengine-dns-zones/1", "zones": list})
		default:
			fail(errors.New("未知区域查询"))
		}
		return
	case "check":
		libraryResponse(w, map[string]any{"issues": zoneChecks(*old, now, true)})
		return
	case "match":
		s := *old
		if q.Action != "" {
			var e error
			if q.Action == "restore" {
				fail(errors.New("请使用已保存的区域或编辑草稿"))
				return
			}
			s, _, e = zonePlan(s, q, now)
			if e != nil {
				fail(e)
				return
			}
		}
		result, e := b.Engine.RoutingMatch(s, q.Name, q.Type, q.Source)
		if e != nil {
			fail(e)
			return
		}
		libraryResponse(w, result)
		return
	case "preview", "apply":
	default:
		http.NotFound(w, r)
		return
	}
	if q.ID == "" || len(q.ID) > 128 || q.Actor == "" {
		fail(errors.New("缺少操作 ID 或操作者"))
		return
	}
	if q.Action == "restore_deleted" {
		v, err := deletedConfig[model.Zone](b, r.Context(), *old, "zone", q.Event, q.Target)
		if err != nil {
			fail(err)
			return
		}
		q.Action = "restore"
		q.Zones = []model.Zone{v}
	} else if q.Action == "restore" {
		z, e := b.Store.HistoricalZone(r.Context(), q.Event, q.Target, q.Before)
		if e != nil {
			fail(e)
			return
		}
		q.Zones = []model.Zone{z}
	}
	next, changes, err := zonePlan(*old, q, now)
	if err != nil {
		fail(err)
		return
	}
	dnsChanged := model.DNSHash(model.State{Zones: old.Zones}) != model.DNSHash(model.State{Zones: next.Zones})
	var impact zoneLinks
	if dnsChanged {
		impact = zoneImpact(*old, next, changes, now)
	}
	// 预览跨秒仍有效，在提交时重新检查解析影响、当前业务版本和历史来源。
	verified := model.Hash([]any{fingerprint, model.Hash(*old), impact, model.DNSHash(model.State{Zones: next.Zones})})
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Time: now, Expected: q.Expected, State: next, TrackRecordHistory: true, RecordFingerprint: fingerprint, Related: relatedEvent(q.Action, q.Event), ZoneAction: q.Action}
	if op == "preview" {
		if len(changes) > 0 {
			if e := b.Store.CheckCapacity(cmd); e != nil {
				if errors.Is(e, store.ErrConflict) {
					platform.Error(w, 409, e)
				} else {
					fail(e)
				}
				return
			}
		}
		libraryResponse(w, map[string]any{"token": verified, "fingerprint": fingerprint, "changes": changes, "impact": impact, "dns_changed": dnsChanged})
		return
	}
	if len(changes) == 0 || token != verified {
		platform.Error(w, 409, errors.New("没有有效变更或影响已变化，请重新预览"))
		return
	}
	cmd.State = commonCandidate(next)
	b.commitState(w, r, cmd)
}
