package store

import (
	"database/sql"
	"encoding/json"
	"slices"

	"hmengine-dns/backend/internal/model"
)

func applyBlockHistory(state *model.State, previous []model.Block, actor string, at int64) {
	byID := make(map[string]model.Block, len(previous))
	for _, b := range previous {
		byID[b.ID] = b
	}
	state.Blocks = slices.Clone(state.Blocks)
	for i := range state.Blocks {
		b := &state.Blocks[i]
		old, exists := byID[b.ID]
		if !exists {
			b.CreatedBy, b.CreatedAt, b.UpdatedAt = actor, at, at
			continue
		}
		b.CreatedBy, b.CreatedAt, b.UpdatedAt = old.CreatedBy, old.CreatedAt, old.UpdatedAt
		if *b != old && at > b.UpdatedAt {
			b.UpdatedAt = at
		}
	}
}

// 业务状态在复制和备份时保持整体，在本地按同一事务拆分存储。
func persistState(tx *sql.Tx, state model.State, previous []model.Block) error {
	blocks := state.Blocks
	state.Blocks = nil
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO state(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", raw); err != nil {
		return err
	}
	// 新增、改备注、启停等常见操作仅更新受影响的行，保留复制快照的行序。
	first := 0
	for first < len(blocks) && first < len(previous) && blocks[first] == previous[first] {
		first++
	}
	if first == len(previous) && first == len(blocks) {
		return nil
	}
	// 记录被删除或重排后，先释放发生位移的 ID，避免唯一键相撞。
	shifted := min(len(previous), len(blocks))
	for n := first; n < shifted; n++ {
		if previous[n].ID != blocks[n].ID {
			shifted = n
			break
		}
	}
	if shifted < len(previous) {
		if _, err = tx.Exec("DELETE FROM domain_blocks WHERE position>=?", shifted); err != nil {
			return err
		}
	}
	insert, err := tx.Prepare("INSERT INTO domain_blocks(position,id,data) VALUES(?,?,?) ON CONFLICT(position) DO UPDATE SET data=excluded.data")
	if err != nil {
		return err
	}
	defer insert.Close()
	for n := first; n < len(blocks); n++ {
		if n < shifted && blocks[n] == previous[n] {
			continue
		}
		b := blocks[n]
		raw, err = json.Marshal(b)
		if err != nil {
			return err
		}
		if _, err = insert.Exec(n, b.ID, raw); err != nil {
			return err
		}
	}
	return nil
}

func loadBlocks(db *sql.DB, state *model.State) error {
	rows, err := db.Query("SELECT data FROM domain_blocks ORDER BY position")
	if err != nil {
		return err
	}
	defer rows.Close()
	state.Blocks = nil
	for rows.Next() {
		var raw []byte
		var rule model.Block
		if err = rows.Scan(&raw); err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &rule); err != nil {
			return err
		}
		state.Blocks = append(state.Blocks, rule)
	}
	return rows.Err()
}
