// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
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

type CommonHistoryLink struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	View           string `json:"view,omitempty"`
	Type           string `json:"type"`
	Project        string `json:"project,omitempty"`
	Value          string `json:"value,omitempty"`
	CommonRecordID string `json:"common_record_id,omitempty"`
}
type CommonHistoryChange struct {
	Before *CommonHistoryLink `json:"before,omitempty"`
	After  *CommonHistoryLink `json:"after,omitempty"`
}
type CommonHistoryDetail struct {
	Changes       []CommonHistoryChange `json:"changes"`
	Both          []CommonHistoryLink   `json:"both"`
	Added         []CommonHistoryLink   `json:"added"`
	Removed       []CommonHistoryLink   `json:"removed"`
	Target        string                `json:"target"`
	Complete      bool                  `json:"complete"`
	ValuesOmitted bool                  `json:"values_omitted,omitempty"`
}

// 同一事件可能分两行保存改名前后的域名，先按记录 ID 合并再区分新增、解除及迁移。
func parseCommonEvent(raw []byte, id string) (CommonVersion, []CommonHistoryChange, string, error) {
	var event struct {
		ID, Actor, Action string
		Revision          uint64
		Time              int64
		Target            string `json:"common_target"`
		Changes           []struct {
			Kind          string
			Before, After json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return CommonVersion{}, nil, "", err
	}
	v := CommonVersion{ID: event.ID, Time: event.Time, Actor: event.Actor, Revision: event.Revision, Action: event.Action}
	byID := make(map[string]CommonHistoryChange)
	for _, ch := range event.Changes {
		if ch.Kind != "record" && ch.Kind != "common_record" {
			continue
		}
		for i, part := range []json.RawMessage{ch.Before, ch.After} {
			if len(part) == 0 || string(part) == "null" {
				continue
			}
			if ch.Kind == "common_record" {
				var item model.CommonRecord
				if err := json.Unmarshal(part, &item); err != nil {
					return v, nil, "", err
				}
				if item.ID == id {
					if i == 0 {
						v.Before = &item
					} else {
						v.After = &item
					}
				}
				continue
			}
			var link CommonHistoryLink
			if err := json.Unmarshal(part, &link); err != nil {
				return v, nil, "", err
			}
			change := byID[link.ID]
			if i == 0 {
				change.Before = &link
			} else {
				change.After = &link
			}
			byID[link.ID] = change
		}
	}
	changes := make([]CommonHistoryChange, 0)
	for _, ch := range byID {
		before := ch.Before != nil && ch.Before.CommonRecordID == id
		after := ch.After != nil && ch.After.CommonRecordID == id
		if !before && !after {
			continue
		}
		changes = append(changes, ch)
		if !before {
			v.Added++
		}
		if !after {
			v.Removed++
		}
		if !before || !after || ch.Before.Value != ch.After.Value {
			v.Affected++
		}
	}
	if v.Before == nil && v.After == nil && len(changes) == 0 && !(event.Action == "common.merge" && event.Target == id) {
		return v, nil, "", nil
	}
	return v, changes, event.Target, nil
}

func readCommonVersion(raw []byte, id string) (CommonVersion, bool, error) {
	v, changes, _, err := parseCommonEvent(raw, id)
	return v, changes != nil, err
}

func (s *Store) CommonHistory(ctx context.Context, id string, page int) ([]CommonVersion, error) {
	versions := make([]CommonVersion, 0, 26)
	err := s.historyPage(ctx, id, page, "common", func(raw []byte) error {
		v, ok, err := readCommonVersion(raw, id)
		if err != nil {
			return err
		}
		if ok {
			versions = append(versions, v)
		}
		return nil
	})
	return versions, err
}

// 同一业务版本只认当前提交链中仍能查到的操作。切换、快照、审计清理造成的
// 缺口不应被误认为“没有变更”。空关联 ID 的索引行仅用于验证区间是否完整。
const historyRange = `WITH refs AS (
    SELECT event_id,revision FROM pending.common_events WHERE record_id=?1 AND revision BETWEEN ?2 AND ?3
    UNION
    SELECT event_id,revision FROM audit.common_events WHERE record_id=?1 AND revision BETWEEN ?2 AND ?3
), retained AS (
    SELECT r.event_id,r.revision FROM refs r JOIN pending.operations op ON op.id=r.event_id AND op.revision=r.revision
    WHERE NOT EXISTS(SELECT 1 FROM pending.recovery_conflicts c WHERE c.id=r.event_id AND c.selected=1)
    AND NOT EXISTS(SELECT 1 FROM pending.audit_queue q WHERE q.id=r.event_id AND q.retries>0)
) `

func commonRecordAt(tx *sql.Tx, ctx context.Context, event string) ([]byte, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT data FROM pending.outbox WHERE id=?1
        UNION ALL SELECT data FROM audit.events WHERE id=?1 LIMIT 1`, event).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, errors.New("审计事件不存在或已超出保留期")
	}
	if err != nil {
		return nil, err
	}
	var e struct {
		ID, Actor, Result string
		Revision          uint64
	}
	if json.Unmarshal(raw, &e) != nil || e.ID != event || e.Result != "success" || e.Revision == 0 {
		return nil, errors.New("需要有效的已提交业务审计")
	}
	ok, err := branchMatches(ctx, tx, event, e.Actor, e.Revision)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("当前分支无法核实该事件，禁止据此恢复或推算历史关联")
	}
	return raw, nil
}

// 在同一个只读快照核对回执和两个库的原文。发生覆盖交接时失选分支仍可通过审计查看，不能作为恢复输入。
func branchMatches(ctx context.Context, tx *sql.Tx, id, actor string, revision uint64) (bool, error) {
	if actor == "" || id == "" || revision == 0 {
		return false, nil
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pending.operations o LEFT JOIN pending.operation_actor a ON a.id=o.id
 WHERE o.id=? AND o.revision=? AND coalesce(a.actor,?)=? AND o.hash<>''
 AND NOT EXISTS(SELECT 1 FROM pending.recovery_conflicts c WHERE c.id=o.id AND c.selected=1)
 AND NOT EXISTS(SELECT 1 FROM pending.audit_queue q WHERE q.id=o.id AND q.retries>0)
 AND NOT EXISTS(SELECT 1 FROM pending.outbox p JOIN audit.events e ON p.id=e.id WHERE p.id=o.id AND p.data<>e.data))`, id, revision, actor, actor).Scan(&ok)
	return ok, err
}

