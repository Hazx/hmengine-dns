// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"hmengine-dns/controller/internal/audit"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type auditRequest struct {
	Mode, Group, Node, Tab, Snapshot, Key, Sort, Dir, Format, Kind, Change, Search string
	Filter                                                                         audit.Filter
	Page, Size                                                                     int
	Selected                                                                       []string
	Masked                                                                         bool
	Recovery                                                                       struct {
		ID, Mode, Token string
		At              int64
		Expected        uint64
		Before          bool
		Indices         []int
	}
}
type auditCopy struct {
	Name    string `json:"name"`
	Pending bool   `json:"pending"`
}
type auditEntry struct {
	audit.Row
	Key              string      `json:"key"`
	Copies           []auditCopy `json:"copies,omitempty"`
	Conflict         bool        `json:"conflict,omitempty"`
	Legacy           bool        `json:"legacy,omitempty"`
	Partial          bool        `json:"partial,omitempty"`
	note, local, ref string
	hidden           bool
}
type auditSnapshot struct {
	id, user, login, role string
	group                 managementGroup
	filter                audit.Filter
	at                    time.Time
	rows                  []*auditEntry
	warnings              []string
	sources               []string
	counts                [4]int
}

func (x *auditSnapshot) event(key string) *auditEntry {
	j, err := strconv.Atoi(key)
	if err != nil || j < 0 || j >= len(x.rows) {
		return nil
	}
	return x.rows[j]
}
func (c *Controller) auditAPI(w http.ResponseWriter, r *http.Request, s session) {
	w.Header().Set("Cache-Control", "no-store")
	var q auditRequest
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	admin := s.Role == "admin"
	if !admin && (q.Mode == "export" || q.Mode == "restore" || q.Mode == "info" && s.Role != "operator" || q.Filter.IP != "" || q.Sort == "ip") {
		http.Error(w, "权限不足", 403)
		return
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.Size == 0 {
		q.Size = 25
	}
	if q.Page < 1 || q.Page > 1000000 || q.Size < 1 || q.Size > 200 || len(q.Selected) > 100000 || len(q.Search) > 512 || len(q.Filter.Search) > 512 {
		http.Error(w, "查询条件或分页超出范围", 400)
		return
	}
	mgr := &c.auditing
	if mgr.queries.Add(1) > 6 {
		mgr.queries.Add(-1)
		http.Error(w, "查询繁忙，请稍后重试", 429)
		return
	}
	defer mgr.queries.Add(-1)
	if q.Mode == "info" {
		c.auditInfo(w, r, q)
		return
	}
	var x *auditSnapshot
	var err error
	if q.Mode == "list" && q.Snapshot == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
		defer cancel()
		x, err = c.collectAudit(ctx, q, s)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		mgr.mu.Lock()
		if mgr.cache == nil {
			mgr.cache = map[string]*auditSnapshot{}
		}
		for id, prior := range mgr.cache {
			if time.Since(prior.at) > 3*time.Minute || prior.login == s.DiagnosticSession && prior.user == s.User && len(prior.rows) > 50000 {
				delete(mgr.cache, id)
			}
		}
		for {
			var oldest *auditSnapshot
			count := len(x.rows)
			for _, prior := range mgr.cache {
				count += len(prior.rows)
				if oldest == nil || prior.at.Before(oldest.at) {
					oldest = prior
				}
			}
			if oldest == nil || len(mgr.cache) < 24 && count <= 300000 {
				break
			}
			delete(mgr.cache, oldest.id)
		}
		mgr.cache[x.id] = x
		mgr.mu.Unlock()
	} else {
		mgr.mu.Lock()
		x = mgr.cache[q.Snapshot]
		mgr.mu.Unlock()
		if x == nil || x.user != s.User || x.login != s.DiagnosticSession || x.role != s.Role || time.Since(x.at) > 3*time.Minute || x.group.Key != q.Group {
			platform.Error(w, 409, errors.New("审计查询已过期或范围变化，请刷新"))
			return
		}
	}
	switch q.Mode {
	case "list":
		offset := min((q.Page-1)*q.Size, len(x.rows))
		platform.JSON(w, 200, map[string]any{"snapshot": x.id, "total": len(x.rows), "counts": x.counts, "warnings": x.warnings, "sources": x.sources, "time": x.at.UnixMilli(), "rows": x.rows[offset:min(offset+q.Size, len(x.rows))]})
	case "export":
		c.exportAudit(w, r, q, s, x)
	case "detail", "restore":
		entry := x.event(q.Key)
		if entry == nil {
			http.Error(w, "未找到所选条目", 400)
			return
		}
		if q.Mode == "restore" {
			c.recoverAudit(w, r, q, x, entry, s)
			return
		}
		detail, e := c.auditDetail(r.Context(), q, x, entry, admin)
		if e != nil {
			platform.Error(w, 409, e)
			return
		}
		platform.JSON(w, 200, map[string]any{"row": entry, "detail": detail})
	default:
		http.Error(w, "不支持的审计请求", 400)
	}
}
func (c *Controller) scopeAudit(ctx context.Context, key string) (managementGroup, error) {
	if key == "" {
		return managementGroup{}, nil
	}
	for _, g := range c.managementOptions(c.synchronizationSnapshot(ctx, false)) {
		if g.Key == key {
			return g, nil
		}
	}
	return managementGroup{}, errors.New("管理对象不可用，请检查节点连接或仅查询控制器")
}
func (c *Controller) auditCall(ctx context.Context, name string, q audit.Query, out any) error {
	node, ok := c.node(name)
	if !ok || !c.isBackend(name) {
		return errors.New("节点未纳管")
	}
	raw, _ := json.Marshal(q)
	code, b, e := c.call(ctx, node, "POST", "/api/audit/query", raw, nil)
	if e == nil && code == 200 && q.Packed && bytes.HasPrefix(b, []byte{0x1f, 0x8b}) {
		var z *gzip.Reader
		z, e = gzip.NewReader(bytes.NewReader(b))
		if e == nil {
			b, e = io.ReadAll(io.LimitReader(z, 16<<20))
			z.Close()
		}
	}
	if e != nil || code != 200 || json.Unmarshal(b, out) != nil {
		return errors.New("审计接口不可用、超时或记录已变化")
	}
	return nil
}
func (c *Controller) remoteAudit(ctx context.Context, g managementGroup, name string, filter audit.Filter, accept func(audit.Row, bool) error) error {
	st, e := c.liveNode(ctx, name)
	if e != nil || !sameManagementGroup(g, syncNode{Name: name, Status: st}) {
		return errors.New("节点不可达或身份不符")
	}
	if st["audit_schema"] != float64(1) {
		node, _ := c.node(name)
		code, raw, e := c.call(ctx, node, "GET", "/api/audit?limit=100", nil, nil)
		var events []json.RawMessage
		if e != nil || code != 200 || json.Unmarshal(raw, &events) != nil {
			return errors.New("旧版节点无法读取")
		}
		for _, data := range events {
			var v struct {
				Time                      int64
				ID, Action, Actor, Result string
				Revision                  uint64
				Changes                   []audit.Change
			}
			if json.Unmarshal(data, &v) != nil {
				continue
			}
			a := audit.Row{ID: v.ID, Actor: v.Actor, At: v.Time * 1000, Action: v.Action, Revision: v.Revision, Result: v.Result, Hash: model.Hash(data)}
			a.Category, _, _ = strings.Cut(a.Action, ".")
			if v.Revision == 0 {
				a.Category = "node"
			}
			a.Describe(v.Changes)
			if filter.Match(a) && strings.Contains(strings.ToLower(string(data)), strings.ToLower(filter.Search)) {
				if e = accept(a, true); e != nil {
					return e
				}
			}
		}
		return errors.New("旧版仅展示最近 100 条摘要，明细与恢复需新版后端")
	}
	q := audit.Query{Mode: "list", Packed: true, Limit: 4096, Filter: filter}
	for {
		var res struct {
			Rows   []audit.Row
			More   bool
			At     int64
			Cursor string
		}
		if err := c.auditCall(ctx, name, q, &res); err != nil {
			return err
		}
		for _, row := range res.Rows {
			if err := accept(row, false); err != nil {
				return err
			}
		}
		if !res.More {
			return nil
		}
		if res.Cursor == "" || len(res.Rows) == 0 || q.Cursor != "" && (res.At > q.At || res.At == q.At && res.Cursor >= q.Cursor) {
			return errors.New("无效的分页位置")
		}
		q.At, q.Cursor = res.At, res.Cursor
	}
}

