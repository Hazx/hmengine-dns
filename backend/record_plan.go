// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
)

type recordPreview struct {
	Cleanup          *cleanupSummary         `json:"cleanup,omitempty"`
	Expiry           *expiryImpact           `json:"expiry_impact,omitempty"`
	Follow           int                     `json:"ptr_follow,omitempty"`
	Linked           []model.Record          `json:"linked_ptr,omitempty"`
	NewZone          string                  `json:"new_zone,omitempty"`
	ExpiredConflicts []model.Record          `json:"expired_conflicts,omitempty"`
	DisabledExpired  []model.Record          `json:"disabled_expired,omitempty"`
	Fingerprint      string                  `json:"fingerprint,omitempty"`
	ImportDiff       any                     `json:"import_diff,omitempty"`
	Token            string                  `json:"token"`
	Changed          int                     `json:"changed"`
	Warnings         []string                `json:"warnings"`
	Rows             []recordDelta           `json:"rows"`
	Added            int                     `json:"added"`
	Overwritten      int                     `json:"overwritten"`
	Disabled         int                     `json:"disabled"`
	TTLChanges       []model.ImportTTLChange `json:"ttl_changes"`
}
type recordDelta struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	View    string `json:"view"`
	Type    string `json:"type"`
	Before  any    `json:"before"`
	After   any    `json:"after"`
	Skipped bool   `json:"skipped,omitempty"`
}

func recordPlan(old model.State, req recordRequest, now int64) (model.State, recordPreview, error) {
	var preview recordPreview
	// Normalize 会规范化视图以外的多个列表，禁止更改正在提供解析的快照。
	raw, err := json.Marshal(old)
	var next model.State
	if err == nil {
		err = json.Unmarshal(raw, &next)
	}
	if err != nil {
		return next, preview, err
	}
	if req.Action == "retention" {
		err = setRetention(&next, req, &preview, now)
		return next, preview, err
	}
	if req.Action == "create" || req.Action == "edit" {
		conflicts := model.ExpiredConflicts(old.Records, req.Record, now)
		if len(conflicts) > 0 && len(req.DisableExpired) == 0 {
			preview.ExpiredConflicts = conflicts
			preview.Warnings = []string{"存在已到期的同名冲突记录，请续期或确认停用旧记录。"}
			return next, preview, nil
		}
		if len(req.DisableExpired) > 0 {
			selected := recordSelection(req.DisableExpired)
			if len(conflicts) != len(selected) {
				return next, preview, errors.New("已到期冲突记录已变化，请重新检查")
			}
			for _, v := range conflicts {
				if !selected[v.ID] {
					return next, preview, errors.New("只能同时停用本次冲突的已到期记录")
				}
			}
			for i := range next.Records {
				if selected[next.Records[i].ID] {
					next.Records[i].Disabled = true
				}
			}
			preview.DisabledExpired = conflicts
			preview.Warnings = append(preview.Warnings, fmt.Sprintf("同时停用 %d 条已到期的冲突记录。", len(conflicts)))
		}
	}
	if req.Action == "recover" {
		if err = restoreDeleted(&next, req, &preview, now); err != nil {
			return next, preview, err
		}
	} else if req.Action == "import" {
		if req.Import == nil {
			return next, preview, errors.New("未选择导入文件")
		}
		plan, err := req.Import.Preview(next, req.ID)
		if err != nil {
			return next, preview, err
		}
		preview.ImportDiff = recordImportDiff(old, plan.State, plan.Touched)
		next = plan.State
		preview.Added = plan.Added
		preview.Overwritten = plan.Overwritten
		preview.Disabled = plan.Disabled
		preview.TTLChanges = plan.TTLChanges
	} else if err := patchRecords(&next, req, &preview, now); err != nil {
		return next, preview, err
	}
	if err = patchPTR(old, &next, req, &preview, now); err != nil {
		return next, preview, err
	}
	if err = model.Normalize(&next); err != nil {
		return next, preview, err
	}
	if err = validateZoneDelta(old, next, now); err != nil {
		return next, preview, err
	}
	if err = model.ValidateCommonChange(old, next); err != nil {
		return next, preview, err
	}
	previous := map[string]model.Record{}
	for _, v := range old.Records {
		previous[v.ID] = v
	}
	disabledExpired := recordSelection(req.DisableExpired)
	changed := map[string]bool{}
	for _, v := range next.Records {
		prior, exists := previous[v.ID]
		delete(previous, v.ID)
		if exists && prior == v {
			continue
		}
		changed[v.ID] = true
		if (req.Action == "edit" || req.Action == "create") && disabledExpired[v.ID] {
			continue
		}
		if req.Action != "import" {
			before, after := fieldValue(prior, req.Action), fieldValue(v, req.Action)
			if !exists {
				before = nil
			}
			preview.Rows = append(preview.Rows, recordDelta{v.ID, v.Name, v.View, v.Type, before, after, false})
		}
	}
	for _, v := range old.Records {
		if _, ok := previous[v.ID]; ok {
			preview.Rows = append(preview.Rows, recordDelta{v.ID, v.Name, v.View, v.Type, v.Value, nil, false})
		}
	}
	preview.Changed = len(changed) + len(previous)
	if req.Action == "edit" || req.Action == "create" {
		for i, item := range preview.Rows {
			if item.ID == req.Record.ID {
				preview.Rows[0], preview.Rows[i] = preview.Rows[i], preview.Rows[0]
				break
			}
		}
	}
	if preview.Changed == 0 {
		if req.Action == "import" || req.Action == "expiry" {
			return next, preview, nil
		}
		if len(preview.Rows) > 0 {
			return next, preview, errors.New("匹配的记录均关联常用记录，请前往常用记录修改")
		}
		return next, preview, errors.New("没有需要变更的记录")
	}
	if err = model.ValidateRecordChanges(next.Records, changed); err != nil {
		return next, preview, err
	}
	warnings, err := resolver.CheckRecords(next, changed, now)
	if err != nil {
		return next, preview, err
	}
	preview.Warnings = append(preview.Warnings, warnings...)
	if req.Action == "delete" || req.Action == "disable" || req.Action == "import" || req.Action == "edit" || req.Action == "restore" {
		preview.Warnings = append(preview.Warnings, recordImpacts(old, next, now)...)
	}
	req.Token = ""
	// 删除时间以正式提交时的服务器时间为准，不因跨秒使同一预览失效。
	signed := next
	if req.Action == "delete" {
		signed.RecycleBin = old.RecycleBin
	}
	preview.Token = model.Hash([]any{req, model.Hash(signed), preview.Warnings})
	return next, preview, nil
}

