// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"hmengine-dns/backend/internal/model"
)

type RecordVersion struct {
	ID       string        `json:"id"`
	Time     int64         `json:"time"`
	Revision uint64        `json:"revision"`
	Actor    string        `json:"actor"`
	Before   *model.Record `json:"before,omitempty"`
	After    *model.Record `json:"after,omitempty"`
}

// 先读待转存事件，再读审计库。转存中的同一事件按操作 ID 去重。
// 旧版审计会把改名拆成删除和新增，按记录本身的 ID 还原同一笔变更。
func (s *Store) RecordHistory(ctx context.Context, id string, page int) ([]RecordVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	encoded, _ := json.Marshal(id)
	versions := []RecordVersion{}
	seen := map[string]bool{}
	for _, db := range []struct {
		outbox bool
		query  string
	}{
		{true, "SELECT data FROM outbox WHERE instr(CAST(data AS TEXT),?)>0"},
		{false, "SELECT data FROM events WHERE instr(CAST(data AS TEXT),?)>0 ORDER BY time DESC,rowid DESC"},
	} {
		conn := s.Audi
		if db.outbox {
			conn = s.DB
		}
		rows, err := conn.QueryContext(ctx, db.query, string(encoded))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				rows.Close()
				return nil, err
			}
			v, err := readVersion(raw, id)
			if err != nil {
				rows.Close()
				return nil, err
			}
			if seen[v.ID] {
				continue
			}
			if v.Before != nil || v.After != nil {
				versions = append(versions, v)
				seen[v.ID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	slices.SortStableFunc(versions, func(a, b RecordVersion) int {
		if a.Time != b.Time {
			if a.Time > b.Time {
				return -1
			}
			return 1
		}
		if a.Revision > b.Revision {
			return -1
		}
		if a.Revision < b.Revision {
			return 1
		}
		return 0
	})
	start := (max(1, min(page, len(versions)/25+1)) - 1) * 25
	return versions[start:min(len(versions), start+26)], nil
}

// 单条恢复从审计原文读取，客户端只指定事件、记录和变更侧。
func (s *Store) HistoricalRecord(ctx context.Context, event, id string, before bool) (model.Record, error) {
	var raw []byte
	err := s.DB.QueryRowContext(ctx, "SELECT data FROM outbox WHERE id=?", event).Scan(&raw)
	if err == sql.ErrNoRows {
		err = s.Audi.QueryRowContext(ctx, "SELECT data FROM events WHERE id=?", event).Scan(&raw)
	}
	if err != nil {
		return model.Record{}, errors.New("审计事件不存在或已超出保留期")
	}
	v, err := readVersion(raw, id)
	if err != nil {
		return model.Record{}, err
	}
	record := v.After
	if before {
		record = v.Before
	}
	if record == nil || record.ID != id || v.ID != event {
		return model.Record{}, errors.New("审计事件中没有该记录的指定版本")
	}
	return *record, nil
}

func readVersion(raw []byte, id string) (RecordVersion, error) {
	var e struct {
		ID, Actor string
		Time      int64
		Revision  uint64
		Changes   []struct {
			Kind          string
			Before, After json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return RecordVersion{}, err
	}
	v := RecordVersion{ID: e.ID, Time: e.Time, Actor: e.Actor, Revision: e.Revision}
	for _, ch := range e.Changes {
		if ch.Kind != "record" {
			continue
		}
		for i, value := range []json.RawMessage{ch.Before, ch.After} {
			var record model.Record
			if len(value) == 0 || json.Unmarshal(value, &record) != nil || record.ID != id {
				continue
			}
			if i == 0 {
				v.Before = &record
			} else {
				v.After = &record
			}
		}
	}
	return v, nil
}
