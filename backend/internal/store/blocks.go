// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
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

// 业务状态在复制和备份时保持整体，在本地按同一事务拆分存储。
func persistState(tx *sql.Tx, state model.State, previous *model.State) error {
	blocks, common := state.Blocks, state.CommonRecords
	state.Blocks, state.CommonRecords = nil, nil
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO state(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", raw); err != nil {
		return err
	}
	if err := persistRows(tx, "common_records", common, previous.CommonRecords, func(c model.CommonRecord) string { return c.ID }); err != nil {
		return err
	}
	return persistRows(tx, "domain_blocks", blocks, previous.Blocks, func(b model.Block) string { return b.ID })
}

// 表名只取自上面的固定常量。仅更新受影响的行，保留复制快照的行序。
func persistRows[T comparable](tx *sql.Tx, table string, blocks, previous []T, id func(T) string) error {
	if slices.Equal(blocks, previous) {
		return nil
	}
	// position 是有序的行号，无需连续。删除后保留空位，普通新增让 SQLite 追加，
	// 编辑只更新 data。只有显式重排或快照替换，才需要重新追加顺序改变的后缀。
	prior := make(map[string]int, len(previous))
	for i, b := range previous {
		prior[id(b)] = i
	}
	next, last := 0, -1
	for next < len(blocks) {
		k := id(blocks[next])
		i, ok := prior[k]
		if !ok || i <= last {
			break
		}
		if previous[i] != blocks[next] {
			raw, err := json.Marshal(blocks[next])
			if err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE "+table+" SET data=? WHERE id=?", raw, k); err != nil {
				return err
			}
		}
		delete(prior, k)
		last = i
		next++
	}
	if len(prior) > 0 {
		remove, err := tx.Prepare("DELETE FROM " + table + " WHERE id=?")
		if err != nil {
			return err
		}
		defer remove.Close()
		for k := range prior {
			if _, err = remove.Exec(k); err != nil {
				return err
			}
		}
	}
	if next == len(blocks) {
		return nil
	}
	insert, err := tx.Prepare("INSERT INTO " + table + "(id,data) VALUES(?,?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	for _, b := range blocks[next:] {
		raw, err := json.Marshal(b)
		if err != nil {
			return err
		}
		if _, err = insert.Exec(id(b), raw); err != nil {
			return err
		}
	}
	return nil
}

func loadLists(db *sql.DB, state *model.State) error {
	if err := loadRows(db, "SELECT data FROM common_records ORDER BY position", &state.CommonRecords); err != nil {
		return err
	}
	return loadRows(db, "SELECT data FROM domain_blocks ORDER BY position", &state.Blocks)
}
func loadRows[T any](db *sql.DB, query string, list *[]T) error {
	rows, err := db.Query(query)
	if err != nil {
		return err
	}
	defer rows.Close()
	*list = nil
	for rows.Next() {
		var raw []byte
		var rule T
		if err = rows.Scan(&raw); err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &rule); err != nil {
			return err
		}
		*list = append(*list, rule)
	}
	return rows.Err()
}
