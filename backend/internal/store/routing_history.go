// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
)

// 只返回当前管理项的变更，避免把同一次事务内的其他业务数据带入历史窗口。
type RoutingVersion struct {
	ID       string          `json:"id"`
	Time     int64           `json:"time"`
	Revision uint64          `json:"revision"`
	Actor    string          `json:"actor"`
	Before   json.RawMessage `json:"before,omitempty"`
	After    json.RawMessage `json:"after,omitempty"`
}

func (s *Store) RoutingHistory(ctx context.Context, kind, id string, page int) ([]RoutingVersion, error) {
	out := []RoutingVersion{}
	err := s.historyPage(ctx, id, page, "routing", func(raw []byte) error {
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
		for _, ch := range event.Changes {
			if ch.Kind != kind {
				continue
			}
			if kind != "bootstrap_dns" {
				var v struct{ ID string }
				item := ch.After
				if len(item) == 0 || string(item) == "null" {
					item = ch.Before
				}
				if err := json.Unmarshal(item, &v); err != nil {
					return err
				}
				if v.ID != id {
					continue
				}
			}
			out = append(out, RoutingVersion{event.ID, event.Time, event.Revision, event.Actor, ch.Before, ch.After})
		}
		return nil
	})
	return out, err
}
