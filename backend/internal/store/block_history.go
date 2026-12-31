// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hmengine-dns/backend/internal/model"
)

type BlockVersion struct {
	ID       string       `json:"id"`
	Time     int64        `json:"time"`
	Actor    string       `json:"actor"`
	Revision uint64       `json:"revision"`
	Action   string       `json:"action"`
	Before   *model.Block `json:"before,omitempty"`
	After    *model.Block `json:"after,omitempty"`
	Affected int          `json:"affected"`
}

func readBlockVersion(raw []byte, id string) (BlockVersion, error) {
	var event struct {
		ID, Actor, Action string
		Time              int64
		Revision          uint64
		Affected          int `json:"affected_records"`
		Changes           []struct {
			Kind          string
			Before, After json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return BlockVersion{}, err
	}
	v := BlockVersion{ID: event.ID, Actor: event.Actor, Action: event.Action, Time: event.Time, Revision: event.Revision, Affected: event.Affected}
	for _, c := range event.Changes {
		if c.Kind != "block" {
			continue
		}
		for i, part := range []json.RawMessage{c.Before, c.After} {
			if len(part) == 0 || string(part) == "null" {
				continue
			}
			var b model.Block
			if err := json.Unmarshal(part, &b); err != nil {
				return BlockVersion{}, err
			}
			if b.ID != id {
				continue
			}
			if i == 0 {
				v.Before = &b
			} else {
				v.After = &b
			}
		}
		if v.Before != nil || v.After != nil {
			break
		}
	}
	return v, nil
}

func (s *Store) BlockHistory(ctx context.Context, id string, page int) ([]BlockVersion, error) {
	out := make([]BlockVersion, 0, 26)
	err := s.historyPage(ctx, id, page, "block", func(raw []byte) error {
		v, err := readBlockVersion(raw, id)
		if err == nil && (v.Before != nil || v.After != nil) {
			out = append(out, v)
		}
		return err
	})
	return out, err
}

func (s *Store) HistoricalBlock(ctx context.Context, event, id string, before bool) (model.Block, error) {
	if id == "" || event == "" {
		return model.Block{}, errors.New("缺少规则或审计事件标识")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result model.Block
	err := s.withHistory(ctx, func(tx *sql.Tx) error {
		raw, err := commonRecordAt(tx, ctx, event)
		if err != nil {
			return err
		}
		v, err := readBlockVersion(raw, id)
		if err != nil {
			return err
		}
		row := v.After
		if before {
			row = v.Before
		}
		if row == nil || v.ID != event || row.ID != id {
			return errors.New("该事件没有指定的屏蔽规则版本")
		}
		result = *row
		return nil
	})
	return result, err
}