func fieldValue(r model.Record, action string) any {
	switch action {
	case "rrset":
		return r.RRSet
	case "ttl":
		return r.TTL
	case "owner":
		return r.Owner
	case "project":
		return r.Project
	case "expiry":
		return r.ExpiresAt
	case "enable", "disable":
		if r.Disabled {
			return "停用"
		}
		return "启用"
	case "replace":
		return r.Value
	}
	return r
}
func matchesValue(v, from, kind string) bool {
	if kind == "A" || kind == "AAAA" {
		a, e := netip.ParseAddr(v)
		b, f := netip.ParseAddr(from)
		return e == nil && f == nil && a == b
	}
	return v == from
}
func patchRecords(s *model.State, q recordRequest, p *recordPreview, now int64) error {
	if q.Action == "rrset" {
		if q.Record.ID == "" {
			return errors.New("请选择记录集")
		}
		var target *model.Record
		for i := range s.Records {
			if s.Records[i].ID == q.Record.ID {
				target = &s.Records[i]
				break
			}
		}
		if target == nil || target.Type != "A" && target.Type != "AAAA" {
			return errors.New("请选择有效的地址记录集")
		}
		opts := q.Record.RRSet
		if e := opts.Normalize(); e != nil {
			return e
		}
		for i, v := range s.Records {
			if v.SetKey() == target.SetKey() {
				s.Records[i].RRSet = opts
			}
		}
		p.Warnings = append(p.Warnings, "此设置对同一域名、视图和类型的全部地址生效。启用探测时请确认所有后端均已授权这些服务地址。")
		return nil
	}
	if q.Action == "create" || q.Action == "edit" || q.Action == "restore" {
		v := q.Record
		v.Name = strings.TrimSpace(v.Name)
		v.Type = strings.ToUpper(v.Type)
		if v.ID == "" || v.Name == "" || strings.TrimSpace(v.Value) == "" || strings.ContainsAny(v.Value, "\r\n") {
			return errors.New("请填写有效的域名与记录值")
		}
		if v.CommonRecordID != "" {
			for _, c := range s.CommonRecords {
				if c.ID == v.CommonRecordID && c.Value != v.Value {
					return errors.New("常用记录的值已经变化，请先解除关联或选择当前值")
				}
			}
		}
		for i, prior := range s.Records {
			if prior.ID != v.ID {
				continue
			}
			if q.Action == "create" {
				return errors.New("记录 ID 已存在")
			}
			if q.Action == "edit" {
				if v.SetKey() == prior.SetKey() {
					v.RRSet = prior.RRSet
				} else {
					v.RRSet = model.RRSetOptions{}
				}
			}
			v.CreatedBy, v.CreatedAt, v.UpdatedAt = prior.CreatedBy, prior.CreatedAt, prior.UpdatedAt
			s.Records[i] = v
			return nil
		}
		if q.Action != "create" {
			return errors.New("记录已不存在")
		}
		v.RRSet = model.RRSetOptions{}
		v.CreatedBy, v.CreatedAt, v.UpdatedAt = "", 0, 0
		s.Records = append(s.Records, v)
		return nil
	}
	ids := recordSelection(q.IDs)
	if q.All && (q.Action != "replace" || len(q.IDs) != 0) || !q.All && (len(ids) == 0 || len(ids) != len(q.IDs) || ids[""]) {
		return errors.New("请选择记录")
	}
	if q.Action == "replace" && (q.From == "" || strings.TrimSpace(q.To) == "" || strings.ContainsAny(q.To, "\r\n") || q.Type == "") {
		return errors.New("请选择记录类型并填写完整的原记录值和新记录值")
	}
	if q.Action == "expiry" {
		p.Expiry = &expiryImpact{}
		if q.Days != 0 {
			if q.ExtendSeconds != 0 || !slices.Contains([]int{7, 30, 90, 180, 365}, q.Days) {
				return errors.New("延期参数无效，请重新预览")
			}
			q.ExtendSeconds = int64(q.Days) * daySeconds
		}
	}
	out := s.Records[:0]
	skipped := 0
	for _, v := range s.Records {
		if !q.All && !ids[v.ID] {
			out = append(out, v)
			continue
		}
		delete(ids, v.ID)
		switch q.Action {
		case "enable":
			v.Disabled = false
		case "disable":
			v.Disabled = true
		case "delete":
			s.RecycleBin = append(s.RecycleBin, model.DeletedRecord{Record: v, DeletedBy: q.Actor, DeletedAt: now})
			continue
		case "ttl":
			if q.TTL == nil {
				return errors.New("请填写 TTL")
			}
			v.TTL = *q.TTL
		case "owner":
			v.Owner = q.Text
		case "project":
			v.Project = q.Text
		case "expiry":
			var e error
			v.ExpiresAt, e = p.Expiry.adjust(v.ExpiresAt, q.ExtendSeconds, q.Anchor, now, q.Expires)
			if e != nil {
				return e
			}
		case "replace":
			if v.Type == q.Type && matchesValue(v.Value, q.From, q.Type) {
				if v.CommonRecordID != "" {
					skipped++
					p.Rows = append(p.Rows, recordDelta{v.ID, v.Name, v.View, v.Type, v.Value, v.Value, true})
				} else {
					v.Value = q.To
				}
			}
		default:
			return errors.New("未知记录操作")
		}
		out = append(out, v)
	}
	if len(ids) != 0 {
		return errors.New("部分记录不存在，请刷新后重新选择")
	}
	if skipped > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("跳过 %d 条已关联常用记录的域名。如需同步修改，请前往常用记录。", skipped))
	}
	s.Records = out
	return nil
}
