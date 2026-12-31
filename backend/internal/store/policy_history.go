// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"

	"hmengine-dns/backend/internal/model"
)

type PolicyVersion struct {
	ID       string         `json:"id"`
	Time     int64          `json:"time"`
	Actor    string         `json:"actor"`
	Revision uint64         `json:"revision"`
	Before   *model.Policy  `json:"before,omitempty"`
	After    *model.Policy  `json:"after,omitempty"`
	Deleted  []model.Policy `json:"deleted,omitempty"`
}

func decodePolicyVersion(raw []byte, id string) (PolicyVersion, error) {
	var event struct {
		ID, Actor string
		Time      int64
		Revision  uint64
		Changes   []struct {
			Kind          string
			Before, After json.RawMessage
		}
	}
	if e := json.Unmarshal(raw, &event); e != nil {
		return PolicyVersion{}, e
	}
	out := PolicyVersion{ID: event.ID, Actor: event.Actor, Time: event.Time, Revision: event.Revision}
	for _, c := range event.Changes {
		if c.Kind != "policy" && c.Kind != "source_rule" && c.Kind != "source_default" {
			continue
		}
		for i, side := range []json.RawMessage{c.Before, c.After} {
			if len(side) == 0 || string(side) == "null" {
				continue
			}
			var z model.Policy
			if e := json.Unmarshal(side, &z); e != nil {
				return out, e
			}

			if id == "@deleted" && i == 0 && (len(c.After) == 0 || string(c.After) == "null") {
				out.Deleted = append(out.Deleted, z)
			}
			if z.ID != id {
				continue
			}
			if i == 0 {
				out.Before = &z
			} else {
				out.After = &z
			}
		}
	}
	return out, nil
}
func (s *Store) PolicyHistory(ctx context.Context, id string, page int) ([]PolicyVersion, error) {
	out := []PolicyVersion{}
	e := s.historyPage(ctx, id, page, "policy", func(raw []byte) error {
		row, err := decodePolicyVersion(raw, id)
		if err == nil {
			out = append(out, row)
		}
		return err
	})
	return out, e
}
func (s *Store) HistoricalPolicy(ctx context.Context, event, id string, before bool) (model.Policy, error) {
	raw, err := s.historicalEvent(ctx, event)
	if err != nil {
		return model.Policy{}, err
	}
	v, e := decodePolicyVersion(raw, id)
	z := v.After
	if before {
		z = v.Before
	}
	if e != nil || z == nil || z.ID != id || v.ID != event {
		return model.Policy{}, errors.New("审计记录中没有该访问策略的指定版本")
	}
	return *z, nil
}
