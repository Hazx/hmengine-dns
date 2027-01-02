// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
)

type commonItemDelta struct {
	Before     *model.CommonRecord `json:"before,omitempty"`
	After      *model.CommonRecord `json:"after,omitempty"`
	References int                 `json:"references"`
}
type commonDuplicate struct {
	model.CommonRecord
	References int `json:"references"`
}
type commonLinkDelta struct {
	ID      string `json:"id"`
	Effect  string `json:"effect"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	View    string `json:"view"`
	Project string `json:"project"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Status  string `json:"status"`
	Source  string `json:"source"`
	Target  string `json:"target"`
}
type commonPreview struct {
	Cleanup          *cleanupSummary              `json:"cleanup,omitempty"`
	Follow           int                          `json:"ptr_follow,omitempty"`
	Token            string                       `json:"token"`
	Changed          int                          `json:"changed"`
	Added            int                          `json:"added"`
	Overwritten      int                          `json:"overwritten"`
	Removed          int                          `json:"removed"`
	Affected         int                          `json:"affected"`
	Enabled          int                          `json:"enabled"`
	Disabled         int                          `json:"disabled"`
	Expired          int                          `json:"expired"`
	Views            int                          `json:"views"`
	Projects         int                          `json:"projects"`
	AfterReferences  int                          `json:"after_references"`
	Hold             bool                         `json:"hold"`
	Blocked          bool                         `json:"blocked"`
	Warnings         []string                     `json:"warnings"`
	Rows             []commonLinkDelta            `json:"rows"`
	Items            []commonItemDelta            `json:"items"`
	Duplicates       []commonDuplicate            `json:"duplicates"`
	Fingerprint      string                       `json:"fingerprint,omitempty"`
	Conflicts        []model.Record               `json:"conflicts,omitempty"`
	ExpiredConflicts []model.Record               `json:"expired_conflicts,omitempty"`
	DisabledExpired  []model.Record               `json:"disabled_expired,omitempty"`
	Immediate        int                          `json:"immediate"`
	Delayed          int                          `json:"delayed"`
	LinkedOnly       int                          `json:"linked_only"`
	Indirect         []resolver.LibraryDependency `json:"indirect,omitempty"`
}

// 所有写操作和 Normalize 都只在候选状态上执行。复制其会改写的列表，
// 避免预览时影响当前解析、其他控制器的查询或同一请求的再次校验。
func commonCandidate(s model.State) model.State {
	s.CommonRecords = slices.Clone(s.CommonRecords)
	s.Records = slices.Clone(s.Records)
	s.Blocks = slices.Clone(s.Blocks)
	s.Zones = slices.Clone(s.Zones)
	s.Forwards = slices.Clone(s.Forwards)
	s.Policies = slices.Clone(s.Policies)
	s.Domains = slices.Clone(s.Domains)
	return s
}

