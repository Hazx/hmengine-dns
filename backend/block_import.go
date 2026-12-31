// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"hmengine-dns/backend/internal/model"
)

// 保留原始 JSON，明确区分未提供、空字符串、false 与 0。
// 外部 ID、创建时间、操作者、统计代次和批次一律不进入写入依据。
type blockImport struct {
	Mode    string            `json:"mode"`
	Source  string            `json:"source,omitempty"`
	Removed string            `json:"removed,omitempty"`
	Rows    []json.RawMessage `json:"rows"`
	Exclude []int             `json:"exclude,omitempty"`
}
type blockImportRow struct {
	Line     int          `json:"line"`
	Kind     string       `json:"kind"`
	Before   *model.Block `json:"before,omitempty"`
	After    *model.Block `json:"after,omitempty"`
	Message  string       `json:"message,omitempty"`
	Excluded bool         `json:"excluded,omitempty"`
}

type blockFields struct {
	Name         string  `json:"name"`
	View         string  `json:"view"`
	Error        string  `json:"error"`
	Action       *string `json:"action"`
	Disabled     *bool   `json:"disabled"`
	ExpiresAt    *int64  `json:"expires_at"`
	Category     *string `json:"category"`
	Owner        *string `json:"owner"`
	Source       *string `json:"source"`
	SourceID     *string `json:"source_id"`
	OtherSources *string `json:"other_sources"`
	Remark       *string `json:"remark"`
}

func mergeBlockField[T any](dest *T, input *T, replace bool) {
	if input != nil {
		*dest = *input
	} else if replace {
		var zero T
		*dest = zero
	}
}

func mergeBlockFields(b model.Block, r blockFields, mode, source string) (model.Block, error) {
	if mode == "add" && b.ID != "" {
		return b, nil
	}
	replace := mode == "replace"
	original := b
	if b.ID == "" || mode == "explicit" || replace {
		mergeBlockField(&b.Disabled, r.Disabled, replace)
		mergeBlockField(&b.Action, r.Action, replace)
		mergeBlockField(&b.ExpiresAt, r.ExpiresAt, replace)
		mergeBlockField(&b.Remark, r.Remark, replace)
		mergeBlockField(&b.Owner, r.Owner, replace)
		mergeBlockField(&b.Category, r.Category, replace)
		if source == "" {
			mergeBlockField(&b.Source, r.Source, replace)
			mergeBlockField(&b.OtherSources, r.OtherSources, replace)
		}
		if source == "" || b.Source == "" || source == b.Source {
			mergeBlockField(&b.SourceID, r.SourceID, replace)
		}
	}
	b.Name, b.View = r.Name, r.View
	if original.ID != "" && blockAction(b.Action) == blockAction(original.Action) {
		b.Action = original.Action
	}
	if source != "" {
		// 旧规则没有归属时视为手动来源，名单下架不能连带移除手动规则。
		names := b.SourceNames()
		if original.ID != "" && len(names) == 0 {
			names = []string{"手动添加"}
		}
		if original.ID != "" && blockAction(b.Action) != blockAction(original.Action) && len(names) > 0 && !slices.Contains(names, source) {
			return b, errors.New("不能通过新增来源覆盖已有规则的相反动作")
		}
		setBlockSources(&b, append(names, source))
	}
	return b, nil
}

