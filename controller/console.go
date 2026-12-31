// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type consoleState struct {
	taskVersion atomic.Uint64
	searches    map[string]*queryFlight
	tasks       map[string]consoleTask
	repeats     map[alertKey]int

	markMu                              sync.Mutex
	started                             time.Time
	collect, scheduler, stored, cleaned atomic.Int64
	failed                              atomic.Bool
	checking, reporting                 atomic.Int32
	mu                                  sync.Mutex
	users                               map[string]int
	heavy                               int
	starts                              map[alertKey]int64          // metricsMu
	dispositions                        map[string]alertDisposition // metricsMu
}

func heavyRequest(r *http.Request) bool {
	return r.ContentLength > 256<<10 || strings.Contains(r.URL.Path, "/import/") || strings.HasPrefix(r.URL.Path, "/api/backups") || r.URL.Path == "/api/audit"
}
func (p *consoleState) admit(name string, r *http.Request) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.users == nil {
		p.users = map[string]int{}
	}
	if p.users[name] >= 24 || heavyRequest(r) && p.heavy >= 12 {
		return false
	}
	p.users[name]++
	if heavyRequest(r) {
		p.heavy++
	}
	return true
}
func (p *consoleState) leave(name string, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users[name]--
	if p.users[name] == 0 {
		delete(p.users, name)
	}
	if heavyRequest(r) {
		p.heavy--
	}
}

type consoleQuery struct {
	Op, Group, Node, Mode, ID, Kind, Page, Search, Target, Action, User string
	Revision                                                            uint64
	Offset, Limit, Minutes, Hours                                       int
	Parts                                                               []string
}