func (s *Store) historicalEvent(ctx context.Context, event string) (raw []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.withHistory(ctx, func(tx *sql.Tx) error {
		var e error
		raw, e = commonRecordAt(tx, ctx, event)
		return e
	})
	return
}

func (s *Store) CommonHistoryDetail(ctx context.Context, id, event string, current model.State, before bool) (CommonHistoryDetail, error) {
	out := CommonHistoryDetail{Both: []CommonHistoryLink{}, Removed: []CommonHistoryLink{}, Added: []CommonHistoryLink{}}
	if id == "" || event == "" {
		return out, errors.New("缺少常用记录或历史事件标识")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.withHistory(ctx, func(tx *sql.Tx) error {
		raw, err := commonRecordAt(tx, ctx, event)
		if err != nil {
			return err
		}
		target, changes, dest, err := parseCommonEvent(raw, id)
		if err != nil {
			return err
		}
		if changes == nil || target.ID != event {
			return errors.New("该事件不涉及指定的常用记录")
		}
		out.Target = dest
		out.Changes = changes
		key := func(c CommonHistoryChange) string {
			if c.Before != nil {
				return c.Before.ID
			}
			return c.After.ID
		}
		slices.SortFunc(out.Changes, func(a, b CommonHistoryChange) int { return cmp.Compare(key(a), key(b)) })
		if target.Revision == 0 || target.Revision > current.Revision {
			return nil
		}
		var count, unique int64
		var includes bool
		err = tx.QueryRowContext(ctx, historyRange+`SELECT count(*),count(DISTINCT revision),coalesce(max(event_id=?4),0)
            FROM retained`, "", target.Revision, current.Revision, event).Scan(&count, &unique, &includes)
		if err != nil {
			return err
		}
		if !includes || count != unique || uint64(unique) != current.Revision-target.Revision+1 {
			return nil
		}
		active := make(map[string]CommonHistoryLink)
		historical := make(map[string]CommonHistoryLink)
		for _, r := range current.Records {
			if r.CommonRecordID != id {
				continue
			}
			link := CommonHistoryLink{ID: r.ID, Type: r.Type, Name: r.Name, View: r.View, Project: r.Project, CommonRecordID: r.CommonRecordID, Value: r.Value}
			active[r.ID] = link
			historical[r.ID] = link
		}
		// 从查询时的快照出发，只读取本条目在目标版本之后的相关事件。
		floor := target.Revision
		if !before {
			floor++
		}
		rows, err := tx.QueryContext(ctx, historyRange+`SELECT coalesce(p.data,a.data)
            FROM retained r LEFT JOIN pending.outbox p ON r.event_id=p.id
            LEFT JOIN audit.events a ON r.event_id=a.id ORDER BY r.revision DESC`,
			id, floor, current.Revision)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err = rows.Scan(&raw); err != nil {
				return err
			}
			_, delta, _, err := parseCommonEvent(raw, id)
			if err != nil {
				return err
			}
			for _, ch := range delta {
				if ch.Before != nil && ch.Before.CommonRecordID == id {
					historical[key(ch)] = *ch.Before
				} else {
					delete(historical, key(ch))
				}
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		for k, link := range historical {
			if _, ok := active[k]; ok {
				out.Both = append(out.Both, link)
			} else {
				out.Removed = append(out.Removed, link)
			}
		}
		for k, link := range active {
			if _, ok := historical[k]; !ok {
				out.Added = append(out.Added, link)
			}
		}
		for _, set := range [][]CommonHistoryLink{out.Both, out.Added, out.Removed} {
			slices.SortFunc(set, func(a, b CommonHistoryLink) int {
				if a.Name != b.Name {
					return cmp.Compare(a.Name, b.Name)
				}
				if a.View != b.View {
					return cmp.Compare(a.View, b.View)
				}
				return cmp.Compare(a.ID, b.ID)
			})
		}
		out.Complete = true
		return nil
	})
	if err != nil {
		return out, err
	}
	// 单一事件可覆盖大量同值记录，按需省去重复值，始终为响应外层预留空间。
	size := func() int { raw, _ := json.Marshal(out); return len(raw) }
	if size() > 15<<20 {
		out.ValuesOmitted = true
		for _, set := range [][]CommonHistoryLink{out.Both, out.Added, out.Removed} {
			for i := range set {
				set[i].Value = ""
			}
		}
		for _, ch := range out.Changes {
			if ch.Before != nil {
				ch.Before.Value = ""
			}
			if ch.After != nil {
				ch.After.Value = ""
			}
		}
		if size() > 15<<20 {
			return CommonHistoryDetail{}, errors.New("历史关联明细超过 15 MB，请通过操作审计分项核对")
		}
	}
	return out, nil
}
func (s *Store) HistoricalCommon(ctx context.Context, event, id string, before bool) (model.CommonRecord, error) {
	raw, err := s.historicalEvent(ctx, event)
	if err != nil {
		return model.CommonRecord{}, err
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
