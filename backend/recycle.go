// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

const daySeconds = 24 * 60 * 60

func recyclePage(w http.ResponseWriter, s model.State, q recordRequest, now int64) error {
	rows := make([]model.DeletedRecord, 0, len(s.RecycleBin))
	days := s.RecordRetention()
	term := strings.ToLower(strings.TrimSpace(q.Search))
	for _, item := range s.RecycleBin {
		if item.DeletedAt+int64(days)*daySeconds <= now {
			continue
		}
		rec := item.Record
		if term != "" && !strings.Contains(strings.ToLower(strings.Join([]string{rec.Name, rec.Value, rec.View, rec.Type, rec.Project, rec.Owner, item.DeletedBy}, " ")), term) {
			continue
		}
		rows = append(rows, item)
	}
	slices.SortStableFunc(rows, func(a, b model.DeletedRecord) int {
		return cmp.Compare(b.DeletedAt, a.DeletedAt)
	})
	if !slices.Contains([]int{25, 50, 100, 200}, q.Size) {
		q.Size = 25
	}
	page := max(1, min(q.Page, (len(rows)+q.Size-1)/q.Size))
	start := (page - 1) * q.Size
	type recycleRow struct {
		model.DeletedRecord
		Common *recoverableCommon `json:"common,omitempty"`
	}
	items := rows[start:min(start+q.Size, len(rows))]
	indexed := indexRecovery(&s, now)
	results := make([]recycleRow, len(items))
	for i, item := range items {
		results[i] = recycleRow{item, indexed.options(item.Record)}
	}
	platform.JSON(w, 200, map[string]any{"revision": s.Revision, "now": now, "page": page, "total": len(rows), "retention_days": days, "rows": results, "views": model.ViewSnapshots(s.Views)})
	return nil
}

func purgeOld(s *model.State, now int64) int {
	cutoff := now - int64(s.RecordRetention())*daySeconds
	before := len(s.RecycleBin)
	s.RecycleBin = slices.DeleteFunc(s.RecycleBin, func(r model.DeletedRecord) bool { return r.DeletedAt <= cutoff })
	return before - len(s.RecycleBin)
}

// 预览只附带有限的对象摘要。统计和校验覆盖完整回收站，不受页面筛选影响。
type cleanupSummary struct {
	Days     int      `json:"days"`
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}

func (c *cleanupSummary) add(name string) {
	c.Count++
	if len(c.Examples) < 200 {
		c.Examples = append(c.Examples, name)
	}
}
func setRetention(s *model.State, q recordRequest, p *recordPreview, now int64) error {
	if q.RetentionDays < 1 || q.RetentionDays > 3650 {
		return errors.New("保留天数应为 1 至 3650 天")
	}
	before := s.RecordRetention()
	if q.RetentionDays == before {
		return errors.New("保留天数没有变化")
	}
	// 延长保留期也不应让已过期的条目重新可见。
	p.Cleanup = &cleanupSummary{Days: before}
	for _, r := range s.RecycleBin {
		if r.DeletedAt <= now-int64(min(before, q.RetentionDays))*daySeconds {
			p.Cleanup.add(r.Record.Name + " · " + r.Record.Type + " · " + r.Record.View + " · " + r.Record.ID)
		}
	}
	removed := purgeOld(s, now)
	s.RetentionDays = q.RetentionDays
	removed += purgeOld(s, now)
	p.Changed = 1
	p.Warnings = []string{fmt.Sprintf("回收站保留期限由 %d 天改为 %d 天，按原删除时间计算。", before, q.RetentionDays)}
	if removed != 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("将永久清理 %d 条超过保留期的记录，不能撤销。", removed))
	}
	q.Token = ""
	p.Token = model.Hash([]any{q, model.Hash(s), p.Warnings})
	return nil
}

