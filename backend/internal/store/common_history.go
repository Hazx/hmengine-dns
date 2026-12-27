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

type CommonVersion struct {
	ID       string              `json:"id"`
	Time     int64               `json:"time"`
	Actor    string              `json:"actor"`
	Revision uint64              `json:"revision"`
	Action   string              `json:"action"`
	Before   *model.CommonRecord `json:"before,omitempty"`
	After    *model.CommonRecord `json:"after,omitempty"`
	Added    int                 `json:"added"`
	Removed  int                 `json:"removed"`
	Affected int                 `json:"affected"`
}

// 审计可能同时包含常用记录和域名记录，改名也可能拆成两项。只统计本条目的净变化。
func readCommonVersion(raw []byte, id string) (CommonVersion, bool, error) {
	var e struct {
		ID, Actor, Action string
		Revision          uint64
		Time              int64
		Target            string `json:"common_target"`
		Changes           []struct {
			Kind          string
			Before, After json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return CommonVersion{}, false, err
	}
	v := CommonVersion{ID: e.ID, Time: e.Time, Actor: e.Actor, Revision: e.Revision, Action: e.Action}
	type link struct {
		ID, Value string
		Common    string `json:"common_record_id"`
	}
	before, after := map[string]string{}, map[string]string{}
	for _, c := range e.Changes {
		if c.Kind != "record" && c.Kind != "common_record" {
			continue
		}
		for i, raw := range []json.RawMessage{c.Before, c.After} {
			if len(raw) == 0 {
				continue
			}
			if c.Kind == "common_record" {
				var row model.CommonRecord
				if err := json.Unmarshal(raw, &row); err != nil {
					return v, false, err
				}
				if row.ID == id {
					if i == 0 {
						v.Before = &row
					} else {
						v.After = &row
					}
				}
				continue
			}
			var r link
			if err := json.Unmarshal(raw, &r); err != nil {
				return v, false, err
			}
			if r.Common == id {
				if i == 0 {
					before[r.ID] = r.Value
				} else {
					after[r.ID] = r.Value
				}
			}
		}
	}
	for domain, old := range before {
		value, ok := after[domain]
		if !ok {
			v.Removed++
			v.Affected++
		} else if value != old {
			v.Affected++
		}
	}
	for domain := range after {
		if _, ok := before[domain]; !ok {
			v.Added++
			v.Affected++
		}
	}
	return v, v.Before != nil || v.After != nil || v.Affected > 0 || e.Target == id && e.Action == "common.merge", nil
}

// 先读待转存队列再读审计库，避免转存间隙漏读。相同操作只出现一次。
func (s *Store) CommonHistory(ctx context.Context, id string, page int) ([]CommonVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if page < 1 {
		page = 1
	}
	if page > 1000000 {
		return nil, errors.New("页码超出范围")
	}
	term, _ := json.Marshal(id)
	seen := map[string]bool{}
	history := []CommonVersion{}
	for _, source := range []struct {
		conn  *sql.DB
		query string
	}{
		{s.DB, "SELECT data FROM outbox WHERE instr(CAST(data AS TEXT),?)>0"},
		{s.Audi, "SELECT data FROM events WHERE instr(CAST(data AS TEXT),?)>0 ORDER BY time DESC,rowid DESC"},
	} {
		rows, err := source.conn.QueryContext(ctx, source.query, string(term))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				rows.Close()
				return nil, err
			}
			v, ok, err := readCommonVersion(raw, id)
			if err != nil {
				rows.Close()
				return nil, err
			}
			if ok && !seen[v.ID] {
				history = append(history, v)
				seen[v.ID] = true
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	slices.SortStableFunc(history, func(a, b CommonVersion) int {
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
	start := min(len(history), (page-1)*25)
	return history[start:min(len(history), start+26)], nil
}

func (s *Store) HistoricalCommon(ctx context.Context, event, id string, before bool) (model.CommonRecord, error) {
	var raw []byte
	err := s.DB.QueryRowContext(ctx, "SELECT data FROM outbox WHERE id=?", event).Scan(&raw)
	if err == sql.ErrNoRows {
		err = s.Audi.QueryRowContext(ctx, "SELECT data FROM events WHERE id=?", event).Scan(&raw)
	}
	if err != nil {
		return model.CommonRecord{}, errors.New("审计事件不存在或已超出保留期")
	}
	v, ok, err := readCommonVersion(raw, id)
	if err != nil {
		return model.CommonRecord{}, err
	}
	row := v.After
	if before {
		row = v.Before
	}
	if !ok || row == nil || id == "" || v.ID != event || row.ID != id {
		return model.CommonRecord{}, errors.New("该事件中没有指定的常用记录版本")
	}
	return *row, nil
}