func commonPlan(old model.State, q commonRequest, now int64) (model.State, commonPreview, error) {
	p := commonPreview{Warnings: []string{}, Rows: []commonLinkDelta{}, Items: []commonItemDelta{}, Duplicates: []commonDuplicate{}}
	positions := make(map[string]int, len(old.CommonRecords))
	for i, c := range old.CommonRecords {
		positions[c.ID] = i
	}
	refs := map[string]int{}
	for _, r := range old.Records {
		if r.CommonRecordID != "" {
			refs[r.CommonRecordID]++
		}
	}
	next := commonCandidate(old)
	if err := patchCommon(&next, q, &p, positions, refs); err != nil {
		return old, p, err
	}
	if p.Blocked {
		return old, p, nil
	}

	if q.Action == "bind" || q.Action == "create" && len(q.IDs) > 0 {
		if err := bindLibrary(&next, q); err != nil {
			return old, p, err
		}
	}
	if err := commonRecyclePlan(old, &next, q, &p, now); err != nil {
		return old, p, err
	}
	if err := commonConflicts(old, next, q, &p, now); err != nil || p.Blocked {
		return old, p, err
	}
	if err := model.Normalize(&next); err != nil {
		return old, p, err
	}
	if q.PTRMode != "" && q.PTRMode != "follow" {
		return old, p, errors.New("无效 PTR 选项")
	}
	var ptr recordPreview
	if err := patchPTR(old, &next, recordRequest{Action: "common", PTRMode: q.PTRMode}, &ptr, now); err != nil {
		return old, p, err
	}
	p.Follow = ptr.Follow
	p.Warnings = append(p.Warnings, ptr.Warnings...)
	if ptr.Follow > 0 && q.PTRMode == "follow" {
		if err := model.Normalize(&next); err != nil {
			return old, p, err
		}
	}
	if err := validateZoneDelta(old, next, now); err != nil {
		return old, p, err
	}
	validate := model.ValidateCommonChange
	if q.Action == "merge" {
		validate = model.ValidateCommonMerge
	}
	if err := validate(old, next); err != nil {
		return old, p, err
	}

	summarizeCommon(old, next, q, positions, refs, &p)
	if err := summarizeLinks(old, next, q, &p, now); err != nil {
		return old, p, err
	}
	if p.Changed == 0 {
		if q.Action == "import" || q.Action == "recycle_retention" {
			return old, p, nil
		}
		return old, p, errors.New("没有需要变更的常用记录或关联")
	}
	q.Token = ""
	// 包含受影响行和状态，避免预览后记录到期导致确认内容偏离实际影响。
	p.Token = model.Hash([]any{q, commonTokenState(old, next, q.Action), p})
	return next, p, nil
}

func patchCommon(s *model.State, q commonRequest, p *commonPreview, positions, refs map[string]int) error {
	switch q.Action {
	case "bind", "recycle_restore", "recycle_retention":
		return nil
	case "replace":
		return replaceCommon(s, q, p, positions)
	case "create", "edit", "restore":
		c := q.Record
		if strings.TrimSpace(c.ID) == "" {
			return errors.New("缺少常用记录 ID")
		}
		i, exists := positions[c.ID]
		if q.Action == "create" {
			if exists {
				return errors.New("常用记录 ID 已存在")
			}
			c.CreatedBy, c.CreatedAt, c.UpdatedAt = "", 0, 0
			s.CommonRecords = append(s.CommonRecords, c)
			return nil
		}
		if !exists {
			return errors.New("常用记录已不存在，请刷新后重新选择")
		}
		prior := s.CommonRecords[i]
		if !strings.EqualFold(c.Type, prior.Type) && refs[c.ID] > 0 {
			return fmt.Errorf("该常用记录已关联 %d 条域名记录，请先解除关联后再修改类型", refs[c.ID])
		}
		c.CreatedBy, c.CreatedAt, c.UpdatedAt = prior.CreatedBy, prior.CreatedAt, prior.UpdatedAt
		s.CommonRecords[i] = c
		return nil
	case "import":
		if q.Import == nil {
			return errors.New("请选择常用记录导入文件")
		}
		return q.Import.Merge(s, q.ID)
	}
	selected := recordSelection(q.IDs)
	if len(selected) == 0 || len(selected) != len(q.IDs) || selected[""] {
		return errors.New("请选择记录，ID 不能为空或重复")
	}
	if q.Action == "unlink" || q.Action == "relink" {
		return moveCommonLinks(s, q, selected, positions)
	}
	for _, id := range q.IDs {
		if _, ok := positions[id]; !ok {
			return errors.New("部分常用记录不存在，请刷新后重新选择")
		}
	}
	switch q.Action {
	case "enable", "disable", "owner", "project":
		for _, id := range q.IDs {
			c := &s.CommonRecords[positions[id]]
			switch q.Action {
			case "enable", "disable":
				c.Disabled = q.Action == "disable"
			case "owner":
				c.Owner = q.Text
			case "project":
				c.Project = q.Text
			}
		}
	case "delete":
		for _, id := range q.IDs {
			if refs[id] != 0 {
				p.Blocked = true
				break
			}
		}
		if p.Blocked {
			for _, id := range q.IDs {
				c := &s.CommonRecords[positions[id]]
				p.Items = append(p.Items, commonItemDelta{Before: c, References: refs[id]})
			}
			p.Warnings = append(p.Warnings, "选中的常用记录中存在已关联项，整批删除已阻止。请先解除关联或取消勾选受限项。")
			return nil
		}
		s.CommonRecords = slices.DeleteFunc(s.CommonRecords, func(c model.CommonRecord) bool { return selected[c.ID] })
	case "merge":
		if len(selected) < 2 || !selected[q.Target] {
			return errors.New("请选择至少两条常用记录，并指定其中一条作为保留项")
		}
		keep := s.CommonRecords[positions[q.Target]]
		if keep.Disabled {
			return errors.New("请指定已启用的常用记录作为保留项")
		}
		key := model.CommonValueKey(keep)
		for _, id := range q.IDs {
			v := s.CommonRecords[positions[id]]
			if v.Type != keep.Type || model.CommonValueKey(v) != key {
				return errors.New("只能合并记录类型和规范化记录值相同的常用记录")
			}
			p.AfterReferences += refs[id]
		}
		for i := range s.Records {
			if selected[s.Records[i].CommonRecordID] {
				s.Records[i].CommonRecordID = q.Target
			}
		}
		s.CommonRecords = slices.DeleteFunc(s.CommonRecords, func(c model.CommonRecord) bool { return selected[c.ID] && c.ID != q.Target })
	default:
		return errors.New("未知常用记录操作")
	}
	return nil
}

