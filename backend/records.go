// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

const weekSeconds = 7 * 86400

type recordFilter struct {
	Zone                                                                   string `json:"zone,omitempty"`
	ID                                                                     string
	Types                                                                  []string
	View, Owner, Project, CreatedBy                                        *string
	Force, Linked                                                          *bool
	Status, Expiry                                                         string
	CreatedFrom, CreatedTo, UpdatedFrom, UpdatedTo, ExpiresFrom, ExpiresTo int64
}
type recordRequest struct {
	ExtendSeconds                 int64   `json:"extend_seconds,omitempty"`
	CopyFrom                      string  `json:"copy_from,omitempty"`
	PTRMode                       string  `json:"ptr_mode,omitempty"`
	PTRNetwork                    string  `json:"ptr_network,omitempty"`
	CommonAction                  string  `json:"common_action,omitempty"`
	RestoreView                   *string `json:"restore_view,omitempty"`
	Mode, Search, Sort, Direction string
	Event                         string
	Before                        bool
	Filter                        recordFilter
	Page, Size                    int
	IDs                           []string
	ID, Actor, Action, Token      string
	Expected                      uint64
	Record                        model.Record
	Type, From, To, Text          string
	All                           bool
	TTL                           *uint32
	Expires                       *int64
	Days                          int
	Anchor                        int64
	Import                        *model.RecordImport
	Latest                        bool     `json:"latest,omitempty"`
	Scope                         string   `json:"scope,omitempty"`
	DisableExpired                []string `json:"disable_expired,omitempty"`
	RetentionDays                 int      `json:"retention_days,omitempty"`
	Detached                      bool     `json:"detached,omitempty"`
	Fingerprint                   string   `json:"fingerprint,omitempty"`
}

func recordStatus(r model.Record, now int64) string {
	switch {
	case r.Disabled:
		return "disabled"
	case r.ExpiresAt == 0:
		return "enabled"
	case r.ExpiresAt <= now:
		return "expired"
	case r.ExpiresAt <= now+weekSeconds:
		return "soon"
	default:
		return "enabled"
	}
}
func (f recordFilter) matches(r model.Record, status string) bool {
	same := func(v *string, s string) bool { return v == nil || *v == s }
	between := func(t, a, b int64) bool { return (a == 0 && b == 0) || t > 0 && t >= a && (b == 0 || t <= b) }
	return (f.ID == "" || f.ID == r.ID) && (len(f.Types) == 0 || slices.Contains(f.Types, r.Type)) && same(f.View, r.View) && same(f.Owner, r.Owner) && same(f.Project, r.Project) && same(f.CreatedBy, r.CreatedBy) &&
		(f.Force == nil || *f.Force == r.ForceResolve) && (f.Linked == nil || *f.Linked == (r.CommonRecordID != "")) &&
		(f.Status == "" || status == f.Status || f.Status == "enabled" && status == "soon") &&
		(f.Expiry != "permanent" || r.ExpiresAt == 0) && between(r.CreatedAt, f.CreatedFrom, f.CreatedTo) && between(r.UpdatedAt, f.UpdatedFrom, f.UpdatedTo) && between(r.ExpiresAt, f.ExpiresFrom, f.ExpiresTo)
}
func recordMatcher(raw string) (func(model.Record) bool, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	prefix, term, found := strings.Cut(raw, ":")
	if !found {
		prefix = ""
	}
	term = strings.TrimSpace(term)
	switch prefix {
	case "ip":
		if strings.Contains(term, "/") {
			p, e := netip.ParsePrefix(term)
			if e != nil {
				return nil, errors.New("请输入有效的 IPv4 或 IPv6 网段")
			}
			return func(r model.Record) bool {
				a, e := netip.ParseAddr(r.Value)
				return (r.Type == "A" || r.Type == "AAAA") && e == nil && p.Contains(a)
			}, nil
		}
		ip, e := netip.ParseAddr(term)
		if e != nil {
			return nil, errors.New("请输入有效的 IP 地址或 CIDR 网段")
		}
		return func(r model.Record) bool {
			a, e := netip.ParseAddr(r.Value)
			return (r.Type == "A" || r.Type == "AAAA") && e == nil && ip == a
		}, nil
	case "domain":
		name := model.Name(term)
		return func(r model.Record) bool { return r.Name == name }, nil
	case "owner":
		return func(r model.Record) bool { return strings.EqualFold(r.Owner, term) }, nil
	case "project":
		return func(r model.Record) bool { return strings.EqualFold(r.Project, term) }, nil
	}
	return func(r model.Record) bool {
		if raw == "" {
			return true
		}
		for _, v := range []string{r.Name, r.Value, r.View, r.Type, r.Owner, r.Project, r.Remark, r.CreatedBy} {
			if strings.Contains(strings.ToLower(v), raw) {
				return true
			}
		}
		return false
	}, nil
}
func sortPage(rows []*model.Record, key, dir string, now int64) {
	col := collate.New(language.Chinese, collate.Numeric, collate.IgnoreCase)
	field := func(r *model.Record) string {
		switch key {
		case "name":
			return r.Name
		case "type":
			return r.Type
		case "value":
			return r.Value
		case "view":
			if r.View == "" {
				return "默认"
			}
			return r.View
		case "owner":
			return r.Owner
		case "project":
			return r.Project
		case "created_by":
			return r.CreatedBy
		case "remark":
			return r.Remark
		}
		return ""
	}
	ranks := map[string]int{"enabled": 0, "soon": 1, "disabled": 2, "expired": 3}
	slices.SortFunc(rows, func(a, b *model.Record) int {
		var d int
		switch key {
		case "created_at", "updated_at", "expires_at", "":
			x, y := a.CreatedAt, b.CreatedAt
			if key == "updated_at" {
				x, y = a.UpdatedAt, b.UpdatedAt
			}
			if key == "expires_at" {
				x, y = a.ExpiresAt, b.ExpiresAt
			}
			if (x == 0) != (y == 0) {
				if x == 0 {
					return 1
				}
				return -1
			}
			d = cmp.Compare(x, y)
		case "ttl":
			d = cmp.Compare(a.TTL, b.TTL)
		case "status":
			d = cmp.Compare(ranks[recordStatus(*a, now)], ranks[recordStatus(*b, now)])
		default:
			x, y := field(a), field(b)
			if (x == "") != (y == "") {
				if x == "" {
					return 1
				}
				return -1
			}
			d = col.CompareString(x, y)
		}
		if dir != "asc" {
			d = -d
		}
		if d == 0 {
			d = cmp.Compare(b.CreatedAt, a.CreatedAt)
		}
		if d == 0 {
			d = cmp.Compare(a.ID, b.ID)
		}
		return d
	})
}

