// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
)

// 删除时间由正式写入时的服务端确定。已有快照、被移除条目、原因与合并目标
// 均由业务版本及命令绑定，不因预览和提交跨秒而使同一份令牌失效。
func commonTokenState(old, next model.State, action string) string {
	if action == "delete" || action == "merge" {
		next.CommonRecycleBin = old.CommonRecycleBin
	}
	return model.Hash(next)
}

func purgeCommonOld(s *model.State, now int64) int {
	cutoff := now - int64(s.CommonRetention())*daySeconds
	before := len(s.CommonRecycleBin)
	s.CommonRecycleBin = slices.DeleteFunc(s.CommonRecycleBin, func(v model.DeletedCommonRecord) bool { return v.DeletedAt <= cutoff })
	return before - len(s.CommonRecycleBin)
}

func takeArchivedCommon(s *model.State, id string, now int64) (model.CommonRecord, error) {
	for i, v := range s.CommonRecycleBin {
		if v.Record.ID == id && v.DeletedAt > now-int64(s.CommonRetention())*daySeconds {
			s.CommonRecycleBin = slices.Delete(slices.Clone(s.CommonRecycleBin), i, i+1)
			return v.Record, nil
		}
	}
	return model.CommonRecord{}, errors.New("常用记录不存在或已超过回收站保留期限")
}

func commonRecyclePlan(old model.State, next *model.State, q commonRequest, p *commonPreview, now int64) error {
	switch q.Action {
	case "delete", "merge":
		current := make(map[string]bool, len(next.CommonRecords))
		for _, r := range next.CommonRecords {
			current[r.ID] = true
		}
		next.CommonRecycleBin = slices.Clone(old.CommonRecycleBin)
		removed := make(map[string]bool)
		target := ""
		if q.Action == "merge" {
			target = q.Target
		}
		for _, r := range old.CommonRecords {
			if current[r.ID] {
				continue
			}
			removed[r.ID] = true
			next.CommonRecycleBin = append(next.CommonRecycleBin, model.DeletedCommonRecord{
				Record: r, DeletedAt: now, DeletedBy: q.Actor, Reason: q.Action, Target: target,
			})
		}
		refs := 0
		for _, d := range old.RecycleBin {
			if d.DeletedAt > now-int64(old.RecordRetention())*daySeconds && removed[d.Record.CommonRecordID] {
				refs++
			}
		}
		if refs > 0 {
			p.Hold = true
			p.Warnings = append(p.Warnings, fmt.Sprintf("域名回收站中有 %d 条记录曾关联本次移除的常用记录，恢复时需重新确认关联。", refs))
		}
	case "recycle_restore":
		ids := recordSelection(q.IDs)
		if len(ids) == 0 || len(ids) > 200 || len(ids) != len(q.IDs) || ids[""] {
			return errors.New("请选择 1 至 200 条不同的常用记录")
		}
		next.CommonRecycleBin = make([]model.DeletedCommonRecord, 0, len(old.CommonRecycleBin))
		for _, d := range old.CommonRecycleBin {
			if !ids[d.Record.ID] {
				next.CommonRecycleBin = append(next.CommonRecycleBin, d)
				continue
			}
			if d.DeletedAt <= now-int64(old.CommonRetention())*daySeconds {
				return errors.New("常用记录已超过保留期限：" + d.Record.Name)
			}
			delete(ids, d.Record.ID)
			next.CommonRecords = append(next.CommonRecords, d.Record)
		}
		if len(ids) > 0 {
			return errors.New("常用记录不存在或已超过回收站保留期限")
		}
		p.Warnings = append(p.Warnings, "仅恢复常用记录及原启停状态，不会重新绑定已迁移或解除关联的域名。")
		p.Hold = true
	case "recycle_retention":
		if q.RetentionDays < 1 || q.RetentionDays > 3650 {
			return errors.New("常用记录保留天数须为 1 至 3650 天")
		}
		if old.CommonRetention() == q.RetentionDays {
			return errors.New("保留天数没有变化")
		}
		next.CommonRecycleBin = slices.Clone(old.CommonRecycleBin)
		p.Cleanup = &cleanupSummary{Days: old.CommonRetention()}
		for _, d := range old.CommonRecycleBin {
			if d.DeletedAt <= now-int64(min(old.CommonRetention(), q.RetentionDays))*daySeconds {
				p.Cleanup.add(d.Record.Name + " · " + d.Record.Type + " · " + d.Record.ID)
			}
		}
		count := purgeCommonOld(next, now)
		next.CommonRetentionDays = q.RetentionDays
		count += purgeCommonOld(next, now)
		p.Changed = 1
		p.Warnings = append(p.Warnings, fmt.Sprintf("常用记录回收站的保留期限由 %d 天改为 %d 天，按原删除时间计算。", old.CommonRetention(), q.RetentionDays))
		if count > 0 {
			p.Hold = true
			p.Warnings = append(p.Warnings, fmt.Sprintf("将永久清理 %d 条常用记录快照。相应域名仍可按删除时的值解除关联恢复。", count))
		}
	}
	return nil
}

type archivedCommonRow struct {
	model.DeletedCommonRecord
	References int `json:"references"`
}