func moveCommonLinks(s *model.State, q commonRequest, selected map[string]bool, positions map[string]int) error {
	source, ok := positions[q.Source]
	if !ok {
		return errors.New("原常用记录不存在")
	}
	target := ""
	if q.Action == "relink" {
		i, ok := positions[q.Target]
		if !ok || q.Source == q.Target || s.CommonRecords[i].Disabled || s.CommonRecords[i].Type != s.CommonRecords[source].Type {
			return errors.New("请选择不同的、已启用且类型相同的目标常用记录")
		}
		target = q.Target
	}
	for i := range s.Records {
		r := &s.Records[i]
		if !selected[r.ID] {
			continue
		}
		if r.CommonRecordID != q.Source {
			return fmt.Errorf("域名 %s 不属于原常用记录，请刷新后重试", r.Name)
		}
		// 解除时保留之前的最终解析值。更换关联时由 Normalize 统一展开目标值。
		r.CommonRecordID = target
		delete(selected, r.ID)
	}
	if len(selected) != 0 {
		return errors.New("部分域名记录已不存在，请刷新后重试")
	}
	return nil
}

// 统一在展开关联值后比较，元数据变化不会被计作解析影响。
func summarizeCommon(old, next model.State, q commonRequest, positions, refs map[string]int, p *commonPreview) {
	if q.Action == "recycle_retention" {
		p.Hold = true
		return
	}
	if q.Action == "bind" || q.Action == "relink" || q.Action == "unlink" {
		p.Hold = true
		return
	}
	imported := map[string]bool{}
	if q.Action == "import" {
		for _, item := range q.Import.CommonRecords {
			imported[item.ID] = true
		}
	}
	kept := make(map[string]bool, len(next.CommonRecords))
	// key 对应唯一新增/改值项的 ID，空 ID 表示同批已有多个改值项。
	keys := map[string]string{}
	for i := range next.CommonRecords {
		c := &next.CommonRecords[i]
		kept[c.ID] = true
		pos, exists := positions[c.ID]
		d := commonItemDelta{After: c, References: refs[c.ID]}
		if exists {
			previous := &old.CommonRecords[pos]
			d.Before = previous
			if *c == *previous {
				if imported[c.ID] || q.Action == "merge" && c.ID == q.Target {
					p.Items = append(p.Items, d)
				}
				continue
			}
			p.Overwritten++
		} else {
			p.Added++
		}
		p.Items = append(p.Items, d)
		if !exists || d.Before.Type != c.Type || d.Before.Value != c.Value {
			key := model.CommonValueKey(*c)
			if _, ok := keys[key]; ok {
				keys[key] = ""
			} else {
				keys[key] = c.ID
			}
		}
	}
	for i := range old.CommonRecords {
		c := &old.CommonRecords[i]
		if !kept[c.ID] {
			p.Removed++
			p.Items = append(p.Items, commonItemDelta{Before: c, References: refs[c.ID]})
		}
	}
	p.Changed = p.Added + p.Overwritten + p.Removed
	p.Hold = p.Hold || q.Action == "recycle_restore" || q.Action == "merge" || q.Action == "owner" || q.Action == "project" || len(q.IDs) > 1
	if len(keys) > 0 {
		for _, c := range next.CommonRecords {
			if id, ok := keys[model.CommonValueKey(c)]; ok && id != c.ID {
				p.Duplicates = append(p.Duplicates, commonDuplicate{c, refs[c.ID]})
			}
		}
		if len(p.Duplicates) > 0 {
			p.Warnings = append(p.Warnings, "存在类型和解析值相同的常用记录，请确认是否保留独立条目。")
		}
	}
}

