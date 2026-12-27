// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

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
