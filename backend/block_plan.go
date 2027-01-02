// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
)

type blockCommand struct {
	RestoreExpiry *int64       `json:"restore_expiry,omitempty"`
	RestoreView   *string      `json:"restore_view,omitempty"`
	ID            string       `json:"id"`
	Actor         string       `json:"actor"`
	Token         string       `json:"token,omitempty"`
	Action        string       `json:"action"`
	Expected      uint64       `json:"expected"`
	IDs           []string     `json:"ids,omitempty"`
	Rule          model.Block  `json:"rule,omitempty"`
	Import        *blockImport `json:"import,omitempty"`
	Mode          string       `json:"mode,omitempty"`
	Target        string       `json:"target,omitempty"`
	Name          string       `json:"name,omitempty"`
	Value         string       `json:"value,omitempty"`
	Event         string       `json:"event,omitempty"`
	Before        bool         `json:"before,omitempty"`
	RetentionDays int          `json:"retention_days,omitempty"`
	ExpiresAt     int64        `json:"expires_at,omitempty"`
	Days          int          `json:"days,omitempty"`
}

type blockChange = model.BlockBatchItem
type blockPreview struct {
	Cleanup     *cleanupSummary  `json:"cleanup,omitempty"`
	Expiry      *expiryImpact    `json:"expiry_impact,omitempty"`
	Blocked     bool             `json:"blocked"`
	Changed     int              `json:"changed"`
	Token       string           `json:"token"`
	Fingerprint string           `json:"fingerprint,omitempty"`
	HighRisk    bool             `json:"high_risk"`
	Warnings    []string         `json:"warnings"`
	Changes     []blockChange    `json:"changes"`
	Items       []blockImportRow `json:"items"`
}

func (p *blockPreview) stop(msg string) {
	p.Warnings = append(p.Warnings, msg)
	p.Blocked = true
}

func newBlockID(command string, line int) string {
	return model.Hash([]any{"block/new", command, line})[:32]
}

func blockPlan(old model.State, q blockCommand, now int64) (model.State, blockPreview, error) {
	p := blockPreview{Warnings: []string{}, Changes: []blockChange{}, Items: []blockImportRow{}}
	if q.Expected != old.Revision || q.ID == "" || len(q.ID) > 128 || q.Actor == "" {
		return old, p, errors.New("缺少操作标识、操作员或版本不一致")
	}
	next := commonCandidate(old)
	next.BlockRecycleBin = slices.Clone(old.BlockRecycleBin)
	next.BlockBatches = slices.Clone(old.BlockBatches)
	pos := make(map[string]int, len(old.Blocks))
	for i, b := range old.Blocks {
		pos[b.ID] = i
	}
	selected := make(map[string]bool, len(q.IDs))
	for _, id := range q.IDs {
		if id == "" || selected[id] {
			return old, p, errors.New("所选规则标识为空或重复")
		}
		selected[id] = true
	}
	var err error
	switch q.Action {
	case "save", "restore":
		err = putBlock(&next, q, pos, &p)
	case "edit", "delete", "disable", "enable", "expire":
		if q.Action == "expire" {
			p.Expiry = &expiryImpact{}
		}
		err = editBlocks(&next, q, selected, now, p.Expiry)
		if p.Expiry != nil && (p.Expiry.ToTemporary > 0 || p.Expiry.Shortened > 0) {
			p.HighRisk = true
		}
	case "category", "source":
		err = editBlockOption(&next, q, &p)
	case "import", "update_source":
		err = importBlocks(&next, q, now, &p)
	case "batch_enable", "batch_disable", "batch_undo", "batch_purge":
		err = changeBlockBatch(&next, q, now, &p, pos)
	case "undelete", "purge", "retention":
		err = blockRecyclePlan(&next, q, selected, now, &p)
	default:
		err = errors.New("不支持的屏蔽规则指令")
	}
	if err != nil {
		return old, p, err
	}
	if err = model.Normalize(&next); err != nil {
		p.stop(err.Error())
		return old, p, nil
	}
	// 保持业务快照行序，预览、冲突比较、批次写入使用同一份确定性的差异。
	for i := range next.Blocks {
		b := &next.Blocks[i]
		j, existed := pos[b.ID]
		delete(pos, b.ID)
		if !existed {
			p.Changes = append(p.Changes, blockChange{ID: b.ID, After: b})
			continue
		}
		before := &old.Blocks[j]
		if *b != *before {
			p.Changes = append(p.Changes, blockChange{ID: b.ID, Before: before, After: b})
		}
	}
	if len(pos) > 0 {
		for i := range old.Blocks {
			b := &old.Blocks[i]
			if _, deleted := pos[b.ID]; deleted {
				p.Changes = append(p.Changes, blockChange{ID: b.ID, Before: b})
			}
		}
	}
	p.Changed += len(p.Changes)
	if q.Action == "import" || q.Action == "update_source" {
		if p.Changed > 0 && !p.Blocked {
			batch := summarizeBlockBatch(p, q, now)
			next.BlockBatches = append(next.BlockBatches, batch)
		}
	}
	if p.Blocked {
		return old, p, nil
	}
	q.Token = ""
	// 操作标识绑定版本和完整内容。提交时间、创建者落库时间不参与预览摘要。
	parts := []any{q, p.Changes, p.Changed, p.Warnings}
	if p.Cleanup != nil {
		parts = append(parts, p.Cleanup)
	}
	p.Token = model.Hash(parts)
	return next, p, nil
}