func summarizeLinks(old, next model.State, q commonRequest, p *commonPreview, now int64) error {
	views := map[string]bool{}
	projects := map[string]bool{}
	changed := map[string]bool{}
	immediate := map[string]bool{}
	key := commonKeyCache()
	for i, v := range next.Records {
		was := old.Records[i]
		if was.CommonRecordID == v.CommonRecordID && was.Value == v.Value {
			continue
		}
		status := recordStatus(v, now)
		switch status {
		case "expired":
			p.Expired++
		case "disabled":
			p.Disabled++
		default:
			p.Enabled++
			status = "enabled"
		}
		views[v.View] = true
		if v.Project != "" {
			projects[v.Project] = true
		}
		effect := "linked"
		if was.Value == v.Value || key(v.Type, v.Value) == key(v.Type, was.Value) {
			p.LinkedOnly++
		} else if status == "enabled" {
			effect = "immediate"
			immediate[v.ID] = true
			p.Immediate++
		} else {
			effect = "delayed"
			p.Delayed++
		}
		p.Rows = append(p.Rows, commonLinkDelta{
			ID: v.ID, Effect: effect,
			Name: v.Name, View: v.View, Type: v.Type, Project: v.Project, Before: was.Value, After: v.Value,
			Status: status, Source: was.CommonRecordID, Target: v.CommonRecordID,
		})
		if was.Value != v.Value {
			changed[v.ID] = true
		}
	}
	p.Affected = len(p.Rows)
	p.Views, p.Projects = len(views), len(projects)
	if p.Affected > 0 {
		p.Hold = true
	}
	if q.Action == "bind" || q.Action == "unlink" || q.Action == "relink" {
		p.Changed = p.Affected
	}
	if len(changed) > 0 {
		if err := model.ValidateRecordChanges(next.Records, changed); err != nil {
			return err
		}
		warnings, err := resolver.CheckRecords(next, changed, now)
		if err != nil {
			var cycle *resolver.CNAMEConflict
			if errors.As(err, &cycle) {
				p.Blocked = true
				p.Changed = 0
				p.Conflicts = cycle.Records
				p.Warnings = append(p.Warnings, err.Error())
			}
			return err
		}
		p.Warnings = append(p.Warnings, warnings...)
		p.Indirect = resolver.CommonDependencies(next, immediate, now)
	}
	return nil
}