func (c *Controller) consoleAPI(w http.ResponseWriter, r *http.Request, s session) {
	var q consoleQuery
	if platform.Decode(w, r, &q) != nil || len(q.ID) > 256 || len(q.Search) > 512 || len(q.Group) > 128 || len(q.Node) > 256 || len(q.Kind) > 48 || len(q.Page) > 48 || len(q.Target) > 256 {
		platform.Error(w, 400, errors.New("参数无效"))
		return
	}
	admin := s.Role == "admin"
	if !admin && (q.Op == "revoke" || q.Op == "alert" || q.Op == "report" || q.Op == "sessions" || q.Op == "receipt" || q.Op == "check" || q.Op == "tasks" && s.Role != "operator") {
		platform.Error(w, 403, errors.New("当前角色无权操作"))
		return
	}
	ctx := r.Context()
	var v any
	var err error
	switch q.Op {
	case "sessions", "account", "revoke":
		v, err = c.manageSessions(ctx, q, s)
	case "pulse":
		v = c.consolePulse(s)
	case "health":
		v = c.consoleHealth(s)
	case "alert":
		v, err = c.consoleAlert(q, s)
	case "tasks":
		v, err = c.consoleTasks(ctx, s)
	case "receipt":
		v, err = c.taskReceipt(ctx, q, s)
	case "report":
		c.diagnosticArchive(w, r, q, s)
		return
	case "search", "links", "detail", "check":
		if q.Op == "check" {
			if c.console.checking.Add(1) > 2 {
				c.console.checking.Add(-1)
				platform.Error(w, 429, errors.New("已有检查在执行，请稍后重试"))
				return
			}
			defer c.console.checking.Add(-1)
		}
		if q.Group == "" {
			platform.Error(w, 400, errors.New("请确认管理对象"))
			return
		}
		var g managementGroup
		var n platform.Node
		g, n, err = c.managementTarget(ctx, q.Node, false, q.Group)
		if err != nil {
			break
		}
		setManagementHeaders(w, g)
		body, _ := json.Marshal(map[string]any{"mode": q.Op, "kind": q.Kind, "id": q.ID, "page": q.Page, "search": q.Search, "offset": q.Offset, "limit": q.Limit, "revision": q.Revision})
		var raw []byte
		var code int
		if q.Op == "search" {
			code, raw, err = c.searchRead(ctx, n, body, g.Key)
		} else {
			code, raw, err = c.call(ctx, n, "POST", "/api/workspace", body, nil)
		}
		if err != nil {
			err = errors.New("无法读取后端，请重试")
			break
		}
		if code == 404 && !json.Valid(raw) {
			platform.Error(w, 409, errors.New("当前后端不支持联合查询，请检查组件版本"))
			return
		}
		if !json.Valid(raw) {
			platform.Error(w, 502, errors.New("后端响应异常"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		w.Write(raw)
		return
	default:
		platform.Error(w, 400, errors.New("未知控制器操作"))
		return
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, v)
}
func sessionKey(s session) string {
	return model.Hash([]string{"console-session", s.DiagnosticSession})
}
func (c *Controller) manageSessions(ctx context.Context, q consoleQuery, me session) (any, error) {
	c.expireAuditSessions()
	now := time.Now()
	rows := []map[string]any{}
	removed := 0
	c.mu.Lock()
	for token, s := range c.sessions {
		own := s.DiagnosticSession == me.DiagnosticSession
		if !now.Before(s.Expires) || q.Op == "account" && !own {
			continue
		}
		key := sessionKey(s)
		if q.Op == "revoke" && !own && (key == q.Target || q.Action == "others" && q.User != "" && s.User == q.User) {
			delete(c.sessions, token)
			removed++
			continue
		}
		rows = append(rows, map[string]any{"id": key, "name": s.User, "role": s.Role, "ip": s.Remote, "signed": s.SignedIn.UnixMilli(), "active": s.Active.UnixMilli(), "expires": s.Expires.UnixMilli(), "self": own})
	}
	c.mu.Unlock()
	if q.Op == "revoke" {
		op := newLocal(me, "login", "session.revoke", "注销会话 "+q.Target)
		op.Count = removed
		op.Note = q.User
		op.Risk = "important"
		if removed == 0 {
			op.Result = "skipped"
		}
		if c.recordLocal(op) != nil {
			return nil, errors.New("会话操作已处理，审计写入异常，请重新读取")
		}
		return map[string]int{"removed": removed}, nil
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["active"].(int64) > rows[j]["active"].(int64) })
	failures := []map[string]any{}
	if q.Op == "sessions" && c.journal != nil {
		result, e := c.journal.db.QueryContext(ctx, "SELECT at,actor,json_extract(CAST(data AS TEXT),'$.ip') FROM login_audit WHERE json_extract(CAST(data AS TEXT),'$.action') IN ('login','limit') AND json_extract(CAST(data AS TEXT),'$.result') NOT IN ('success','running') ORDER BY at DESC LIMIT 15")
		if e != nil {
			return nil, errors.New("登录审计暂时不可用")
		}
		defer result.Close()
		for result.Next() {
			var at int64
			var actor string
			var ip *string
			if result.Scan(&at, &actor, &ip) == nil {
				failures = append(failures, map[string]any{"at": at, "name": actor, "ip": ip})
			}
		}
	}
	return map[string]any{"sessions": rows, "now": now.UnixMilli(), "timeout": c.sessionIdleTimeout.Milliseconds(), "failures": failures}, nil
}

// 相同管理对象的相同搜索共享一次读取。保留查阅版本校验，不缓存预览和写入。
type queryFlight struct {
	done          chan struct{}
	cancel        context.CancelFunc
	waiters, code int
	data          []byte
	err           error
}

func (c *Controller) searchRead(parent context.Context, node platform.Node, body []byte, group string) (int, []byte, error) {
	key := model.Hash([]any{node.Name, group, c.syncVersion.Load(), body})
	m := &c.console
	m.mu.Lock()
	if m.searches == nil {
		m.searches = map[string]*queryFlight{}
	}
	f := m.searches[key]
	if f == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		f = &queryFlight{done: make(chan struct{}), cancel: cancel}
		m.searches[key] = f
		go func() {
			defer cancel()
			f.code, f.data, f.err = c.call(ctx, node, "POST", "/api/workspace", body, nil)
			m.mu.Lock()
			if m.searches[key] == f {
				delete(m.searches, key)
			}
			close(f.done)
			m.mu.Unlock()
		}()
	}
	f.waiters++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		f.waiters--
		if f.waiters == 0 && m.searches[key] == f {
			delete(m.searches, key)
			f.cancel()
		}
	}()
	select {
	case <-parent.Done():
		return 0, nil, parent.Err()
	case <-f.done:
		return f.code, f.data, f.err
	}
}
