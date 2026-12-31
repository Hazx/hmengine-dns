// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"slices"

	"hmengine-dns/backend/internal/model"
)

func applyBlockHistory(state, prior *model.State, c *Command) {
	byID := make(map[string]model.Block, len(prior.Blocks))
	recovered := map[string]bool{}
	for _, b := range prior.Blocks {
		byID[b.ID] = b
	}
	if c.BlockAction == "undelete" || c.BlockAction == "batch_undo" {
		for _, d := range prior.BlockRecycleBin {
			byID[d.Rule.ID] = d.Rule
			recovered[d.Rule.ID] = true
		}
	}
	state.Blocks = slices.Clone(state.Blocks)
	for i := range state.Blocks {
		b := &state.Blocks[i]
		old, exists := byID[b.ID]
		if !exists {
			b.CreatedBy, b.CreatedAt, b.UpdatedAt = c.Actor, c.Time, c.Time
			b.Generation = 0
			if c.BlockAction != "" {
				b.EditRevision = prior.Revision + 1
			}
			continue
		}
		b.CreatedBy, b.CreatedAt, b.UpdatedAt = old.CreatedBy, old.CreatedAt, old.UpdatedAt
		b.Generation, b.EditRevision = old.Generation, old.EditRevision
		if *b != old || recovered[b.ID] {
			if b.Name != old.Name || b.View != old.View || (b.Action == "allow") != (old.Action == "allow") {
				b.Generation = prior.Revision + 1
			}
			if c.BlockAction != "" || old.EditRevision != 0 {
				b.EditRevision = prior.Revision + 1
			}
			b.UpdatedAt = max(b.UpdatedAt, c.Time)
		}
	}
	// 批次按提交后的真实值归档，包括服务端生成的创建者、时间和版本。即使同秒被改回原值，也不允许撤销时覆盖后来的编辑。
	if n := len(state.BlockBatches); n > 0 && (c.BlockAction == "import" || c.BlockAction == "update_source") {
		state.BlockBatches = slices.Clone(state.BlockBatches)
		last := &state.BlockBatches[n-1]
		if last.ID != c.ID {
			return
		}
		for _, b := range state.Blocks {
			byID[b.ID] = b
		}
		last.Items = slices.Clone(last.Items)
		for i := range last.Items {
			item := &last.Items[i]
			if item.After != nil {
				b := byID[item.ID]
				item.After = &b
			}
		}
	}
}
