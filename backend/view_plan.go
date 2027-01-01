// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
)

type viewRequest struct {
	Expected                              uint64
	ID, Actor, Action, Token, Fingerprint string
	Mode, Target, Destination, Event      string
	Name, Type, Source, Search, Scope     string
	Page, Size                            int
	IDs, IPs                              []string
	Views                                 []model.ViewSnapshot
	Owner, Project, Remark                *string
	Before, Remove                        bool
	ReplaceOrder                          bool `json:"replace_order,omitempty"`
	Draft                                 *viewRequest
}
type viewPreview struct {
	Changes     []model.Change `json:"changes"`
	Warnings    []string       `json:"warnings"`
	Ranges      []viewRange    `json:"ranges"`
	Impact      []viewRef      `json:"impact"`
	HighRisk    bool           `json:"high_risk"`
	DNS         bool           `json:"dns_changed"`
	Token       string         `json:"token"`
	Fingerprint string         `json:"fingerprint"`
}

func protectViews(old, next model.State) error {
	if model.Hash(old.Views) == model.Hash(next.Views) {
		return nil
	}
	for _, list := range [][]model.View{old.Views, next.Views} {
		for _, v := range list {
			if model.Hash(v) != model.Hash(model.View{Name: v.Name, CIDRs: v.CIDRs}) {
				return errors.New("请通过解析视图专用接口提交视图变更")
			}
		}
	}
	// 保留旧接口创建简单配置的能力，但禁止通过该入口丢弃已有视图的身份及引用。
	for _, v := range old.Views {
		if next.ViewID(v.Name) == "" {
			return errors.New("请在解析视图页面改名或删除视图")
		}
	}
	for _, v := range next.Views {
		if prior := viewPosition(old.Views, model.ViewKey(v)); prior >= 0 && model.Hash(old.Views[prior]) == model.Hash(v) {
			continue
		}
		normalized := v
		if _, err := model.NormalizeView(&normalized); err != nil {
			return err
		}
		if model.Hash(v) != model.Hash(normalized) {
			return errors.New("请通过解析视图页面确认网段规范化")
		}
	}
	return viewConflicts(old, next)
}

func viewConflicts(old, next model.State) error {
	// 同键旧冲突在未触及的情况下继续工作，不能通过改名再创建重复对象。
	oldCIDRs := map[string]map[netip.Prefix]bool{}
	for _, v := range old.Views {
		m := map[netip.Prefix]bool{}
		for _, raw := range v.CIDRs {
			if p, e := netip.ParsePrefix(raw); e == nil {
				m[p.Masked()] = true
			}
		}
		oldCIDRs[model.ViewKey(v)] = m
	}
	names := map[string]string{}
	networks := map[netip.Prefix]model.View{}
	for _, v := range next.Views {
		key := strings.ToLower(strings.TrimSpace(v.Name))
		if other, ok := names[key]; ok && (old.ViewID(v.Name) == "" || old.ViewID(other) == "") {
			return fmt.Errorf("视图「%s」与「%s」重名或仅大小写不同", v.Name, other)
		}
		names[key] = v.Name
		for _, raw := range v.CIDRs {
			p, e := netip.ParsePrefix(raw)
			if e != nil {
				return e
			}
			p = p.Masked()
			if earlier, ok := networks[p]; ok && !(oldCIDRs[model.ViewKey(earlier)][p] && oldCIDRs[model.ViewKey(v)][p]) {
				return fmt.Errorf("网段 %s 已在「%s」中配置，与「%s」重复", p, earlier.Name, v.Name)
			}
			networks[p] = v
		}
	}
	return nil
}

func viewPosition(vs []model.View, id string) int {
	return slices.IndexFunc(vs, func(v model.View) bool { return model.ViewKey(v) == id })
}

