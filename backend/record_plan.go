// Copyright (c) 2026 Hazx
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
	Token       string                  `json:"token"`
	Changed     int                     `json:"changed"`
	Warnings    []string                `json:"warnings"`
	Rows        []recordDelta           `json:"rows"`
	Added       int                     `json:"added"`
	Overwritten int                     `json:"overwritten"`
	Disabled    int                     `json:"disabled"`
	TTLChanges  []model.ImportTTLChange `json:"ttl_changes"`
}
type recordDelta struct {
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
	if req.Action == "import" {
		if req.Import == nil {
			return next, preview, errors.New("未选择导入文件")
		}
		plan, err := req.Import.Preview(next, req.ID)
		if err != nil {
			return next, preview, err
		}
		next = plan.State
		preview.Added = plan.Added
		preview.Overwritten = plan.Overwritten
		preview.Disabled = plan.Disabled
		preview.TTLChanges = plan.TTLChanges
	} else if err := patchRecords(&next, req, &preview, now); err != nil {
		return next, preview, err
	}
	if err = model.Normalize(&next); err != nil {
		return next, preview, err
	}
	if err = model.ValidateCommonChange(old, next); err != nil {
		return next, preview, err
	}
	previous := map[string]model.Record{}
	for _, v := range old.Records {
		previous[v.ID] = v
	}
	changed := map[string]bool{}
	for _, v := range next.Records {
		prior, exists := previous[v.ID]
		delete(previous, v.ID)
		if exists && prior == v {
			continue
		}
		changed[v.ID] = true
		if req.Action != "import" {
			before, after := fieldValue(prior, req.Action), fieldValue(v, req.Action)
			if !exists {
				before = nil
			}
			preview.Rows = append(preview.Rows, recordDelta{v.Name, v.View, v.Type, before, after, false})
		}
	}
	for _, v := range old.Records {
		if _, ok := previous[v.ID]; ok {
			preview.Rows = append(preview.Rows, recordDelta{v.Name, v.View, v.Type, v.Value, nil, false})
		}
	}
	preview.Changed = len(changed) + len(previous)
	if preview.Changed == 0 {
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
	// 管理接口、全局备份与主备复制使用同一份业务状态。
	data, err := json.Marshal(next)
	if err != nil || len(data) > (8<<20)-1024 {
		return next, preview, errors.New("变更后配置超过全局备份恢复接口容量限制")
	}
	req.Token = ""
	preview.Token = model.Hash([]any{req, model.Hash(next), preview.Warnings})
	return next, preview, nil
}

func fieldValue(r model.Record, action string) any {
	switch action {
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
			v.CreatedBy, v.CreatedAt, v.UpdatedAt = prior.CreatedBy, prior.CreatedAt, prior.UpdatedAt
			s.Records[i] = v
			return nil
		}
		if q.Action != "create" {
			return errors.New("记录已不存在")
		}
		v.CreatedBy, v.CreatedAt, v.UpdatedAt = "", 0, 0
		s.Records = append(s.Records, v)
		return nil
	}
	ids := recordSelection(q.IDs)
	if q.All && q.Action != "replace" || !q.All && len(ids) == 0 {
		return errors.New("请选择记录")
	}
	if q.Action == "replace" && (q.From == "" || strings.TrimSpace(q.To) == "" || strings.ContainsAny(q.To, "\r\n") || q.Type == "") {
		return errors.New("请选择记录类型并填写完整的原记录值和新记录值")
	}
	if q.Action == "expiry" && q.Days != 0 && (!slices.Contains([]int{7, 30, 90}, q.Days) || q.Anchor < now-3600 || q.Anchor > now+30) {
		return errors.New("延期参数无效，请重新预览")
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
			if q.Days > 0 {
				v.ExpiresAt = max(v.ExpiresAt, q.Anchor) + int64(q.Days)*86400
			} else if q.Expires != nil {
				v.ExpiresAt = *q.Expires
			} else {
				return errors.New("请选择到期时间")
			}
		case "replace":
			if v.Type == q.Type && matchesValue(v.Value, q.From, q.Type) {
				if v.CommonRecordID != "" {
					skipped++
					p.Rows = append(p.Rows, recordDelta{v.Name, v.View, v.Type, v.Value, v.Value, true})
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
