// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
	"os"
	"path/filepath"
	"sort"
	"time"
)

type alertDisposition struct {
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Until  int64  `json:"until"`
}
type alertNotice struct {
	Repeats int `json:"repeats"`
	activeAlert
	ID      string           `json:"id"`
	Since   int64            `json:"since"`
	Level   string           `json:"level"`
	Message string           `json:"message"`
	Mark    alertDisposition `json:"mark"`
}

func (c *Controller) alertStart(k alertKey, t time.Time) {
	if c.console.starts == nil {
		c.console.starts = map[alertKey]int64{}
	}
	c.console.starts[k] = t.UnixNano()
}
func (c *Controller) notice(k alertKey, now int64) alertNotice {
	start := c.console.starts[k]
	level, category, msg := eventLabels(k.Kind, k.Source)
	if detail, ok := c.alerts[k].(string); ok && category == "存储异常" && detail != "" && detail != msg {
		msg += " · " + detail
	}
	id := model.Hash([]any{k, start, level})
	mark := c.console.dispositions[id]
	if mark.Until != 0 && mark.Until <= now {
		mark = alertDisposition{}
	}
	return alertNotice{Repeats: max(1, c.console.repeats[k]), activeAlert: activeAlert{alertKey: k, Incident: c.incidents[k]}, ID: id, Since: start / 1e6, Level: level, Message: msg, Mark: mark}
}
func (c *Controller) restoreMarks() error {
	if _, err := c.journal.db.Exec("CREATE TABLE IF NOT EXISTS alert_marks (id TEXT PRIMARY KEY,actor TEXT,action TEXT,until_ms INTEGER,at INTEGER)"); err != nil {
		return err
	}
	rows, err := c.journal.db.Query("SELECT id,actor,action,until_ms FROM alert_marks ORDER BY at DESC LIMIT 4096")
	if err != nil {
		return err
	}
	defer rows.Close()
	c.console.dispositions = map[string]alertDisposition{}
	for rows.Next() {
		var id string
		var d alertDisposition
		if err = rows.Scan(&id, &d.Actor, &d.Action, &d.Until); err != nil {
			return err
		}
		c.console.dispositions[id] = d
	}
	return rows.Err()
}
func (c *Controller) consolePulse(s session) map[string]any {
	t := time.Now().UnixMilli()
	c.metricsMu.RLock()
	alerts := []alertNotice{}
	for k := range c.alerts {
		a := c.notice(k, t)
		if s.Role != "admin" {
			a.Mark.Actor = ""
		}
		alerts = append(alerts, a)
	}
	c.metricsMu.RUnlock()
	sort.Slice(alerts, func(i, j int) bool { return alerts[i].Since > alerts[j].Since })
	n := 0
	c.console.mu.Lock()
	for _, v := range c.console.tasks {
		if s.Role == "admin" || s.User == v.Actor {
			n++
		}
	}
	c.console.mu.Unlock()
	return map[string]any{"now": t, "alerts": alerts, "running": n, "task_version": c.console.taskVersion.Load()}
}
func (c *Controller) consoleAlert(q consoleQuery, s session) (any, error) {
	now := time.Now().UnixMilli()
	d := alertDisposition{Actor: s.User, Action: q.Action}
	switch q.Action {
	case "ack":
	case "mute":
		if q.Minutes != 15 && q.Minutes != 60 && q.Minutes != 240 && q.Minutes != 1440 {
			return nil, errors.New("请选择有效的静默期限")
		}
		d.Until = now + int64(q.Minutes)*60000
	case "resume":
		d = alertDisposition{}
	default:
		return nil, errors.New("未知告警操作")
	}
	if c.journal == nil {
		return nil, errors.New("事件库不可用")
	}
	c.console.markMu.Lock()
	defer c.console.markMu.Unlock()
	c.metricsMu.RLock()
	var target alertNotice
	for k := range c.alerts {
		a := c.notice(k, now)
		if a.ID == q.ID {
			target = a
			break
		}
	}
	c.metricsMu.RUnlock()
	if target.ID == "" {
		return nil, errors.New("告警已变化，请重新核对")
	}
	op := newLocal(s, "node", "alert."+q.Action, target.Node+" · "+target.Message)
	op.Request = target.ID
	op.Note = fmt.Sprintf("静默分钟数 %d", q.Minutes)
	if _, err := c.journal.db.Exec("INSERT OR REPLACE INTO alert_marks(id,actor,action,until_ms,at) VALUES(?,?,?,?,?)", q.ID, d.Actor, d.Action, d.Until, now); err != nil {
		return nil, errors.New("告警处理记录保存失败")
	}
	c.metricsMu.Lock()
	if c.console.dispositions == nil {
		c.console.dispositions = map[string]alertDisposition{}
	}
	if len(c.console.dispositions) >= 4096 {
		active := map[string]alertDisposition{}
		for k := range c.alerts {
			a := c.notice(k, now)
			if a.Mark.Action != "" {
				active[a.ID] = a.Mark
			}
		}
		c.console.dispositions = active
	}
	c.console.dispositions[q.ID] = d
	c.metricsMu.Unlock()
	if c.recordLocal(op) != nil {
		return nil, errors.New("告警标记已保存，操作审计写入异常")
	}
	return map[string]bool{"ok": true}, nil
}