func moveReferences(s *model.State, from, to, sourceID, targetID string) {
	original := model.State{Forwards: s.Forwards}
	original.RoutingIDs()
	for i := range s.Records {
		r := &s.Records[i]
		if r.View == from {
			r.View = to
		}
	}
	for i := range s.Blocks {
		r := &s.Blocks[i]
		if r.View == from {
			r.View = to
		}
	}
	for i := range s.Zones {
		r := &s.Zones[i]
		if r.View == from {
			r.ID = model.ZoneKey(*r)
			r.View = to
		}
	}
	for i := range s.Forwards {
		r := &s.Forwards[i]
		if r.View == from {
			r.ID = original.Forwards[i].ID
			r.View = to
			if to == "" {
				r.ViewFirst = false
			}
		}
	}
	ids := model.AccessIDs(s.Policies)
	for i := range s.Policies {
		r := &s.Policies[i]
		if r.View == from {
			*r = ids[i]
			r.Generation = s.Revision + 1
			r.View = to
		}
	}
	// 只改可恢复对象的归属；审计事件及历史批次快照保留原文字。
	for i := range s.RecycleBin {
		t := &s.RecycleBin[i]
		if t.Record.View == from && (t.ViewID == "" || t.ViewID == sourceID) {
			t.Record.View = to
			t.ViewID = targetID
		}
	}
	for i := range s.BlockRecycleBin {
		t := &s.BlockRecycleBin[i]
		if t.Rule.View == from && (t.ViewID == "" || t.ViewID == sourceID) {
			t.Rule.View = to
			t.ViewID = targetID
		}
	}
}

