// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// 一个事务可删除多种对象。先按对象和当前状态过滤，再按条目分页。
type Deletion struct {
	Event    string          `json:"event"`
	ID       string          `json:"id"`
	Time     int64           `json:"time"`
	Revision uint64          `json:"revision"`
	Actor    string          `json:"actor"`
	Value    json.RawMessage `json:"value"`
}

func visitDeletions(raw []byte, kind string, visit func(Deletion) bool) error {
	var event struct {
		ID, Actor string
		Time      int64
		Revision  uint64
		Changes   []struct {
			Kind          string
			Before, After json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	for _, c := range event.Changes {
		if c.Kind != kind || (len(c.After) > 0 && string(c.After) != "null") || len(c.Before) == 0 {
			continue
		}
		var obj struct{ ID string }
		if err := json.Unmarshal(c.Before, &obj); err != nil {
			return err
		}
		if obj.ID != "" && !visit(Deletion{event.ID, obj.ID, event.Time, event.Revision, event.Actor, c.Before}) {
			break
		}
	}
	return nil
}

// 复用待转存和审计两侧的现有索引。早期 routing 索引没有 @deleted 哨兵。
func (s *Store) Deletions(ctx context.Context, kind string, live map[string]bool, present bool, page int) ([]Deletion, error) {
	if page < 0 || page > 1000000 {
		return nil, errors.New("无效的删除历史页码")
	}
	table := ""
	where := " WHERE record_id='@deleted'"
	switch kind {
	case "policy", "source_rule":
		table = "policy_events"
	case "zone", "view":
		table = kind + "_events"
	case "forward", "group":
		table = "routing_events"
		where = ""
	default:
		return nil, errors.New("无效的删除历史类型")
	}
	// 只排序索引键，避免大批量审计正文进入 SQLite 排序临时表。
	query := `WITH ids AS (
  SELECT event_id,time,revision FROM pending.` + table + where + `
  UNION SELECT event_id,time,revision FROM audit.` + table + where + `
 )
 SELECT event_id FROM ids
 ORDER BY ids.revision DESC,ids.time DESC,ids.event_id DESC`
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := []Deletion{}
	seen := map[string]bool{}
	skip := (max(page, 1) - 1) * 25
	err := s.withHistory(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		fetch, err := tx.PrepareContext(ctx, `SELECT data FROM pending.outbox WHERE id=?1 UNION ALL SELECT data FROM audit.events WHERE id=?1 LIMIT 1`)
		if err != nil {
			return err
		}
		defer fetch.Close()
		for len(out) < 26 && rows.Next() {
			var raw []byte
			var id string
			if err = rows.Scan(&id); err != nil {
				return err
			}
			if err = fetch.QueryRowContext(ctx, id).Scan(&raw); err != nil {
				return err
			}
			err = visitDeletions(raw, kind, func(v Deletion) bool {
				if seen[v.ID] || live[v.ID] != present {
					return true
				}
				seen[v.ID] = true
				if skip > 0 {
					skip--
					return true
				}
				out = append(out, v)
				return len(out) < 26
			})
			if err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) DeletedValue(ctx context.Context, kind, event, id string) (json.RawMessage, error) {
	raw, err := s.historicalEvent(ctx, event)
	if err != nil {
		return nil, err
	}
	var value json.RawMessage
	err = visitDeletions(raw, kind, func(v Deletion) bool {
		if v.ID == id && v.Event == event {
			value = v.Value
			return false
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, errors.New("没有找到对应的删除记录，请检查对象类型、操作和审计保留期")
	}
	return value, nil
}