func putBlock(s *model.State, q blockCommand, pos map[string]int, p *blockPreview) error {
	b := q.Rule
	name, err := model.BlockName(b.Name)
	if err != nil {
		return err
	}
	b.Name = name
	j, ok := pos[b.ID]
	if b.ID != "" && !ok || q.Action == "restore" && !ok {
		return errors.New("当前规则不存在，请刷新后重试")
	}
	var old model.Block
	if ok {
		old = s.Blocks[j]
		if (b.Action == "" || b.Action == "block") && blockAction(b.Action) == blockAction(old.Action) {
			b.Action = old.Action
		}
	} else {
		b.ID = newBlockID(q.ID, 0)
	}
	b.Batch, b.Generation, b.EditRevision = old.Batch, old.Generation, old.EditRevision
	b.CreatedAt, b.UpdatedAt, b.CreatedBy = old.CreatedAt, old.UpdatedAt, old.CreatedBy
	if q.Action == "save" && ok {
		// 编辑表单不直接维护其他来源，不能因旧客户端未传字段而解除附加归属。
		names := old.SourceNames()
		if len(names) > 1 {
			setBlockSources(&b, append([]string{b.Source}, names[1:]...))
		}
	}
	if err := blockOptionsForRule(*s, b, old); err != nil {
		return err
	}
	for _, v := range s.Blocks {
		if v.Name == b.Name && v.View == b.View && v.ID != b.ID {
			p.stop(fmt.Sprintf("同一视图已存在 %s，不能重复添加或同时配置相反动作", v.Name))
			return nil
		}
	}
	if ok {
		s.Blocks[j] = b
	} else {
		s.Blocks = append(s.Blocks, b)
	}
	return nil
}

func setBlockSources(b *model.Block, sources []string) {
	b.Source, b.OtherSources = "", ""
	seen := map[string]bool{}
	var other []string
	for _, v := range sources {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		if b.Source == "" {
			b.Source = v
		} else {
			other = append(other, v)
		}
	}
	b.OtherSources = strings.Join(other, "\n")
}

func blockOptionEnabled(opts []model.BlockOption, name string) bool {
	return slices.ContainsFunc(opts, func(v model.BlockOption) bool { return v.Name == name && !v.Disabled })
}

func blockOptionsForRule(s model.State, b, old model.Block) error {
	if b.Category != "" && b.Category != old.Category && !blockOptionEnabled(s.EffectiveBlockCategories(), b.Category) {
		return fmt.Errorf("分类「%s」不存在或已停用", b.Category)
	}
	prior := old.SourceNames()
	for _, name := range b.SourceNames() {
		if !slices.Contains(prior, name) && !blockOptionEnabled(s.EffectiveBlockSources(), name) {
			return fmt.Errorf("来源「%s」不存在或已停用", name)
		}
	}
	return nil
}

func editBlocks(s *model.State, q blockCommand, selected map[string]bool, now int64, impact *expiryImpact) error {
	if len(selected) == 0 {
		return errors.New("请先选择屏蔽规则")
	}
	if q.Action == "expire" && (q.Days < 0 || q.Days > 3650 || q.ExpiresAt < 0 || q.ExpiresAt > 253402300799) {
		return errors.New("到期时间或延长天数无效")
	}
	out := s.Blocks[:0]
	for _, b := range s.Blocks {
		if !selected[b.ID] {
			out = append(out, b)
			continue
		}
		delete(selected, b.ID)
		switch q.Action {
		case "enable", "disable":
			b.Disabled = q.Action == "disable"
		case "delete":
			s.BlockRecycleBin = append(s.BlockRecycleBin, model.DeletedBlock{Rule: b, DeletedAt: now, DeletedBy: q.Actor})
			continue
		case "expire":
			var anchor int64
			var value *int64
			if q.Days == 0 {
				value = &q.ExpiresAt
			} else {
				anchor = q.ExpiresAt
				if anchor == 0 {
					anchor = max(1, now-now%60)
				}
			}
			var e error
			b.ExpiresAt, e = impact.adjust(b.ExpiresAt, int64(q.Days)*daySeconds, anchor, now, value)
			if e != nil {
				return e
			}
		case "edit":
			old := b
			switch q.Name {
			case "remark":
				b.Remark = q.Value
			case "owner":
				b.Owner = q.Value
			case "category":
				b.Category = q.Value
			case "source":
				names := b.SourceNames()
				if len(names) > 0 {
					names = names[1:]
				}
				setBlockSources(&b, append([]string{q.Value}, names...))
			default:
				return errors.New("不支持该批量编辑字段")
			}
			if err := blockOptionsForRule(*s, b, old); err != nil {
				return err
			}
		}
		out = append(out, b)
	}
	s.Blocks = out
	if len(selected) != 0 {
		return errors.New("部分所选规则已不存在，请刷新列表")
	}
	return nil
}