// 不缓存原始变更正文。相同操作 ID 的副本必须同时匹配业务版本和事件内容。
func (c *Controller) collectAudit(ctx context.Context, q auditRequest, s session) (*auditSnapshot, error) {
	f := q.Filter
	if f.From < 0 || f.To > 0 && f.To < f.From || f.Min != nil && f.Max != nil && *f.Min > *f.Max || f.Low != nil && f.High != nil && *f.Low > *f.High {
		return nil, errors.New("筛选范围无效")
	}
	var subnet netip.Prefix
	if f.IP != "" {
		var err error
		if ip, e := netip.ParseAddr(f.IP); e == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			subnet = netip.PrefixFrom(ip, ip.BitLen())
		} else {
			subnet, err = netip.ParsePrefix(f.IP)
		}
		if err != nil {
			return nil, errors.New("来源 IP 或 CIDR 无效")
		}
	}
	g, err := c.scopeAudit(ctx, q.Group)
	if err != nil {
		return nil, err
	}
	x := &auditSnapshot{id: operationID(), user: s.User, login: s.DiagnosticSession, role: s.Role, at: time.Now(), group: g, filter: f}
	index := map[string]*auditEntry{}
	locals := map[string]*auditEntry{}
	rows := []*auditEntry{}
	if err = c.localRows(ctx, q, s, g, func(v *auditEntry) error {
		if len(rows) > 210000 {
			return errors.New("查询范围较大，请缩短时间范围")
		}
		rows = append(rows, v)
		if v.ref != "" {
			prior := locals[v.ref]
			if prior != nil && v.local == "admin_audit" && prior.local == v.local && v.Result == "success" && prior.Result == v.Result && prior.Actor == v.Actor && prior.Revision == v.Revision && prior.Node == v.Node {
				v.hidden = true
			} else if prior == nil || prior.Result != "success" {
				locals[v.ref] = v
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	x.sources = append(x.sources, "当前控制器")
	for _, name := range g.Members {
		if ctx.Err() != nil {
			return nil, errors.New("审计汇总超时，请缩小筛选范围")
		}
		if q.Tab == "login" || q.Node != "" && name != q.Node {
			continue
		}
		sel := f
		// 合并本地操作回执后再判断来源、耗时与状态。
		sel.Result = ""
		sel.Risk = ""
		sel.Source = ""
		sel.Action = ""
		if strings.Contains(strings.ToLower(name), strings.ToLower(f.Search)) {
			sel.Search = ""
		}
		err = c.remoteAudit(ctx, g, name, sel, func(v audit.Row, legacy bool) error {
			if v.ID == "" {
				return errors.New("无效审计标识")
			}
			if v.Revision == 0 {
				v.Node = name
				if local := locals[v.ID]; local != nil && local.Actor == v.Actor && local.Node == name && (local.Action == v.Action || local.Action == "switch" && strings.HasPrefix(v.Action, "switch")) {
					local.Copies = append(local.Copies, auditCopy{name, v.Pending})
					if strings.HasPrefix(v.Action, "routing.") {
						local.Category = "node"
						local.Result = v.Result
						local.Object = name
					}
					local.Hash = v.Hash
					if local.Result != v.Result {
						local.Conflict = true
					}
					return nil
				}
			}
			key := v.ID
			if v.Revision == 0 {
				key = name + "\x00" + v.ID
			}
			item := &auditEntry{Row: v, Legacy: legacy}
			if old := index[key]; old != nil {
				if old.Revision == v.Revision && old.Hash == v.Hash {
					old.Copies = append(old.Copies, auditCopy{name, v.Pending})
					old.Pending = old.Pending && v.Pending
					return nil
				}
				old.Conflict = true
				item.Conflict = true
			} else {
				index[key] = item
			}
			if local := locals[v.ID]; local != nil && local.Actor == v.Actor && v.Revision > 0 && local.local == "admin_audit" && local.Result == "success" && (local.Revision == 0 || local.Revision == v.Revision) {
				local.local = "merged"
				item.IP = local.IP
				item.Duration = local.Duration
				if item.Node == "" {
					item.Node = local.Node
				}
				if item.Source == "" {
					item.Source = "web"
				}
			}
			item.Copies = []auditCopy{{name, v.Pending}}
			rows = append(rows, item)
			if len(rows) > 210000 {
				return errors.New("查询结果过多，请缩短时间范围")
			}
			return nil
		})
		if err != nil {
			if len(rows) > 210000 {
				return nil, err
			}
			x.warnings = append(x.warnings, name+" · "+err.Error())
		} else {
			x.sources = append(x.sources, name)
		}
	}
	for _, v := range rows {
		if v.local == "merged" || v.hidden {
			continue
		}
		if v.Revision > 0 && len(v.Copies) > 0 && len(v.Copies) < len(g.Members) && q.Node == "" {
			v.Partial = true
		}
		if v.local == "admin_audit" && v.ref != "" && v.Result == "success" && v.Revision > 0 {
			v.Partial = true
		}
		if s.Role != "admin" {
			v.IP = ""
		}
		if !f.Match(v.Row) {
			continue
		}
		if subnet.IsValid() {
			ip, _ := netip.ParseAddr(v.IP)
			if !subnet.Contains(ip.Unmap()) {
				continue
			}
		}
		tab := "business"
		switch v.Category {
		case "node", "login", "backup":
			tab = v.Category
		}
		if q.Tab != "" && q.Tab != "all" && tab != q.Tab {
			continue
		}
		x.rows = append(x.rows, v)
		x.counts[0]++
		if tab == "business" {
			x.counts[1]++
		}
		if v.Result == "failed" || v.Result == "timeout" || v.Result == "denied" {
			x.counts[2]++
		}
		if v.Risk == "high" {
			x.counts[3]++
		}
	}
	sort.Slice(x.rows, func(i, j int) bool {
		a, b := x.rows[i], x.rows[j]
		cmp := compareAudit(a, b, q.Sort)
		if cmp == 0 {
			cmp = strings.Compare(a.ID, b.ID)
		}
		if cmp == 0 {
			cmp = strings.Compare(a.Hash, b.Hash)
		}
		if cmp == 0 {
			cmp = strings.Compare(a.Node, b.Node)
		}
		if q.Dir == "asc" {
			return cmp < 0
		}
		return cmp > 0
	})
	for i, r := range x.rows {
		r.Key = strconv.Itoa(i)
	}
	return x, nil
}
func compareAudit(a, b *auditEntry, key string) int {
	diff := func(u, v int64) int {
		if u < v {
			return -1
		}
		if u > v {
			return 1
		}
		return 0
	}
	switch key {
	case "actor":
		return strings.Compare(a.Actor, b.Actor)
	case "action":
		return strings.Compare(a.Action, b.Action)
	case "category":
		return strings.Compare(a.Category, b.Category)
	case "object":
		return strings.Compare(a.Object, b.Object)
	case "node":
		return strings.Compare(a.Node, b.Node)
	case "source":
		return strings.Compare(a.Source, b.Source)
	case "ip":
		return strings.Compare(a.IP, b.IP)
	case "result":
		return strings.Compare(a.Result, b.Result)
	case "risk":
		return strings.Compare(a.Risk, b.Risk)
	case "count":
		return diff(int64(max(a.Count, a.Affected)), int64(max(b.Count, b.Affected)))
	case "id":
		return strings.Compare(a.ID, b.ID)
	case "revision":
		return diff(int64(a.Revision), int64(b.Revision))
	case "dns":
		if a.DNS != nil && b.DNS != nil {
			return diff(int64(*a.DNS), int64(*b.DNS))
		}
		return diff(boolInt(a.DNS != nil), boolInt(b.DNS != nil))
	case "duration":
		if a.Duration != nil && b.Duration != nil {
			return diff(*a.Duration, *b.Duration)
		}
		return diff(boolInt(a.Duration != nil), boolInt(b.Duration != nil))
	}
	return diff(a.At, b.At)
}
func boolInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func (c *Controller) auditReadDB() (*sql.DB, error) {
	if c.journal == nil || c.auditing.file == "" {
		return nil, errors.New("审计库不可用")
	}
	return journalConnection(c.auditing.file, true)
}
func (c *Controller) localRows(ctx context.Context, q auditRequest, s session, g managementGroup, emit func(*auditEntry) error) error {
	db, e := c.auditReadDB()
	if e != nil {
		return e
	}
	defer db.Close()
	f := q.Filter
	needle := strings.ToLower(strings.TrimSpace(f.Search))
	for _, table := range []string{"admin_audit", "login_audit", "node_log"} {
		if q.Tab == "login" && table != "login_audit" || q.Tab != "" && q.Tab != "all" && q.Tab != "login" && table == "login_audit" {
			continue
		}
		sqlText := "SELECT data FROM " + table + " WHERE at>=?"
		args := []any{f.From}
		if f.To > 0 {
			sqlText += " AND at<=?"
			args = append(args, f.To)
		}
		if table == "login_audit" && s.Role != "admin" {
			sqlText += " AND actor=?"
			args = append(args, s.User)
		}
		if table == "node_log" && q.Node != "" {
			sqlText += " AND node=?"
			args = append(args, q.Node)
		}
		rows, err := db.QueryContext(ctx, sqlText, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				break
			}
			entry := &auditEntry{local: table}
			if table == "node_log" {
				var v nodeOutcome
				if err = json.Unmarshal(raw, &v); err != nil {
					break
				}
				entry.Row = audit.Row{At: v.Time, ID: v.ID, Node: v.Name, Category: "node", Object: v.Name, Source: "web", Actor: v.Actor, Action: v.Action, Result: v.Result, Count: v.Count, IP: v.IP, Duration: &v.Duration, Risk: audit.Risk(v.Action, v.Count)}
				if v.High {
					entry.Risk = "high"
				}
				entry.note = v.Details + " " + v.Message
				entry.ref = v.ID
			} else {
				var v localAudit
				if err = json.Unmarshal(raw, &v); err != nil {
					break
				}
				if v.Group != "" && q.Group != "" && v.Group != q.Group {
					continue
				}
				entry.Row = v.Row
				if v.Request != "" && v.Revision > 0 && v.Result == "success" {
					entry.Related = v.Request
				}
				entry.ref = v.Request
				entry.note = v.Note
			}
			if q.Node != "" && entry.Node != q.Node {
				continue
			}
			if q.Group != "" && c.isBackend(entry.Node) && !containsMember(g.Members, entry.Node) {
				continue
			}
			if s.Role != "admin" && entry.Action == "clear" {
				entry.note = ""
			}
			if needle != "" && !strings.Contains(entry.Searchable()+" "+strings.ToLower(entry.note+" "+entry.ref), needle) {
				if entry.ref == "" || entry.local != "admin_audit" || entry.Result != "success" {
					continue
				}
				entry.hidden = true
			}
			if err = emit(entry); err != nil {
				break
			}
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

const legacyAuditNote = "该节点缺少当前业务分支校验能力，升级后端后方可从审计恢复"

func auditRecoveryBlock(group managementGroup, name string, st map[string]any) string {
	if haNumber(haObject(st["storage"])["schema"]) != 1 {
		return legacyAuditNote
	}
	if group.ReadOnly || group.Master != name || st["writable"] != true || st["storage_healthy"] == false || !sameManagementGroup(group, syncNode{Name: name, Status: st}) {
		return "仅可查看此副本的审计，恢复需要当前可写主节点核对记录与业务分支"
	}
	return ""
}

func (c *Controller) auditDetail(ctx context.Context, q auditRequest, x *auditSnapshot, v *auditEntry, admin bool) (audit.Detail, error) {
	var out audit.Detail
	if v.Legacy {
		return out, errors.New("旧版后端只提供摘要")
	}
	if v.local != "" {
		db, e := c.auditReadDB()
		if e != nil {
			return out, e
		}
		defer db.Close()
		var raw []byte
		if e = db.QueryRowContext(ctx, "SELECT data FROM "+v.local+" WHERE id=?", v.ID).Scan(&raw); e != nil {
			return out, errors.New("本地记录已过保留期")
		}
		if v.local == "node_log" {
			var item nodeOutcome
			if e = json.Unmarshal(raw, &item); e != nil {
				return out, e
			}
			if item.Action == "clear" && !admin {
				item.Details = "受限的缓存清理条件"
			}
			out.Note = strings.TrimSpace(item.Details + " · " + item.Message)
			if item.Before != "" || item.After != "" {
				before, _ := json.Marshal(item.Before)
				after, _ := json.Marshal(item.After)
				out.Changes = []audit.Delta{{Change: audit.Change{Kind: "node", Before: before, After: after}, Op: "edit", Object: item.Name}}
			}
		} else {
			var a localAudit
			if e = json.Unmarshal(raw, &a); e != nil {
				return out, e
			}
			out.Note = a.Note
			if admin && a.Agent != "" {
				out.Note += " · " + a.Agent
			}
			if a.Session != "" {
				out.Note += " · 会话 " + a.Session
			}
			if a.Request != "" {
				out.Note += " · 请求 " + a.Request
			}
			for i, z := range a.Changes {
				out.Changes = append(out.Changes, audit.Delta{Change: z, Index: i, Object: a.Object, Op: z.Operation()})
			}
		}
		out.Total = len(out.Changes)
		return out, nil
	}
	// 同一操作的副本可能属于不同历史分支。优先取当前主节点的详情，副本只提供查看。
	copies := slices.Clone(v.Copies)
	for i, cp := range copies {
		if cp.Name == x.group.Master {
			copies[0], copies[i] = copies[i], copies[0]
			break
		}
	}
	for _, copy := range copies {
		st, e := c.liveNode(ctx, copy.Name)
		if e != nil || !sameManagementGroup(x.group, syncNode{Name: copy.Name, Status: st}) {
			continue
		}
		req := audit.Query{Mode: "detail", ID: v.ID, Hash: v.Hash, Page: q.Page, Size: q.Size, Search: q.Search, Change: q.Change, Kind: q.Kind}
		out = audit.Detail{}
		if c.auditCall(ctx, copy.Name, req, &out) != nil {
			continue
		}
		reason := auditRecoveryBlock(x.group, copy.Name, st)
		if v.Revision > 0 && admin && reason != "" {
			if out.Note != "" {
				out.Note += " · "
			}
			out.Note += reason
		}
		if !admin || v.Conflict || reason != "" {
			for i := range out.Changes {
				out.Changes[i].CanBefore = false
				out.Changes[i].CanAfter = false
			}
		}
		return out, nil
	}
	return out, errors.New("审计内容已变化、节点不可用或明细超过响应上限，请刷新或缩小范围")
}
func (c *Controller) recoverAudit(w http.ResponseWriter, r *http.Request, q auditRequest, x *auditSnapshot, v *auditEntry, s session) {
	if v.Conflict || v.Legacy || v.Revision == 0 || v.local != "" || v.Result != "success" {
		http.Error(w, "该操作不可恢复", 409)
		return
	}
	group, n, e := c.managementTarget(r.Context(), x.group.Anchor, true, x.group.Key)
	if e != nil || group.Key != x.group.Key {
		platform.Error(w, 409, errors.New("无法确认可写主节点"))
		return
	}
	st, err := c.liveNode(r.Context(), n.Name)
	if err != nil {
		platform.Error(w, 409, errors.New("无法核对当前主节点及历史分支"))
		return
	}
	if reason := auditRecoveryBlock(group, n.Name, st); reason != "" {
		platform.Error(w, 409, errors.New(reason))
		return
	}
	req := q.Recovery
	raw, _ := json.Marshal(map[string]any{"mode": req.Mode, "id": req.ID, "event": v.ID, "hash": v.Hash, "actor": s.User, "expected": req.Expected, "before": req.Before, "indices": req.Indices, "at": req.At, "token": req.Token})
	start := time.Now()
	code, data, e := c.call(r.Context(), n, "POST", "/api/audit/restore?origin=web", raw, nil)
	if req.Mode == "apply" {
		a := newLocal(s, "business", "audit.restore", v.Object)
		a.Group = group.Key
		a.Request = req.ID
		a.RequestHash = receiptHash("/api/audit/restore", raw)
		a.Related = v.ID
		a.Node = n.Name
		a.Count = len(req.Indices)
		d := time.Since(start).Milliseconds()
		a.Duration = &d
		a.Result = auditResult(code)
		if e != nil {
			a.Result = "unknown"
		}
		var reply commitReply
		if json.Unmarshal(data, &reply) == nil {
			a.Revision = reply.Revision
			if e == nil && code == 503 && reply.publicationPending(req.ID) {
				a.Result = "partial"
				a.Note = "恢复已提交，解析发布待核对"
			}
		}
		c.recordLocal(a)
		c.syncVersion.Add(1)
	}
	if e != nil {
		http.Error(w, "连接主节点失败，提交结果请按操作 ID 核对", 502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(data)
}
func (c *Controller) auditInfo(w http.ResponseWriter, r *http.Request, q auditRequest) {
	g, e := c.scopeAudit(r.Context(), q.Group)
	if e != nil {
		platform.Error(w, 400, e)
		return
	}
	db, e := c.auditReadDB()
	if e != nil {
		platform.Error(w, 503, e)
		return
	}
	defer db.Close()
	var size int64
	for _, s := range []string{"", "-wal"} {
		if f, err := os.Stat(c.auditing.file + s); err == nil {
			size += f.Size()
		}
	}
	var rows []map[string]any
	for _, t := range []string{"admin_audit", "login_audit"} {
		days, limit, label := c.Config.AuditDays, c.Config.AuditLimit, "控制器操作"
		query := "SELECT count(*),coalesce(min(at),0),coalesce(max(at),0) FROM (SELECT at FROM admin_audit UNION ALL SELECT at FROM node_log)"
		if t == "login_audit" {
			days, limit, label = c.Config.LoginDays, c.Config.LoginLimit, "登录审计"
			query = "SELECT count(*),coalesce(min(at),0),coalesce(max(at),0) FROM login_audit"
		}
		var count, lo, hi int64
		if e = db.QueryRowContext(r.Context(), query).Scan(&count, &lo, &hi); e != nil {
			platform.Error(w, 503, e)
			return
		}
		item := map[string]any{"name": label, "sqlite_version": c.journal.sqliteVersion, "bytes": size, "count": count, "first": lo, "last": hi, "retention_hours": 24 * days, "max_entries": limit, "last_cleanup": c.auditing.cleanup.Load()}
		if msg := c.auditing.problem.Load(); msg != nil {
			item["transfer_error"] = *msg
		}
		if msg := c.auditing.pruneErr.Load(); msg != nil {
			item["cleanup_error"] = *msg
		}
		rows = append(rows, item)
	}
	for _, n := range g.Members {
		item := map[string]any{"name": n}
		st, err := c.liveNode(r.Context(), n)
		if err != nil || !sameManagementGroup(g, syncNode{Name: n, Status: st}) || st["audit_schema"] != float64(1) || c.auditCall(r.Context(), n, audit.Query{Mode: "info"}, &item) != nil {
			item["error"] = "不可达或版本不支持"
		}
		rows = append(rows, item)
	}
	platform.JSON(w, 200, rows)
}
