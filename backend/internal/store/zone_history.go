// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"

	"hmengine-dns/backend/internal/model"
)

type ZoneVersion struct {
	ID       string       `json:"id"`
	Time     int64        `json:"time"`
	Actor    string       `json:"actor"`
	Revision uint64       `json:"revision"`
	Before   *model.Zone  `json:"before,omitempty"`
	After    *model.Zone  `json:"after,omitempty"`
	Deleted  []model.Zone `json:"deleted,omitempty"`
}

func decodeZoneVersion(raw []byte, id string) (ZoneVersion, error) {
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
		return ZoneVersion{}, e
	}
	out := ZoneVersion{ID: event.ID, Actor: event.Actor, Time: event.Time, Revision: event.Revision}
	for _, c := range event.Changes {
		if c.Kind != "zone" {
			continue
		}
		for i, side := range []json.RawMessage{c.Before, c.After} {
			if len(side) == 0 || string(side) == "null" {
				continue
			}
			var z model.Zone
			if e := json.Unmarshal(side, &z); e != nil {
				return out, e
			}
			z.ID = model.ZoneKey(z)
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
func (s *Store) ZoneHistory(ctx context.Context, id string, page int) ([]ZoneVersion, error) {
	out := []ZoneVersion{}
	e := s.historyPage(ctx, id, page, "zone", func(raw []byte) error {
		row, err := decodeZoneVersion(raw, id)
		if err == nil {
			out = append(out, row)
		}
		return err
	})
	return out, e
}
func (s *Store) HistoricalZone(ctx context.Context, event, id string, before bool) (model.Zone, error) {
	raw, err := s.historicalEvent(ctx, event)
	if err != nil {
		return model.Zone{}, err
	}
	v, e := decodeZoneVersion(raw, id)
	z := v.After
	if before {
		z = v.Before
	}
	if e != nil || z == nil || z.ID != id || v.ID != event {
		return model.Zone{}, errors.New("审计记录中没有该区域的指定版本")
	}
	return *z, nil
}