func (c *Controller) consoleHealth(s session) map[string]any {
	p := &c.console
	now := time.Now()
	c.mu.Lock()
	online := 0
	for _, v := range c.sessions {
		if now.Before(v.Expires) {
			online++
		}
	}
	c.mu.Unlock()
	statuses := []map[string]any{}
	c.metricsMu.RLock()
	for _, list := range [][]platform.Node{c.Config.Backends, c.Config.Gateways} {
		for _, n := range list {
			h := c.history[n.Name]
			var a Sample
			if len(h) > 0 {
				a = h[len(h)-1]
			}
			statuses = append(statuses, map[string]any{"name": n.Name, "ok": !a.Time.IsZero() && a.Error == "" && now.Sub(a.Time) <= max(3*c.Config.Interval, 30*time.Second), "at": a.Time.UnixMilli(), "version": a.Status["version"], "schema": a.Status["workspace_schema"], "backend": c.isBackend(n.Name)})
		}
	}
	c.metricsMu.RUnlock()
	c.syncMu.Lock()
	syncAt := c.syncAt
	c.syncMu.Unlock()
	out := map[string]any{"now": now.UnixMilli(), "started": p.started.UnixMilli(), "version": Version, "collected": p.collect.Load(), "scheduler": p.scheduler.Load(), "sync": syncAt.UnixMilli(), "nodes": statuses, "backup": c.backupSummary(), "resources": platform.Resources(), "db_ok": c.journal != nil && !p.failed.Load(), "audit_ok": c.auditing.problem.Load() == nil && c.auditing.pruneErr.Load() == nil, "stored": p.stored.Load(), "cleaned": p.cleaned.Load(), "audit_pruned": c.auditing.cleanup.Load()}
	if s.Role != "admin" && s.Role != "operator" {
		return out
	}
	out["online"] = online
	if c.journal != nil {
		out["sqlite_version"] = c.journal.sqliteVersion
	}
	if path := c.auditing.file; path != "" {
		root := filepath.Dir(path)
		if s.Role == "admin" {
			out["root"] = root
		}
		if info, e := os.Stat(path); e == nil {
			out["db"] = info.Size()
		}
		if info, e := os.Stat(path + "-wal"); e == nil {
			out["wal"] = info.Size()
		}
		if total, free, e := diskCapacity(root); e == nil {
			out["total"] = total
			out["free"] = free
		}
	}
	c.backups.mu.Lock()
	var jobs []*backupJob
	for _, j := range c.backups.jobs {
		jobs = append(jobs, j)
	}
	c.backups.mu.Unlock()
	var size int64
	for _, j := range jobs {
		if !j.mu.TryLock() {
			out["incomplete"] = true
			continue
		}
		for _, f := range j.state.Files {
			size += f.Size
		}
		j.mu.Unlock()
	}
	out["backup_bytes"] = size
	return out
}
func (c *Controller) watchConsole(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.consoleSignals(now)
		}
	}
}
func (c *Controller) consoleSignals(now time.Time) {
	p := &c.console
	delayed := func(t int64, after time.Duration) bool {
		if t == 0 {
			return now.Sub(p.started) > after
		}
		return now.Sub(time.UnixMilli(t)) > after
	}
	age := max(3*c.Config.Interval, 30*time.Second)
	total, free, diskErr := diskCapacity(filepath.Dir(c.auditing.file))
	backupUnavailable := false
	if c.Config.BackupDir != "" {
		st, e := os.Lstat(c.Config.BackupDir)
		backupUnavailable = e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0
	}
	c.metricsMu.Lock()
	offline := len(c.Config.Backends) > 0
	for _, n := range c.Config.Backends {
		h := c.history[n.Name]
		if len(h) > 0 && h[len(h)-1].Error == "" && now.Sub(h[len(h)-1].Time) < age {
			offline = false
		}
	}
	for k := range p.starts {
		if _, active := c.alerts[k]; !active {
			delete(p.starts, k)
			delete(p.repeats, k)
		}
	}
	for kind, on := range map[string]bool{
		"controller_collect":   delayed(p.collect.Load(), age),
		"controller_scheduler": delayed(p.scheduler.Load(), 30*time.Second),
		"controller_events":    p.failed.Load(),
		"controller_audit":     c.auditing.problem.Load() != nil || c.auditing.pruneErr.Load() != nil,
		"backup_directory":     backupUnavailable,
		"controller_disk":      diskErr != nil || total == 0 || free < c.Config.reserve,
		"controller_backends":  offline && now.Sub(p.started) > age,
	} {
		c.alert("控制器", kind, on, nil)
	}
	c.metricsMu.Unlock()
	c.flushEvents()
}