func viewPlan(old model.State, q viewRequest, now int64) (model.State, viewPreview, error) {
	next := commonCandidate(old)
	next.Views = slices.Clone(old.Views)
	next.RecycleBin = slices.Clone(old.RecycleBin)
	next.BlockRecycleBin = slices.Clone(old.BlockRecycleBin)
	p := viewPreview{}
	fail := func(err error) (model.State, viewPreview, error) { return old, p, err }
	warn := func(msg string) { p.Warnings = append(p.Warnings, msg) }
	move := false
	before := model.ViewSnapshots(old.Views)
	switch q.Action {
	case "save", "import", "restore":
		if len(q.Views) == 0 {
			return fail(errors.New("请提供视图配置"))
		}
		if q.Action != "import" && len(q.Views) > 1 {
			for _, v := range q.Views {
				if v.ID != "" {
					return fail(errors.New("批量新增不能包含现有视图 ID"))
				}
			}
		}
		incoming := map[string]int{}
		var importOrder []string
		for pos, item := range q.Views {
			v := item.View
			notes, err := model.NormalizeView(&v)
			if err != nil {
				return fail(fmt.Errorf("第 %d 项：%w", pos+1, err))
			}
			p.Warnings = append(p.Warnings, notes...)
			if len(notes) > 0 {
				p.HighRisk = true
			}
			if previous := incoming[v.Name]; previous > 0 {
				return fail(fmt.Errorf("第 %d 条与第 %d 条的视图名称重复（%s）", pos+1, previous, v.Name))
			}
			incoming[v.Name] = pos + 1
			if q.Action == "import" {
				v.ID = old.ViewID(v.Name)
			}
			i := viewPosition(next.Views, v.ID)
			if v.ID != "" && i < 0 && q.Action != "restore" {
				return fail(errors.New("找不到原视图，请刷新配置"))
			}
			priority := item.Priority
			if i < 0 {
				if q.Action != "restore" {
					v.ID = "v-" + model.Hash([]any{q.ID, pos})[:24]
					v.CreatedBy = q.Actor
					v.CreatedAt = now
				}
				v.UpdatedAt = now
				if q.Action == "import" || priority <= 0 || len(q.Views) > 1 {
					priority = len(next.Views) + 1
				}
				next.Views = slices.Insert(next.Views, min(priority-1, len(next.Views)), v)
			} else {
				prev := next.Views[i]
				if prev.Name != v.Name {
					if next.ViewID(v.Name) != "" {
						return fail(errors.New("目标名称已存在，请使用迁移关联"))
					}
					move = true
					moveReferences(&next, prev.Name, v.Name, v.ID, v.ID)
					warn("视图改名将同步更新现行引用和回收站归属，保留历史操作原文。")
				}
				v.CreatedBy, v.CreatedAt, v.UpdatedAt = prev.CreatedBy, prev.CreatedAt, prev.UpdatedAt
				prev.ID = v.ID
				if model.Hash(prev) != model.Hash(v) {
					v.UpdatedAt = now
					next.Views[i] = v
				}
				if q.Action != "import" && priority > 0 && priority != i+1 {
					v.UpdatedAt = now
					next.Views = slices.Delete(next.Views, i, i+1)
					next.Views = slices.Insert(next.Views, min(priority-1, len(next.Views)), v)
				}
			}
			importOrder = append(importOrder, v.ID)
		}
		if q.Action == "import" && q.ReplaceOrder {
			for _, v := range next.Views {
				if incoming[v.Name] == 0 {
					importOrder = append(importOrder, model.ViewKey(v))
				}
			}
			if err := reorderViews(&next, importOrder); err != nil {
				return fail(err)
			}
			warn("按文件顺序排列导入的视图，其他视图保留相对顺序并排在其后。")
			p.HighRisk = true
		}
	case "reorder":
		if err := reorderViews(&next, q.IDs); err != nil {
			return fail(err)
		}
	case "migrate":
		pos := viewPosition(next.Views, q.Target)
		if pos < 0 || q.Target == q.Destination {
			return fail(errors.New("请选择不同的来源和目标视图"))
		}
		from := next.Views[pos]
		to := ""
		if q.Destination != "@default" {
			j := viewPosition(next.Views, q.Destination)
			if j < 0 || next.Views[j].Disabled {
				return fail(errors.New("请选择已启用的目标视图"))
			}
			to = next.Views[j].Name
		} else {
			warn("迁入默认范围后，区域、屏蔽、条件转发及访问策略可能影响所有视图。")
		}
		if err := migrationConflicts(old, from.Name, to); err != nil {
			return fail(err)
		}
		move = true
		p.HighRisk = true
		moveReferences(&next, from.Name, to, q.Target, next.ViewID(to))
		if q.Remove {
			next.Views = slices.Delete(next.Views, pos, pos+1)
		}
		warn("来源网段不会迁移。请核对目标视图的客户端范围及关联配置。")
	case "enable", "disable", "delete", "modify":
		ids := recordSelection(q.IDs)
		if len(ids) == 0 {
			return fail(errors.New("请选择视图"))
		}
		kept := next.Views[:0]
		refs := viewReferences(old)
		for _, v := range next.Views {
			id := model.ViewKey(v)
			if ids[id] {
				delete(ids, id)
				if q.Action == "delete" {
					if count := len(refs[v.Name]); count > 0 {
						return fail(fmt.Errorf("「%s」仍有 %d 项引用，请先迁移关联", v.Name, count))
					}
					for i, d := range next.RecycleBin {
						if d.Record.View == v.Name && d.ViewID == "" {
							next.RecycleBin[i].ViewID = id
						}
					}
					for i, d := range next.BlockRecycleBin {
						if d.Rule.View == v.Name && d.ViewID == "" {
							next.BlockRecycleBin[i].ViewID = id
						}
					}
					p.HighRisk = true
					continue
				}
				prev := model.Hash(v)
				if q.Action == "modify" {
					if q.Owner != nil {
						v.Owner = *q.Owner
					}
					if q.Project != nil {
						v.Project = *q.Project
					}
					if q.Remark != nil {
						v.Remark = *q.Remark
					}
				} else {
					v.Disabled = q.Action == "disable"
				}
				if model.Hash(v) != prev {
					if q.Action == "enable" {
						if _, err := model.NormalizeView(&v); err != nil {
							return fail(err)
						}
					}
					v.ID = id
					v.UpdatedAt = now
				}
			}
			kept = append(kept, v)
		}
		if len(ids) > 0 {
			return fail(errors.New("视图已发生变化，请刷新"))
		}
		next.Views = kept
	default:
		return fail(errors.New("不支持的视图操作"))
	}
	// 记录优先级的变动时间，包括插入或删除后被移动的行。
	positions := map[string]int{}
	for _, v := range before {
		positions[v.ID] = v.Priority
	}
	for j, v := range next.Views {
		id := model.ViewKey(v)
		if rank := positions[id]; rank > 0 && rank != j+1 {
			next.Views[j].ID = id
			next.Views[j].UpdatedAt = max(v.UpdatedAt, now)
		}
	}
	if err := viewConflicts(old, next); err != nil {
		return fail(err)
	}
	if err := model.Normalize(&next); err != nil {
		return fail(err)
	}
	if move {
		changed := map[string]bool{}
		for i, r := range next.Records {
			if old.Records[i].View != r.View {
				changed[r.ID] = true
			}
		}
		if err := model.ValidateRecordChanges(next.Records, changed); err != nil {
			return fail(err)
		}
		notes, err := resolver.CheckRecords(next, changed, now)
		if err != nil {
			return fail(err)
		}
		p.Warnings = append(p.Warnings, notes...)
		if err := validateZoneDelta(old, next, now); err != nil {
			return fail(err)
		}
	}
	p.Changes = model.Diff(model.State{Views: old.Views}, model.State{Views: next.Views})
	if move {
		p.Changes = model.Diff(old, next)
		for _, ch := range p.Changes {
			if ch.Kind == "block" || ch.Kind == "policy" {
				p.HighRisk = true
				break
			}
		}
	}
	if len(p.Changes) == 0 {
		return next, p, nil
	}
	p.DNS = model.DNSHash(old) != model.DNSHash(next)
	p.HighRisk = p.HighRisk || len(q.IDs) > 1 || len(q.Views) > 1 || q.Action == "import" || q.Action == "restore"
	if p.DNS {
		segments := viewSegments(old, next)
		names := map[string]bool{}
		for _, s := range segments {
			if s.before == s.after || !s.allowed {
				continue
			}
			p.Ranges = append(p.Ranges, s.row())
			names[s.before] = true
			names[s.after] = true
			if s.before == "" || s.after == "" || !s.first.Is4() || ipv4Count(s.first, s.last) >= 65536 {
				p.HighRisk = true
			}
		}
		if move {
			for _, v := range before {
				if q.Target == v.ID || len(q.Views) > 0 && q.Views[0].ID == v.ID {
					names[v.Name] = true
				}
			}
			if q.Action == "migrate" {
				if q.Destination == "@default" {
					names[""] = true
				} else {
					names[next.Views[viewPosition(next.Views, q.Destination)].Name] = true
				}
			}
		}
		// 默认记录、全局策略在各视图通用，只有迁往默认范围时才单列全局引用。
		if !move || q.Destination != "@default" {
			delete(names, "")
		}
		refs := viewReferences(old)
		for name := range names {
			p.Impact = append(p.Impact, refs[name]...)
		}
		for _, ref := range p.Impact {
			if ref.Kind == "域名屏蔽" || ref.Kind == "访问策略" {
				p.HighRisk = true
				break
			}
		}
		_, issues := viewNetworks(next, segments, "")
		for _, issue := range issues {
			if issue.Level == "high" || issue.Level == "error" {
				p.HighRisk = true
			}
			if len(p.Warnings) < 40 {
				warn(strings.Join([]string{issue.View, issue.CIDR, issue.Kind, issue.Text}, " · "))
			}
		}
		if len(p.Ranges) > 0 {
			p.Impact = append(p.Impact, changedViewAnswers(old, next, p.Ranges, now)...)
		}
		sortRefs(p.Impact)
		if len(p.Ranges) > 0 {
			warn("网段表示理论地址范围，不代表在线客户端数量。请核对屏蔽、访问策略和解析差异。")
		}
	}
	return next, p, nil
}
func reorderViews(s *model.State, ids []string) error {
	byID := map[string]model.View{}
	for _, v := range s.Views {
		byID[model.ViewKey(v)] = v
	}
	if len(ids) != len(byID) {
		return errors.New("请提供全部视图的匹配顺序")
	}
	for i, id := range ids {
		v, ok := byID[id]
		if !ok {
			return errors.New("优先级包含重复或不存在的视图")
		}
		s.Views[i] = v
		delete(byID, id)
	}
	return nil
}
func migrationConflicts(s model.State, from, to string) error {
	// 同后缀策略有明确的顺序语义，迁移时不允许在目标范围内静默改变优先级。
	targets := map[string]bool{}
	for _, f := range s.Forwards {
		if f.View == to {
			targets[f.Suffix] = true
		}
	}
	for _, f := range s.Forwards {
		if f.View == from && targets[f.Suffix] {
			return fmt.Errorf("条件转发 %s 在目标范围已存在", f.Suffix)
		}
	}
	for _, p := range s.Policies {
		if p.View != from {
			continue
		}
		for _, v := range s.Policies {
			if v.View == to && p.Suffix == v.Suffix && p.Mode() == v.Mode() && policyTypesOverlap(p, v) {
				return fmt.Errorf("访问策略 %s 在目标范围已存在", p.Suffix)
			}
		}
	}
	return nil
}