func restoreDeleted(s *model.State, q recordRequest, p *recordPreview, now int64) error {
	ids := recordSelection(q.IDs)
	if len(ids) == 0 || len(ids) > 200 || len(ids) != len(q.IDs) || ids[""] {
		return errors.New("请选择 1 至 200 条不同的回收站记录")
	}
	batch := len(ids) > 1
	if batch && (q.RestoreView != nil || q.Expires != nil || q.Detached || q.CommonAction != "") {
		return errors.New("修改视图、期限或关联请单独恢复")
	}
	idx := indexRecovery(s, now)
	kept := s.RecycleBin[:0]
	for _, tomb := range s.RecycleBin {
		rec := tomb.Record
		if !ids[rec.ID] {
			kept = append(kept, tomb)
			continue
		}
		if tomb.DeletedAt+int64(s.RecordRetention())*daySeconds <= now {
			return errors.New("记录已超过保留期：" + rec.Name)
		}
		delete(ids, rec.ID)
		if q.RestoreView == nil && blockedViewReuse(s.Views, rec.View, tomb.ViewID) {
			return errors.New("原视图已删除，请重新选择恢复视图")
		}
		if q.RestoreView != nil {
			rec.View = *q.RestoreView
		}
		if q.Expires != nil {
			rec.ExpiresAt = *q.Expires
		}
		if !rec.Disabled && rec.ExpiresAt > 0 && rec.ExpiresAt <= now {
			return errors.New("原记录已到期，请指定未来的到期时间或选择永久有效")
		}
		if rec.CommonRecordID != "" {
			if batch {
				linked := idx.options(rec)
				if linked.Status != "active" {
					return errors.New(rec.Name + " 需要单独确认常用记录关联，整批未恢复")
				}
				if rec.Value != linked.Current.Value {
					p.Warnings = append(p.Warnings, rec.Name+" 将使用当前常用记录值 "+linked.Current.Value)
				}
				rec.Value = linked.Current.Value
			} else if err := recoverLink(s, &rec, q, p, now); err != nil {
				return err
			}
		} else if q.CommonAction != "" {
			return errors.New("该域名没有历史常用记录关联")
		}
		s.Records = append(s.Records, rec)
	}
	if len(ids) != 0 {
		return errors.New("回收站记录不存在或已超过保留期")
	}
	s.RecycleBin = kept
	return nil
}

// 仅由当前可写主节点清理。正常读请求只比较时间，不产生数据库写入。
func (b *Backend) sweepRecycleBin(ctx context.Context) {
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			timer.Reset(time.Hour)
		}
		old := b.Store.State.Load()
		if old == nil || (len(old.RecycleBin) == 0 && len(old.CommonRecycleBin) == 0 && len(old.BlockRecycleBin) == 0) {
			continue
		}
		if primary, _ := b.leader(); primary != b.Config.Name {
			continue
		}
		now := time.Now().Unix()
		if !slices.ContainsFunc(old.RecycleBin, func(v model.DeletedRecord) bool { return v.DeletedAt <= now-int64(old.RecordRetention())*daySeconds }) &&
			!slices.ContainsFunc(old.BlockRecycleBin, func(v model.DeletedBlock) bool { return v.DeletedAt <= now-int64(old.BlockRetention())*daySeconds }) &&
			!slices.ContainsFunc(old.CommonRecycleBin, func(v model.DeletedCommonRecord) bool {
				return v.DeletedAt <= now-int64(old.CommonRetention())*daySeconds
			}) {
			continue
		}
		var next model.State
		data, e := json.Marshal(old)
		if e != nil || json.Unmarshal(data, &next) != nil {
			log.Print("回收站快照读取失败")
			continue
		}
		if purgeOld(&next, now)+purgeCommonOld(&next, now)+purgeBlockOld(&next, now) == 0 {
			continue
		}
		code, _ := b.commitCommand(ctx, store.Command{
			ID: fmt.Sprintf("recycle-%d-%d", old.Revision, now), Actor: "system", Expected: old.Revision, State: next,
		})
		if code != http.StatusOK && ctx.Err() == nil {
			log.Printf("回收站清理未提交（HTTP %d），下个周期重新核对", code)
		}
	}
}

func purgeBlockOld(s *model.State, now int64) int {
	cutoff := now - int64(s.BlockRetention())*daySeconds
	before := len(s.BlockRecycleBin)
	s.BlockRecycleBin = slices.DeleteFunc(s.BlockRecycleBin, func(t model.DeletedBlock) bool { return t.DeletedAt <= cutoff })
	return before - len(s.BlockRecycleBin)
}