func importBlocks(s *model.State, q blockCommand, now int64, p *blockPreview) error {
	f := q.Import
	if f == nil || len(f.Rows) == 0 || len(f.Rows) > 100000 {
		return errors.New("请提供 1 至 100000 行屏蔽规则")
	}
	switch f.Mode {
	case "", "add", "preserve", "explicit", "replace":
	default:
		return errors.New("请选择有效导入模式")
	}
	switch f.Removed {
	case "", "keep", "disable", "delete":
	default:
		return errors.New("请选择有效的移除方式")
	}
	if q.Action == "update_source" && f.Source == "" {
		return errors.New("更新名单请明确指定来源")
	}
	if f.Source != "" && !blockOptionEnabled(s.EffectiveBlockSources(), f.Source) {
		return errors.New("所选来源不存在或已停用")
	}
	excluded := make(map[int]bool, len(f.Exclude))
	for _, line := range f.Exclude {
		if line < 1 || line > len(f.Rows) {
			return errors.New("排除行号超出导入内容")
		}
		excluded[line] = true
	}
	type key struct{ name, view string }
	byKey := make(map[key]int, len(s.Blocks))
	for i, b := range s.Blocks {
		byKey[key{b.Name, b.View}] = i
	}
	views := map[string]bool{"": true}
	for _, v := range s.Views {
		views[v.Name] = true
	}
	seen := make(map[key]int, len(f.Rows))
	incoming := make(map[key]bool, len(f.Rows))
	valid := 0
	unverifiable := false
	for i, raw := range f.Rows {
		line := i + 1
		row := blockImportRow{Line: line, Excluded: excluded[line]}
		invalid := func(kind, message string) {
			row.Kind, row.Message = kind, message
			p.Items = append(p.Items, row)
			if !row.Excluded {
				p.Blocked = true
			}
		}
		var input blockFields
		if err := json.Unmarshal(raw, &input); err != nil {
			// 类型不匹配也可能只在非主键字段。单独尝试提取域名和视图，
			// 若仍无法可靠识别，保留本来源缺失项，等待完整名单。
			if row.Excluded {
				var identity struct{ Name, View string }
				if err := json.Unmarshal(raw, &identity); err != nil {
					unverifiable = true
				} else if name, err := model.BlockName(identity.Name); err != nil || !views[identity.View] {
					unverifiable = true
				} else {
					incoming[key{name, identity.View}] = true
				}
			}
			invalid("invalid", "字段类型错误，请核对启停状态、到期时间和文本")
			continue
		}
		row.After = &model.Block{Name: input.Name, View: input.View}
		name, err := model.BlockName(input.Name)
		if row.Excluded && (err != nil || !views[input.View]) {
			unverifiable = true
		}
		if err != nil {
			if input.Error != "" {
				invalid("invalid", input.Error)
			} else {
				invalid("invalid", err.Error())
			}
			continue
		}
		input.Name, row.After.Name = name, name
		k := key{name, input.View}
		// 排除的条目也不是“新版移除”。原有规则不得因选择跳过而被删除。
		incoming[k] = true
		if input.Error != "" {
			invalid("invalid", input.Error)
			continue
		}
		if first, ok := seen[k]; ok {
			invalid("duplicate", fmt.Sprintf("与第 %d 行的规范化域名及视图重复", first))
			continue
		}
		var before model.Block
		pos, exists := byKey[k]
		if exists {
			before = s.Blocks[pos]
			row.Before = &before
		}
		if input.Action != nil && *input.Action != "" && *input.Action != "allow" && *input.Action != "block" {
			invalid("invalid", "不支持的规则动作")
			continue
		}
		if input.Action != nil && *input.Action == "allow" && strings.HasPrefix(name, "*") {
			invalid("invalid", "放行例外仅允许精确域名")
			continue
		}
		b, err := mergeBlockFields(before, input, f.Mode, f.Source)
		if err != nil {
			invalid("invalid", err.Error())
			continue
		}
		if !exists {
			b.ID = newBlockID(q.ID, line)
		}
		row.After = &b
		if q.Action == "update_source" && exists && before.Disabled {
			b.Disabled = true
			row.Message = "保留本地停用状态"
		}
		if err = model.NormalizeBlock(&b, views); err != nil {
			invalid("invalid", err.Error())
			continue
		}
		if err = blockOptionsForRule(*s, b, before); err != nil {
			invalid("invalid", err.Error())
			continue
		}
		switch {
		case !exists:
			row.Kind = "add"
		case b != before:
			row.Kind = "update"
		default:
			row.Kind = "unchanged"
			if f.Mode == "add" {
				row.Message = "已有同键规则，仅新增模式跳过"
			}
			if input.Action != nil && blockAction(*input.Action) != blockAction(before.Action) {
				row.Message = "已有不同动作，保留本地规则"
			}
		}
		if !row.Excluded {
			// 前面的同键无效行不能抢占后续第一条有效规则。
			seen[k] = line
			valid++
			if row.Kind != "unchanged" {
				b.Batch = q.ID
				if exists {
					s.Blocks[pos] = b
				} else {
					s.Blocks = append(s.Blocks, b)
				}
			}
		}
		p.Items = append(p.Items, row)
	}
	if p.Blocked {
		p.Warnings = append(p.Warnings, "请先修正或明确排除无效及重复行，规则不会部分导入")
	}
	if q.Action != "update_source" {
		return nil
	}
	if valid == 0 {
		p.stop("没有可用的新名单条目，不能执行来源移除")
		return nil
	}
	if unverifiable && f.Removed != "" && f.Removed != "keep" {
		p.Warnings = append(p.Warnings, "已排除的行中存在无法识别的域名或视图，保留本次名单中缺失的原有规则")
	}
	kept := s.Blocks[:0]
	for _, b := range s.Blocks {
		names := b.SourceNames()
		idx := slices.Index(names, f.Source)
		if idx < 0 || incoming[key{b.Name, b.View}] {
			kept = append(kept, b)
			continue
		}
		prev := b
		row := blockImportRow{Kind: "removed", Before: &prev, After: &b, Message: "新版已移除，保留原规则"}
		switch {
		case unverifiable || f.Removed == "" || f.Removed == "keep":
		case len(names) > 1:
			setBlockSources(&b, slices.Delete(names, idx, idx+1))
			if idx == 0 {
				b.SourceID = ""
			}
			b.Batch = q.ID
			row.Message = "仅解除当前来源，其他来源继续保留"
		case f.Removed == "delete":
			row.After = nil
			row.Message = "移入回收站"
			s.BlockRecycleBin = append(s.BlockRecycleBin, model.DeletedBlock{Rule: prev, DeletedAt: now, DeletedBy: q.Actor})
		case f.Removed == "disable":
			if !b.Disabled {
				b.Disabled = true
				b.Batch = q.ID
			}
			row.Message = "停用规则"
		}
		if row.After != nil {
			kept = append(kept, b)
		}
		p.Items = append(p.Items, row)
	}
	s.Blocks = kept
	return nil
}

