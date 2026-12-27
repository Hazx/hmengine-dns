// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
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
	ID                                                                     string
	Types                                                                  []string
	View, Owner, Project, CreatedBy                                        *string
	Force, Linked                                                          *bool
	Status, Expiry                                                         string
	CreatedFrom, CreatedTo, UpdatedFrom, UpdatedTo, ExpiresFrom, ExpiresTo int64
}
type recordRequest struct {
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
		if req.Mode != "" && req.Mode != "expiry" && req.Expected != snapshot.Revision {
			platform.Error(w, 409, store.ErrConflict)
			return
		}
		if err := b.recordQuery(w, r, *snapshot, req); err != nil {
			platform.Error(w, 400, err)
		}
		return
	}
	if req.Expected != snapshot.Revision {
		platform.Error(w, 409, store.ErrConflict)
		return
	}
	if req.ID == "" || req.Actor == "" || len(req.ID) > 128 {
		platform.Error(w, 400, errors.New("缺少操作标识或操作员"))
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
	next, preview, err := recordPlan(*snapshot, req, time.Now().Unix())
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	if r.URL.Path == "/api/records/preview" {
		platform.JSON(w, 200, preview)
		return
	}
	if req.Token != preview.Token || preview.Changed == 0 {
		platform.Error(w, 409, errors.New("变更内容或风险提示已变化，请重新预览"))
		return
	}
	b.commitState(w, r, store.Command{State: next, Expected: req.Expected, ID: req.ID, Actor: req.Actor})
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
	case "editor", "detail", "history":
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
		}
		if q.Mode == "history" {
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
	case "export":
		selected := recordSelection(q.IDs)
		rows := []model.Record{}
		for _, v := range s.Records {
			if len(selected) == 0 || selected[v.ID] {
				v.CommonRecordID = ""
				rows = append(rows, v)
			}
		}
		out["records"] = rows
	case "", "ids":
		match, err := recordMatcher(q.Search)
		if err != nil {
			return err
		}
		stats := map[string]int{"enabled": 0, "disabled": 0, "soon": 0, "expired": 0}
		rows := make([]*model.Record, 0, len(s.Records))
		refs := map[string]int{}
		for i := range s.Records {
			v := &s.Records[i]
			status := recordStatus(*v, now)
			stats[status]++
			if v.CommonRecordID != "" {
				refs[v.CommonRecordID]++
			}
			if q.Filter.matches(*v, status) && match(*v) {
				rows = append(rows, v)
			}
		}
		stats["enabled"] += stats["soon"]
		if q.Mode == "ids" {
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
			out["stats"] = stats
			out["total"] = len(s.Records)
		}
	default:
		return errors.New("记录查询方式无效")
	}
	platform.JSON(w, 200, out)
	return nil
}
