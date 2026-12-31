// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/controller/internal/audit"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type auditManager struct {
	file              string
	mu                sync.Mutex
	cache             map[string]*auditSnapshot
	queries, exports  atomic.Int32
	cleanup           atomic.Int64
	problem, pruneErr atomic.Pointer[string]
	failures          map[string]*localAudit
}
type localAudit struct {
	RequestHash string `json:"request_hash,omitempty"`
	Receipt     string `json:"receipt,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
	Attempt     int    `json:"attempt,omitempty"`
	flushed     int
	audit.Row
	Group   string         `json:"scope,omitempty"`
	Request string         `json:"request,omitempty"`
	Agent   string         `json:"agent,omitempty"`
	Session string         `json:"session,omitempty"`
	Note    string         `json:"note,omitempty"`
	Changes []audit.Change `json:"changes,omitempty"`
}
type auditWriter struct {
	committed   *commitReply
	requestHash string
	http.ResponseWriter
	code    int
	outcome *audit.Row
}

func (w *auditWriter) WriteHeader(n int) {
	if w.code == 0 {
		w.code = n
	}
	w.ResponseWriter.WriteHeader(n)
}
func (w *auditWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return w.ResponseWriter.Write(p)
}
func (w *auditWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (w *auditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func statusOf(w http.ResponseWriter) int {
	if a, ok := w.(*auditWriter); ok && a.code > 0 {
		return a.code
	}
	return 200
}
func auditResult(code int) string {
	switch {
	case code == 401 || code == 403 || code == 429:
		return "denied"
	case code == 504:
		return "timeout"
	case code >= 500:
		return "unknown"
	case code >= 400:
		return "failed"
	default:
		return "success"
	}
}
func auditDefaults(cfg *Config) error {
	for _, f := range []struct {
		v        *int
		def, max int
	}{{&cfg.AuditDays, 30, 3650}, {&cfg.LoginDays, 30, 3650}, {&cfg.AuditLimit, 100000, 1000000}, {&cfg.LoginLimit, 50000, 1000000}} {
		if *f.v == 0 {
			*f.v = f.def
		}
		if *f.v < 1 || *f.v > f.max {
			return errors.New("审计保留天数须为 1 至 3650，条数须为 1 至 1000000")
		}
	}
	return nil
}
func (c *Controller) initAudit(db *sql.DB, path string) error {
	if e := auditDefaults(&c.Config); e != nil {
		return e
	}
	c.auditing.file = path
	for _, name := range []string{"admin_audit", "login_audit"} {
		if _, e := db.Exec("CREATE TABLE IF NOT EXISTS " + name + "(id TEXT PRIMARY KEY,at INTEGER NOT NULL,actor TEXT NOT NULL,data BLOB NOT NULL);CREATE INDEX IF NOT EXISTS " + name + "_time ON " + name + "(at DESC,id DESC);CREATE INDEX IF NOT EXISTS " + name + "_actor ON " + name + "(actor,at DESC)"); e != nil {
			return e
		}
	}
	return nil
}
func (c *Controller) pruneAudit(now time.Time) (err error) {
	if c.journal != nil {
		_, _ = c.journal.db.Exec("DELETE FROM alert_marks WHERE id IN (SELECT id FROM alert_marks ORDER BY at DESC LIMIT 500 OFFSET 4096)")
	}
	defer func() {
		if err != nil {
			v := err.Error()
			c.auditing.pruneErr.Store(&v)
		} else {
			c.auditing.cleanup.Store(now.UnixMilli())
			c.auditing.pruneErr.Store(nil)
		}
	}()
	db := c.journal.db
	for _, table := range []string{"node_log", "admin_audit", "login_audit"} {
		days := c.Config.AuditDays
		if table == "login_audit" {
			days = c.Config.LoginDays
		}
		if _, err = db.Exec("DELETE FROM "+table+" WHERE id IN (SELECT id FROM "+table+" WHERE at<? ORDER BY at,id LIMIT 500)", now.AddDate(0, 0, -days).UnixMilli()); err != nil {
			return err
		}
	}
	if _, err = db.Exec("DELETE FROM login_audit WHERE id IN (SELECT id FROM login_audit ORDER BY at DESC,id DESC LIMIT 500 OFFSET ?)", c.Config.LoginLimit); err != nil {
		return err
	}
	// 节点回执与操作共享容量，按时间保留最新的条目。
	for _, name := range []string{"node_log", "admin_audit"} {
		if _, err = db.Exec("DELETE FROM "+name+" WHERE id IN (SELECT id FROM (SELECT 'node_log' AS tab,id,at FROM node_log UNION ALL SELECT 'admin_audit',id,at FROM admin_audit ORDER BY at DESC,id DESC,tab LIMIT 500 OFFSET ?) WHERE tab=?)", c.Config.AuditLimit, name); err != nil {
			return err
		}
	}
	return nil
}
func newLocal(s session, category, action, object string) localAudit {
	return localAudit{Row: audit.Row{ID: operationID(), At: time.Now().UnixMilli(), Source: "web", Actor: s.User, Node: "controller", IP: s.Remote, Action: action, Category: category, Object: audit.Short(object, 240), Result: "success"}}
}
func (c *Controller) recordLocal(a localAudit) error {
	if c.journal == nil {
		return nil
	}
	if a.Risk == "" {
		a.Risk = audit.Risk(a.Action, a.Count)
	}
	table := "admin_audit"
	if a.Category == "login" {
		table = "login_audit"
	} else {
		defer c.console.taskVersion.Add(1)
	}
	data, e := json.Marshal(a)
	if e == nil {
		_, e = c.journal.db.Exec("INSERT INTO "+table+"(id,at,actor,data) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", a.ID, a.At, a.Actor, data)
	}
	if e != nil {
		msg := "控制器审计存储失败"
		c.auditing.problem.Store(&msg)
		log.Print(msg)
		return e
	}
	c.auditing.problem.Store(nil)
	c.console.stored.Store(time.Now().UnixMilli())
	if a.Risk == "high" && a.Result == "success" && a.Category != "login" {
		ref := a.ID
		if a.Request != "" {
			ref = a.Request
		}
		c.riskNotice(a.Node, ref)
	}
	return nil
}
func (c *Controller) riskNotice(name, id string) {
	c.metricsMu.Lock()
	for _, ev := range c.events {
		if ev["kind"] == "audit_risk" && ev["value"] == id && ev["node"] == name {
			c.metricsMu.Unlock()
			return
		}
	}
	c.event(name, "audit_risk", id)
	c.metricsMu.Unlock()
	c.flushEvents()
}

func (c *Controller) expireAuditSessions() {
	now := time.Now()
	var expired []session
	c.mu.Lock()
	for id, s := range c.sessions {
		if !now.Before(s.Expires) {
			delete(c.sessions, id)
			expired = append(expired, s)
		}
	}
	c.mu.Unlock()
	for _, s := range expired {
		c.accessLog(nil, s, "expire", "success", "会话到期")
	}
	c.flushAccess(now)
}
func (c *Controller) flushAccess(now time.Time) {
	a := &c.auditing
	var pending []localAudit
	a.mu.Lock()
	for key, snap := range a.cache {
		if now.Sub(snap.at) > 3*time.Minute {
			delete(a.cache, key)
		}
	}
	for key, v := range a.failures {
		if v.Count > 1 && v.Count != v.flushed {
			v.flushed = v.Count
			pending = append(pending, *v)
		}
		if now.UnixMilli()/60000 != v.At/60000 {
			delete(a.failures, key)
		}
	}
	a.mu.Unlock()
	for _, v := range pending {
		c.recordLocal(v)
	}
}

// 浏览器提供的标识仅用于展示，不能用于身份校验，不原样保存任意请求头。
func agentSummary(raw string) string {
	browser, osName := "其他客户端", "其他系统"
	for _, entry := range [][2]string{{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"CriOS/", "Chrome"}, {"Safari/", "Safari"}} {
		if strings.Contains(raw, entry[0]) {
			browser = entry[1]
			break
		}
	}
	for _, entry := range [][2]string{{"Android", "Android"}, {"iPhone", "iOS"}, {"iPad", "iPadOS"}, {"Windows", "Windows"}, {"Mac OS", "macOS"}, {"Linux", "Linux"}} {
		if strings.Contains(raw, entry[0]) {
			osName = entry[1]
			break
		}
	}
	return browser + " · " + osName
}
func (c *Controller) accessLog(r *http.Request, s session, action, result, reason string) {
	if c.journal == nil {
		return
	}
	s.User = audit.Short(strings.TrimSpace(s.User), 128)
	item := newLocal(s, "login", action, "控制器")
	item.Note = reason
	item.Result = result
	item.Count = 1
	if s.DiagnosticSession != "" {
		item.Session = model.Hash("access/" + s.DiagnosticSession)[:12]
	}
	if r != nil {
		item.Agent = agentSummary(r.UserAgent())
		item.IP = platform.IP(r.RemoteAddr).String()
		if action == "permission" {
			item.Object = r.URL.Path
		}
	}
	if action == "expire" {
		item.At = s.Expires.UnixMilli()
		item.Source = "system"
	}
	if result != "success" {
		item.Risk = "important"
		key := model.Hash([]any{item.IP, item.Actor, item.Action, item.Object, item.At / 60000})
		a := &c.auditing
		a.mu.Lock()
		if a.failures == nil {
			a.failures = map[string]*localAudit{}
		}
		if v := a.failures[key]; v != nil {
			v.Count++
			a.mu.Unlock()
			return
		}
		if len(a.failures) >= 2048 {
			key = "overflow"
			if v := a.failures[key]; v != nil {
				v.Count++
				a.mu.Unlock()
				return
			}
			item.Actor = ""
			item.IP = ""
			item.Note = "高频失败合并"
			item.Agent = ""
			item.Session = ""
		}
		copy := item
		a.failures[key] = &copy
		a.mu.Unlock()
	}
	c.recordLocal(item)
}

// 只读取必要的命令字段。不得将完整请求、Cookie、导入内容或登录口令写入本地审计。
func (c *Controller) trackProxy(r *http.Request, s session, path string, body []byte) func(http.ResponseWriter, string) {
	if c.journal == nil {
		return nil
	}
	var v struct {
		ID, Mode, Action string
		IDs              []string
		Expected         uint64
	}
	_ = json.Unmarshal(body, &v)
	category := map[string]string{"records": "record", "common_records": "common", "blocks": "block", "zones": "zone", "views": "view", "policies": "policy", "routing": "routing", "backup": "backup"}[strings.Split(strings.TrimPrefix(path, "/api/"), "/")[0]]
	op := v.Action
	request := ""
	switch {
	case strings.HasSuffix(path, "/apply") || path == "/api/state" && r.Method == "PUT" || path == "/api/backup/restore":
		request = v.ID
		if op == "" {
			op = "update"
		}
		if category == "" {
			category = "business"
		}
		if path == "/api/backup/restore" {
			op = "restore"
		}
	case strings.HasSuffix(path, "/query") && (v.Mode == "export" || v.Mode == "batch_export" || v.Mode == "link_export"):
		op = "export"
	case path == "/api/routing/test" || path == "/api/routing/refresh":
		category = "routing"
		op = strings.TrimPrefix(path, "/api/routing/")
		request = "manual-" + model.Hash([]string{s.User, v.ID})
	case path == "/api/backup":
		category = "backup"
		op = "download"
	case path == "/api/control":
		category = "node"
		request = v.ID
	default:
		return nil
	}
	if len(op) > 48 || strings.IndexFunc(op, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') }) >= 0 {
		op = "update"
	}
	a := newLocal(s, category, category+"."+op, path)
	a.Group = r.URL.Query().Get("group")
	a.Request = audit.Short(request, 128)
	if value := r.Header.Get("X-HM-Receipt"); len(value) == 64 && strings.HasSuffix(path, "/apply") {
		a.Receipt = value
	}

	if path == "/api/control" {
		a.Action = op
	}
	a.Count = len(v.IDs)
	start := time.Now()
	tid := request
	if tid == "" {
		tid = a.ID
	}
	done := c.trackTask(consoleTask{Key: a.ID, ID: tid, At: a.At, Actor: a.Actor, Action: a.Action, Group: a.Group, Target: r.URL.Query().Get("node"), Result: "running"})
	return func(w http.ResponseWriter, node string) {
		defer done()
		a.Node = node
		if aw, ok := w.(*auditWriter); ok && aw.requestHash != "" {
			a.RequestHash = aw.requestHash
			if a.Group == "" {
				a.Group = w.Header().Get("X-HM-Management-Key")
			}
		}
		code := statusOf(w)
		a.Result = auditResult(code)
		a.Note = fmt.Sprintf("HTTP %d", code)
		if aw, ok := w.(*auditWriter); ok && aw.committed != nil && aw.committed.ID == request {
			a.Result = "partial"
			a.Revision = aw.committed.Revision
			a.Note = fmt.Sprintf("业务版本 %d 已提交，解析发布待核对", a.Revision)
		} else if code >= 400 {
			a.Note += map[int]string{400: " · 请求校验未通过", 403: " · 权限不足", 409: " · 版本、预览或配置冲突", 429: " · 操作过于频繁", 502: " · 节点通信异常", 503: " · 服务不可用"}[code]
		}
		d := time.Since(start).Milliseconds()
		a.Duration = &d
		if aw, ok := w.(*auditWriter); ok && aw.outcome != nil {
			a.Revision = aw.outcome.Revision
			a.Count = max(a.Count, aw.outcome.Count)
			if aw.outcome.Risk == "high" {
				a.Risk = "high"
			}
		}
		c.recordLocal(a)
	}
}
func (c *Controller) trackBackup(w http.ResponseWriter, r *http.Request, s session, j *backupJob) func() {
	act := map[string]string{"/api/backups/settings": "settings", "/api/backups/run": "manual", "/api/backups/file": "download"}[r.URL.Path]
	if act == "" {
		return func() {}
	}
	if r.Method == "DELETE" {
		act = "delete"
	}
	a := newLocal(s, "backup", "backup."+act, r.URL.Query().Get("name"))
	j.mu.Lock()
	a.Group = j.state.Key
	before := j.state.Settings
	priorManual := j.state.Manual.ID
	j.mu.Unlock()
	start := time.Now()
	return func() {
		a.Result = auditResult(statusOf(w))
		j.mu.Lock()
		after := j.state.Settings
		if act == "manual" && j.state.Manual.ID != "" && j.state.Manual.ID != priorManual && j.state.Manual.Time >= start.Unix() && a.Result != "failed" {
			a.ID = j.state.Manual.ID
			if j.state.Manual.Error != "" {
				a.Note = j.state.Manual.Error
				a.Result = "failed"
			}
		}
		if act == "manual" && a.Result == "success" && len(j.state.Files) > 0 {
			a.Object = j.state.Files[0].Name
			a.Bytes = j.state.Files[0].Size
		}
		j.mu.Unlock()
		if act == "settings" && a.Result == "success" {
			x, _ := json.Marshal(before)
			y, _ := json.Marshal(after)
			a.Changes = []audit.Change{{Kind: "schedule", ID: "schedule", Before: x, After: y}}
		}
		if a.Object == "" {
			a.Object = "全局备份"
		}
		if a.Note == "" {
			a.Note = fmt.Sprintf("HTTP %d", statusOf(w))
		}
		d := time.Since(start).Milliseconds()
		a.Duration = &d
		c.recordLocal(a)
	}
}

func captureAuditResult(w http.ResponseWriter, raw []byte) {
	var v struct {
		Revision uint64
		Impact   int
		Risk     string
	}
	if a, ok := w.(*auditWriter); ok && json.Unmarshal(raw, &v) == nil {
		a.outcome = &audit.Row{Revision: v.Revision, Count: v.Impact, Risk: v.Risk}
	}
}