func recordSelection(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func (b *Backend) recordsAPI(w http.ResponseWriter, r *http.Request) {
	var req recordRequest
	if err := platform.Decode(w, r, &req); err != nil {
		platform.Error(w, 400, err)
		return
	}
	snapshot := b.Store.State.Load()
	if r.URL.Path == "/api/records/query" {
		if req.Mode == "result" {
			if req.ID == "" || req.Actor == "" || len(req.Fingerprint) != 64 {
				platform.Error(w, 400, errors.New("缺少操作标识、操作者或变更摘要"))
				return
			}
			b.recordResult(w, req.ID, req.Actor, req.Fingerprint, true)
			return
		}
		if req.Mode != "" && req.Mode != "expiry" && !(req.Latest && req.Mode == "editor") && req.Expected != snapshot.Revision {
			platform.Error(w, 409, store.ErrConflict)
			return
		}
		if err := b.recordQuery(w, r, *snapshot, req); err != nil {
			platform.Error(w, 400, err)
		}
		return
	}
	if req.ID == "" || req.Actor == "" || len(req.ID) > 128 {
		platform.Error(w, 400, errors.New("缺少操作标识或操作员"))
		return
	}
	unsigned := req
	unsigned.Token = ""
	unsigned.Fingerprint = ""
	fingerprint := model.Hash(unsigned)
	if r.URL.Path == "/api/records/apply" && b.recordResult(w, req.ID, req.Actor, fingerprint, false) {
		return
	}
	if req.Expected != snapshot.Revision {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	if req.Action == "restore" {
		version, err := b.Store.HistoricalRecord(r.Context(), req.Event, req.Record.ID, req.Before)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		req.Record = version
	}
	now := time.Now().Unix()
	next, preview, err := recordPlan(*snapshot, req, now)
	if err == nil {
		err = b.validateChecks(*snapshot, next)
	}
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	if preview.NewZone != "" {
		z := &next.Zones[len(next.Zones)-1]
		z.CreatedAt = now
		z.UpdatedAt = now
	}
	action := req.Action
	if req.CopyFrom != "" && req.Action == "create" {
		found := false
		for _, v := range snapshot.Records {
			if v.ID == req.CopyFrom {
				found = true
				break
			}
		}
		if !found {
			platform.Error(w, 409, errors.New("复制来源不存在"))
			return
		}
		action = "copy"
	}
	cmd := store.Command{RecordAction: action, Related: relatedEvent(req.Action, req.Event), State: next, Expected: req.Expected, ID: req.ID, Actor: req.Actor, Time: now, TrackRecordHistory: true, RecordFingerprint: fingerprint}
	if r.URL.Path == "/api/records/preview" {
		if preview.Changed > 0 {
			if err := b.Store.CheckCapacity(cmd); err != nil {
				status := 400
				if errors.Is(err, store.ErrConflict) {
					status = 409
				}
				platform.Error(w, status, err)
				return
			}
		}
		preview.Fingerprint = fingerprint
		raw, e := json.Marshal(preview)
		if e != nil || len(raw) > 16<<20 {
			platform.Error(w, 413, errors.New("预览内容超过 16MB，请减少本次处理的记录数或拆分导入文件"))
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
		return
	}
	if req.Token == "" || req.Token != preview.Token || preview.Changed == 0 {
		platform.Error(w, 409, errors.New("变更内容或风险提示已变化，请重新预览"))
		return
	}
	b.commitState(w, r, cmd)
}

// 先核对已提交的同一操作，再检查业务版本。重试不能重复修改记录。
func (b *Backend) recordResult(w http.ResponseWriter, id, actor, fingerprint string, query bool) bool {
	result, err := b.Store.RecordResult(id, actor, fingerprint)
	switch {
	case err != nil:
		platform.Error(w, 503, errors.New("操作结果暂时无法核对"))
	case result == nil:
		if !query {
			return false
		}
		platform.JSON(w, 200, map[string]any{"committed": false})
	case result.Error != "":
		platform.JSON(w, 409, result)
	case query:
		platform.JSON(w, 200, map[string]any{"committed": true, "revision": result.Revision})
	default:
		platform.JSON(w, 200, result)
	}
	return true
}

func (b *Backend) recordQuery(w http.ResponseWriter, r *http.Request, s model.State, q recordRequest) error {
	now := time.Now().Unix()
	out := map[string]any{"revision": s.Revision, "now": now}
	switch q.Mode {
	case "expiry":
		type exp struct {
			ID, Name, View, Type string
			Expires              int64
		}
		list := []exp{}
		for _, v := range s.Records {
			if !v.Disabled && v.ExpiresAt > now-weekSeconds && v.ExpiresAt <= now+weekSeconds {
				list = append(list, exp{v.ID, v.Name, v.View, v.Type, v.ExpiresAt})
			}
		}
		for _, v := range s.Blocks {
			if !v.Disabled && v.ExpiresAt > now-weekSeconds && v.ExpiresAt <= now+weekSeconds {
				t := "域名屏蔽"
				if v.Action == "allow" {
					t = "例外放行"
				}
				list = append(list, exp{"block/" + v.ID, v.Name, v.View, t, v.ExpiresAt})
			}
		}
		out["items"] = list
	case "options":
		for k, get := range map[string]func(model.Record) string{"owners": func(v model.Record) string { return v.Owner }, "projects": func(v model.Record) string { return v.Project }, "operators": func(v model.Record) string { return v.CreatedBy }} {
			vals := []string{}
			seen := map[string]bool{}
			for _, v := range s.Records {
				a := get(v)
				if a != "" && !seen[a] {
					seen[a] = true
					vals = append(vals, a)
				}
			}
			slices.Sort(vals)
			out[k] = vals
		}
		out["views"] = s.Views
		choices := make([]model.Zone, 0, len(s.Zones))
		for _, z := range s.Zones {
			choices = append(choices, model.Zone{Name: z.Name, View: z.View, ID: model.ZoneKey(z), Disabled: z.Disabled})
		}
		out["zones"] = choices
	case "editor", "detail", "history", "relations":
		var row *model.Record
		if q.ID != "" {
			for i := range s.Records {
				if s.Records[i].ID == q.ID {
					row = &s.Records[i]
					break
				}
			}
			if row == nil {
				return errors.New("记录已不存在")
			}
			out["record"] = row
			if q.Mode == "detail" && (row.Type == "A" || row.Type == "AAAA") {
				sh := b.sheet()
				addresses := []map[string]any{}
				for _, v := range s.Records {
					if v.SetKey() != row.SetKey() {
						continue
					}
					x := map[string]any{"id": v.ID, "address": v.Value, "status": recordStatus(v, now), "allowed": b.Config.Checks.allows(v)}
					if h, ok := sh.Rows[v.ID]; ok && h.Sign == probeSign(v) {
						x["health"] = h
					}
					addresses = append(addresses, x)
				}
				out["members"] = addresses
				out["health_source"] = sh.Leader
			}
			if q.Mode == "detail" && row.View != "" {
				out["view_source"] = sampleSources(viewSegments(s, s))[row.View]
			}
		}
		if q.Mode == "relations" {
			if row == nil {
				return errors.New("请选择记录")
			}
			out["relations"] = recordRelations(s, *row, now)
		} else if q.Mode == "history" {
			if row == nil {
				return errors.New("请选择记录")
			}
			history, err := b.Store.RecordHistory(r.Context(), q.ID, q.Page)
			if err != nil {
				return fmt.Errorf("读取记录历史失败：%w", err)
			}
			out["history"] = history
		} else {
			out["views"] = s.Views
			if q.Mode == "editor" {
				out["has_common"] = len(s.CommonRecords) > 0
				ptrOptions(s, row, out)
			}
			if row != nil {
				for _, v := range s.CommonRecords {
					if v.ID == row.CommonRecordID {
						out["common"] = v
						break
					}
				}
			}
		}
	case "recycle":
		return recyclePage(w, s, q, now)
	case "", "ids", "selection", "export":
		var zoneMembers map[string]bool
		if q.Filter.Zone != "" {
			z, e := zoneByID(s.Zones, q.Filter.Zone)
			if e != nil {
				return e
			}
			zoneMembers = map[string]bool{}
			for _, r := range zoneRecords(s, z, now) {
				if r.Scope != "其他视图" && r.Scope != "被覆盖" {
					zoneMembers[r.ID] = true
				}
			}
			out["zone_name"] = z.Name
		}
		match, err := recordMatcher(q.Search)
		if err != nil {
			return err
		}
		stats := map[string]int{"enabled": 0, "disabled": 0, "soon": 0, "expired": 0}
		selected := recordSelection(q.IDs)
		if len(selected) == 0 && (q.Mode == "selection" || q.Mode == "export" && q.Scope == "selected") {
			return errors.New("请选择需要操作的记录")
		}
		if q.Mode == "export" && q.Scope != "" && q.Scope != "filtered" && q.Scope != "selected" && q.Scope != "all" {
			return errors.New("无效的导出范围")
		}
		var outside []string
		var deadline int64
		rows := make([]*model.Record, 0, len(s.Records))
		refs := map[string]int{}
		for i := range s.Records {
			v := &s.Records[i]
			status := recordStatus(*v, now)
			stats[status]++
			if v.CommonRecordID != "" {
				refs[v.CommonRecordID]++
			}
			if !v.Disabled && v.ExpiresAt > now {
				at := v.ExpiresAt
				if at > now+weekSeconds {
					at -= weekSeconds
				}
				if deadline == 0 || at < deadline {
					deadline = at
				}
			}
			matches := (zoneMembers == nil || zoneMembers[v.ID]) && q.Filter.matches(*v, status) && match(*v)
			if selected[v.ID] && !matches {
				outside = append(outside, v.ID)
			}
			if q.Mode == "selection" || q.Mode == "export" && len(selected) > 0 {
				matches = selected[v.ID]
			}
			if matches {
				rows = append(rows, v)
			}
		}
		stats["enabled"] += stats["soon"]
		if q.Mode == "export" || q.Mode == "selection" {
			if len(selected) > 0 && len(rows) != len(selected) {
				return errors.New("已选记录发生变化，请刷新后重新选择")
			}
			sortPage(rows, q.Sort, q.Direction, now)
			records := make([]model.Record, 0, len(rows))
			for _, row := range rows {
				copy := *row
				if q.Mode == "export" {
					copy.CommonRecordID = ""
				}
				records = append(records, copy)
			}
			out["records"] = records
			if q.Mode == "selection" {
				out["outside"] = outside
			}
		} else if q.Mode == "ids" {
			ids := make([]string, len(rows))
			for i, v := range rows {
				ids[i] = v.ID
			}
			out["ids"] = ids
		} else {
			if !slices.Contains([]int{25, 50, 100, 200}, q.Size) {
				q.Size = 25
			}
			sortPage(rows, q.Sort, q.Direction, now)
			page := max(1, min(q.Page, (len(rows)+q.Size-1)/q.Size))
			start := (page - 1) * q.Size
			visible := rows[start:min(len(rows), start+q.Size)]
			needed := map[string]bool{}
			for _, v := range visible {
				if v.CommonRecordID != "" {
					needed[v.CommonRecordID] = true
				}
			}
			links := []model.CommonRecord{}
			for _, v := range s.CommonRecords {
				if needed[v.ID] {
					links = append(links, v)
				}
			}
			counts := map[string]int{}
			for id := range needed {
				counts[id] = refs[id]
			}
			out["common_records"] = links
			out["references"] = counts
			out["records"] = visible
			out["page"] = page
			out["matched"] = len(rows)
			out["outside"] = outside
			out["next_change"] = deadline
			out["stats"] = stats
			out["total"] = len(s.Records)
		}
	default:
		return errors.New("记录查询方式无效")
	}
	platform.JSON(w, 200, out)
	return nil
}