func editBlockOption(s *model.State, q blockCommand, p *blockPreview) error {
	isSource := q.Action == "source"
	options := s.EffectiveBlockCategories()
	if isSource {
		options = s.EffectiveBlockSources()
	}
	idx := slices.IndexFunc(options, func(v model.BlockOption) bool { return v.Name == q.Name })
	value := strings.TrimSpace(q.Value)
	switch q.Mode {
	case "add":
		if value == "" {
			value = strings.TrimSpace(q.Name)
		}
		if value == "" {
			return errors.New("请填写名称")
		}
		options = append(options, model.BlockOption{Name: value})
	case "enable", "disable", "rename":
		if idx < 0 {
			return errors.New("原分类或来源不存在")
		}
		if q.Mode == "rename" {
			if value == "" {
				return errors.New("请填写新名称")
			}
			if value == q.Name {
				return nil
			}
			options[idx].Name = value
			// 同步更新现有归属，批次和历史快照仍保留当时的文字。
			for i := range s.Blocks {
				b := &s.Blocks[i]
				if !isSource {
					if b.Category == q.Name {
						b.Category = value
					}
					continue
				}
				names := b.SourceNames()
				if len(names) == 0 && q.Name == "手动添加" {
					names = []string{q.Name}
				}
				if n := slices.Index(names, q.Name); n >= 0 {
					names[n] = value
					setBlockSources(b, names)
				}
			}
		} else {
			disabled := q.Mode == "disable"
			if options[idx].Disabled == disabled {
				return nil
			}
			options[idx].Disabled = disabled
		}
	default:
		return errors.New("不支持该分类或来源操作")
	}
	if isSource {
		s.BlockSources = options
	} else {
		s.BlockCategories = options
	}
	p.Changed++
	return nil
}

func blockRecyclePlan(s *model.State, q blockCommand, selected map[string]bool, now int64, p *blockPreview) error {
	if q.Action == "retention" {
		if q.RetentionDays < 1 || q.RetentionDays > 3650 {
			return errors.New("保留天数必须介于 1 至 3650")
		}
		before := s.BlockRetention()
		if before == q.RetentionDays {
			return errors.New("保留天数没有变化")
		}
		p.Cleanup = &cleanupSummary{Days: before}
		for _, d := range s.BlockRecycleBin {
			if d.DeletedAt <= now-int64(min(before, q.RetentionDays))*daySeconds {
				p.Cleanup.add(d.Rule.Name + " · " + d.Rule.View + " · " + d.Rule.ID)
			}
		}
		purgeBlockOld(s, now)
		s.BlockRetentionDays = q.RetentionDays
		p.Changed++
		purgeBlockOld(s, now)
		if n := p.Cleanup.Count; n > 0 {
			p.HighRisk = true
			p.Changed += n
			p.Warnings = append(p.Warnings, fmt.Sprintf("立即彻底清理 %d 条超过保留期限的规则", n))
		}
		return nil
	}
	if len(selected) == 0 || len(selected) > 200 {
		return errors.New("请选择 1 至 200 条回收站规则")
	}
	if len(selected) > 1 && (q.RestoreExpiry != nil || q.RestoreView != nil) {
		return errors.New("修改到期时间或视图请单独恢复")
	}
	if q.RestoreExpiry != nil && (*q.RestoreExpiry < 0 || (*q.RestoreExpiry != 0 && *q.RestoreExpiry <= now)) {
		return errors.New("请选择未来的到期时间或永久有效")
	}
	cutoff := now - int64(s.BlockRetention())*daySeconds
	kept := s.BlockRecycleBin[:0]
	for _, item := range s.BlockRecycleBin {
		b := item.Rule
		if !selected[b.ID] {
			kept = append(kept, item)
			continue
		}
		if item.DeletedAt <= cutoff {
			return errors.New("规则已超过保留期限")
		}
		delete(selected, b.ID)
		if q.Action == "purge" {
			p.HighRisk = true
			p.Changed++
			continue
		}
		if q.RestoreView != nil {
			b.View = *q.RestoreView
		} else if blockedViewReuse(s.Views, b.View, item.ViewID) {
			return errors.New("原视图已删除，请重新选择恢复视图")
		}
		if q.RestoreExpiry != nil {
			b.ExpiresAt = *q.RestoreExpiry
		}
		if b.ExpiresAt != 0 && b.ExpiresAt <= now {
			p.Warnings = append(p.Warnings, b.Name+" 已到期，恢复后仍不生效")
		}
		s.Blocks = append(s.Blocks, b)
	}
	if len(selected) > 0 {
		return errors.New("回收站规则不存在或已超过保留期限")
	}
	s.BlockRecycleBin = kept
	return nil
}