func queryCommonRecycle(s model.State, q libraryQuery, now int64) (map[string]any, error) {
	days := s.CommonRetention()
	term := strings.ToLower(strings.TrimSpace(q.Search))
	refs := map[string]int{}
	for _, d := range s.RecycleBin {
		if d.Record.CommonRecordID != "" && d.DeletedAt > now-int64(s.RecordRetention())*daySeconds {
			refs[d.Record.CommonRecordID]++
		}
	}
	rows := make([]archivedCommonRow, 0, len(s.CommonRecycleBin))
	for _, d := range s.CommonRecycleBin {
		if d.DeletedAt <= now-int64(days)*daySeconds {
			continue
		}
		v := d.Record
		if term != "" && !strings.Contains(strings.ToLower(strings.Join([]string{v.ID, v.Name, v.Type, v.Value, v.Project, v.Owner, v.Remark, v.CreatedBy, d.DeletedBy, d.Target}, " ")), term) {
			continue
		}
		rows = append(rows, archivedCommonRow{d, refs[v.ID]})
	}
	slices.SortStableFunc(rows, func(a, b archivedCommonRow) int { return cmp.Compare(b.DeletedAt, a.DeletedAt) })
	page, start, end := q.bounds(len(rows))
	return map[string]any{"revision": s.Revision, "now": now, "page": page, "retention_days": days, "total": len(rows), "rows": rows[start:end]}, nil
}

// 两个回收站的期限独立，过期快照不能作为关联依据。仅允许沿仍保留的合并
// 路径选择目标，不按名称或值猜测，也不修改已删除的原始域名记录。
type recoverableCommon struct {
	Status  string              `json:"status"`
	Current *model.CommonRecord `json:"current,omitempty"`
	Target  *model.CommonRecord `json:"target,omitempty"`
	Deleted *model.CommonRecord `json:"deleted,omitempty"`
}

type recoveryIndex struct {
	active  map[string]*model.CommonRecord
	removed map[string]*model.DeletedCommonRecord
}

func indexRecovery(s *model.State, now int64) recoveryIndex {
	idx := recoveryIndex{make(map[string]*model.CommonRecord, len(s.CommonRecords)), make(map[string]*model.DeletedCommonRecord, len(s.CommonRecycleBin))}
	for i := range s.CommonRecords {
		r := &s.CommonRecords[i]
		idx.active[r.ID] = r
	}
	for i := range s.CommonRecycleBin {
		d := &s.CommonRecycleBin[i]
		if d.DeletedAt > now-int64(s.CommonRetention())*daySeconds {
			idx.removed[d.Record.ID] = d
		}
	}
	return idx
}

func (idx recoveryIndex) options(r model.Record) *recoverableCommon {
	id := r.CommonRecordID
	if id == "" {
		return nil
	}
	out := &recoverableCommon{Status: "missing"}
	if v := idx.active[id]; v != nil {
		out.Current = v
		switch {
		case v.Type != r.Type:
			out.Status = "incompatible"
		case v.Disabled:
			out.Status = "disabled"
		default:
			out.Status = "active"
		}
		return out
	}
	d := idx.removed[id]
	if d == nil {
		return out
	}
	if d.Record.Type != r.Type {
		out.Status = "incompatible"
		return out
	}
	out.Deleted = &d.Record
	out.Status = "deleted"
	if d.Reason != "merge" {
		return out
	}
	out.Status = "merged"
	// 最多访问回收站中的每个条目一次，防止外部备份中的循环链路。
	for steps := 0; d != nil && d.Target != "" && steps < len(idx.removed); steps++ {
		if v := idx.active[d.Target]; v != nil {
			if !v.Disabled && v.Type == r.Type {
				out.Target = v
			}
			break
		}
		d = idx.removed[d.Target]
		if d != nil && d.Record.Type != r.Type {
			break
		}
	}
	return out
}

func recoverLink(s *model.State, r *model.Record, q recordRequest, p *recordPreview, now int64) error {
	if q.Detached {
		if q.CommonAction != "" {
			return errors.New("解除关联和恢复关联不能同时选择")
		}
		r.CommonRecordID = ""
		p.Warnings = append(p.Warnings, "使用删除时的记录值恢复，不再关联常用记录。")
		return nil
	}
	choice := indexRecovery(s, now).options(*r)
	var linked *model.CommonRecord
	switch {
	case q.CommonAction == "" && choice.Status == "active":
		linked = choice.Current
	case q.CommonAction == "enable" && choice.Status == "disabled":
		linked = choice.Current
		linked.Disabled = false
		p.Warnings = append(p.Warnings, "同时启用原常用记录，允许其他域名新增关联。")
	case q.CommonAction == "restore" && choice.Deleted != nil:
		v, err := takeArchivedCommon(s, r.CommonRecordID, now)
		if err != nil {
			return err
		}
		v.Disabled = false
		s.CommonRecords = append(s.CommonRecords, v)
		linked = &v
		p.Warnings = append(p.Warnings, "同时恢复并启用原常用记录，不改变其他域名当前的关联。")
	case q.CommonAction == "target" && choice.Target != nil:
		linked = choice.Target
		p.Warnings = append(p.Warnings, fmt.Sprintf("改为关联合并保留项 %s（ID %s），后续跟随该记录更新。", linked.Name, linked.ID))
	default:
		return errors.New("原常用记录已停用、删除或更改类型，请选择可用的关联方式或解除关联后恢复")
	}
	if linked.Value != r.Value {
		p.Warnings = append(p.Warnings, fmt.Sprintf("常用记录已变更，恢复时将使用当前值 %s（原值 %s）。", linked.Value, r.Value))
	}
	r.CommonRecordID, r.Value = linked.ID, linked.Value
	return nil
}