func summarizeBlockBatch(p blockPreview, q blockCommand, now int64) model.BlockBatch {
	batch := model.BlockBatch{ID: q.ID, Actor: q.Actor, Time: now, Source: q.Import.Source, Items: slices.Clone(p.Changes)}
	// 不让一条批次差异持有整个旧业务快照的底层数组。
	for i := range batch.Items {
		item := &batch.Items[i]
		if item.Before != nil {
			before := *item.Before
			item.Before = &before
		}
		if item.After != nil {
			after := *item.After
			item.After = &after
		}
	}
	for _, row := range p.Items {
		switch {
		case row.Excluded:
			batch.Skipped++
		case row.Kind == "add":
			batch.Added++
		case row.Kind == "update":
			batch.Updated++
		case row.Kind == "removed":
			batch.Removed++
		case row.Kind == "unchanged":
			batch.Unchanged++
		}
	}
	return batch
}

// 撤销仅还原当时实际写入、且从此未被改动的行。名称占用、批次后发生编辑、
// 回收站证据已过期均需显式跳过。遇到问题默认整批阻止，绝不静默回滚部分条目。
func changeBlockBatch(s *model.State, q blockCommand, now int64, p *blockPreview, pos map[string]int) error {
	n := slices.IndexFunc(s.BlockBatches, func(v model.BlockBatch) bool { return v.ID == q.Target })
	if n < 0 || q.Target == "" {
		return errors.New("导入批次不存在")
	}
	batch := &s.BlockBatches[n]
	if q.Action == "batch_purge" {
		s.BlockBatches = slices.Delete(s.BlockBatches, n, n+1)
		p.Changed++
		p.HighRisk = true
		p.Warnings = append(p.Warnings, "仅删除批次归档，现有规则保持不变，将无法再撤销此批次")
		return nil
	}
	if batch.UndoneAt != 0 {
		return errors.New("该批次已撤销")
	}
	undo := q.Action == "batch_undo"
	if !undo {
		batch.Items = slices.Clone(batch.Items)
	}
	archived := make(map[string]model.DeletedBlock, len(s.BlockRecycleBin))
	for _, d := range s.BlockRecycleBin {
		archived[d.Rule.ID] = d
	}
	occupied := map[[2]string]string{}
	for _, b := range s.Blocks {
		occupied[[2]string{b.Name, b.View}] = b.ID
	}
	remove, restore := map[string]bool{}, map[string]bool{}
	conflicts := 0
	for i, item := range batch.Items {
		j, ok := pos[item.ID]
		conflict := func(reason string) {
			conflicts++
			row := blockImportRow{Line: i + 1, Kind: "conflict", Before: item.After, After: item.Before, Message: reason, Excluded: q.Mode == "skip"}
			p.Items = append(p.Items, row)
		}
		if item.After == nil {
			if !undo {
				continue
			}
			d, found := archived[item.ID]
			if ok || !found || d.Rule != *item.Before || d.DeletedAt != batch.Time || d.DeletedBy != batch.Actor || d.DeletedAt <= now-int64(s.BlockRetention())*daySeconds {
				conflict("删除快照已变化或过期")
				continue
			}
			if blockedViewReuse(s.Views, d.Rule.View, d.ViewID) {
				return errors.New("原视图已删除，无法按同名视图撤销")
			}
			if occupied[[2]string{d.Rule.Name, d.Rule.View}] != "" {
				conflict("同一视图的域名已被占用")
				continue
			}
			restore[d.Rule.ID] = true
			s.Blocks = append(s.Blocks, d.Rule)
			continue
		}
		// 允许本批次主动切换启停，同时复核所有非切换字段，避免覆盖来自旧客户端的编辑。
		expected := *item.After
		if ok && item.ToggleRevision != 0 {
			expected.EditRevision = item.ToggleRevision
			expected.Disabled = s.Blocks[j].Disabled
			expected.UpdatedAt = s.Blocks[j].UpdatedAt
		}
		if !ok || s.Blocks[j] != expected {
			conflict("批次后规则被修改或删除")
			continue
		}
		if !undo {
			if disabled := q.Action == "batch_disable"; s.Blocks[j].Disabled != disabled {
				s.Blocks[j].Disabled = disabled
				batch.Items[i].ToggleRevision = s.Revision + 1
			}
			continue
		}
		if item.Before == nil {
			remove[item.ID] = true
			s.BlockRecycleBin = append(s.BlockRecycleBin, model.DeletedBlock{Rule: s.Blocks[j], DeletedBy: q.Actor, DeletedAt: now})
			continue
		}
		old := *item.Before
		if occupant := occupied[[2]string{old.Name, old.View}]; occupant != "" && occupant != old.ID {
			conflict("原域名和视图已被占用")
			continue
		}
		s.Blocks[j] = old
	}
	if conflicts > 0 {
		if q.Mode != "skip" {
			p.stop(fmt.Sprintf("发现 %d 条冲突，请明确选择跳过冲突后重新预览", conflicts))
			return nil
		}
		p.Warnings = append(p.Warnings, fmt.Sprintf("明确跳过 %d 条冲突，保留后续修改", conflicts))
	}
	if undo && len(batch.Items) > conflicts {
		s.Blocks = slices.DeleteFunc(s.Blocks, func(b model.Block) bool { return remove[b.ID] })
		s.BlockRecycleBin = slices.DeleteFunc(s.BlockRecycleBin, func(d model.DeletedBlock) bool { return restore[d.Rule.ID] })
		batch.UndoneAt = now
	}
	return nil
}
