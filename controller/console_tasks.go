// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"hmengine-dns/controller/internal/audit"
	"sort"
	"strings"
	"time"
)

type consoleTask struct {
	Source             string `json:"source"`
	Revision           uint64 `json:"revision,omitempty"`
	Count              int    `json:"count,omitempty"`
	PendingPublication bool   `json:"pending_publication,omitempty"`
	ID                 string `json:"id"`
	Key                string `json:"key"`
	At                 int64  `json:"at"`
	Duration           int64  `json:"duration"`
	Action             string `json:"action"`
	Result             string `json:"result"`
	Actor              string `json:"actor"`
	Target             string `json:"target"`
	Group              string `json:"group"`
	Message            string `json:"message"`
	Check              string `json:"check"`
}

func (c *Controller) consoleTasks(ctx context.Context, me session) (any, error) {
	list := []consoleTask{}
	c.console.mu.Lock()
	for _, v := range c.console.tasks {
		if me.Role == "admin" || v.Actor == me.User {
			list = append(list, v)
		}
	}
	c.console.mu.Unlock()
	if c.journal == nil {
		return nil, errors.New("任务历史不可用")
	}
	// 先按权限取记录，避免其他用户的活动挤掉本人的未决结果。
	query := "SELECT origin,data FROM (SELECT 'node' origin,at,data FROM node_log UNION ALL SELECT 'admin',at,data FROM admin_audit) ORDER BY at DESC LIMIT 500"
	var args []any
	if me.Role != "admin" {
		query = "SELECT origin,data FROM (SELECT 'node' origin,at,data FROM node_log WHERE json_extract(CAST(data AS TEXT),'$.actor')=? UNION ALL SELECT 'admin',at,data FROM admin_audit WHERE actor=?) ORDER BY at DESC LIMIT 500"
		args = []any{me.User, me.User}
	}
	rows, err := c.journal.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.New("读取操作历史失败")
	}
	defer rows.Close()
	for rows.Next() {
		var origin string
		var raw []byte
		if rows.Scan(&origin, &raw) != nil {
			return nil, errors.New("读取操作记录失败")
		}
		var t consoleTask
		if origin == "node" {
			var a nodeOutcome
			if json.Unmarshal(raw, &a) != nil {
				continue
			}
			t = consoleTask{Source: "node", Group: a.Group, Count: a.Count, Key: a.ID, ID: a.ID, At: a.Time, Actor: a.Actor, Target: a.Name, Action: a.Action, Result: a.Result, Duration: a.Duration, Message: a.Message, Check: "node"}
		} else {
			var a localAudit
			if json.Unmarshal(raw, &a) != nil {
				continue
			}
			t = consoleTask{Source: "admin", Revision: a.Revision, Count: a.Count, PendingPublication: a.Result == "partial" && a.Revision > 0, Key: a.ID, ID: a.Request, At: a.At, Actor: a.Actor, Target: a.Node, Group: a.Group, Action: a.Action, Result: a.Result, Message: a.Note}
			if a.Duration != nil {
				t.Duration = *a.Duration
			}
			if t.ID == "" {
				t.ID = t.Key
			}
			if (a.Receipt != "" || a.RequestHash != "") && me.User == a.Actor {
				t.Check = "business"
			}
			if a.Action == "backup.restore" && me.User == a.Actor && a.Request != "" && a.Group != "" {
				t.Check = "restore"
			}
		}
		if me.Role != "admin" && t.Actor != me.User {
			continue
		}
		if t.Result != "unknown" && t.Result != "timeout" && t.Result != "running" && !(t.Result == "partial" && (t.Check == "business" || t.Check == "restore")) {
			t.Check = ""
		}
		list = append(list, t)
	}
	if rows.Err() != nil {
		return nil, errors.New("读取任务中断")
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].At > list[j].At })
	return map[string]any{"items": list}, nil
}

// 只读核对原操作，绝不重放写入。原始审计结果保留，核对结果另记。
func (c *Controller) taskReceipt(ctx context.Context, q consoleQuery, s session) (any, error) {
	var a localAudit
	var raw []byte
	if c.journal == nil || c.journal.db.QueryRowContext(ctx, "SELECT data FROM admin_audit WHERE id=? AND actor=?", q.ID, s.User).Scan(&raw) != nil || json.Unmarshal(raw, &a) != nil || a.Request == "" || a.Group == "" || len(a.RequestHash) != 64 && (len(a.Receipt) != 64 || !strings.HasSuffix(a.Object, "/apply")) {
		return nil, errors.New("没有可用的原始回执")
	}
	var result struct {
		Committed bool   `json:"committed"`
		Published *bool  `json:"published,omitempty"`
		Revision  uint64 `json:"revision"`
	}
	var target string
	if len(a.RequestHash) == 64 {
		ok, rev, node, e := c.businessReceipt(ctx, a.Group, a.Request, s.User, a.RequestHash)
		if e != nil && len(a.Receipt) != 64 {
			return nil, e
		}
		result.Committed, result.Revision, target = ok, rev, node
	}
	if !result.Committed && len(a.Receipt) == 64 {
		_, node, e := c.managementTarget(ctx, a.Node, true, a.Group)
		if e != nil {
			return nil, e
		}
		body, _ := json.Marshal(map[string]string{"mode": "receipt", "actor": s.User, "id": a.Request, "fingerprint": a.Receipt})
		code, reply, e := c.call(ctx, node, "POST", "/api/workspace", body, nil)
		if e != nil || code != 200 || json.Unmarshal(reply, &result) != nil {
			return nil, errors.New("暂时无法核对，请查看操作审计")
		}
		target = node.Name
	}
	if result.Committed {
		status, err := c.liveNode(ctx, target)
		published := err == nil && haModern(status) && haPublication(status) && haNumber(status["published_revision"]) >= result.Revision
		if a.Result == "partial" || err == nil && haModern(status) {
			result.Published = &published
		}
		op := newLocal(s, "business", "task.confirm", audit.Short(a.Action, 64))
		op.Group = a.Group
		op.Request = a.Request
		op.Node = target
		if result.Published != nil && !*result.Published {
			op.Result = "partial"
			op.Note = "业务已提交，解析发布待核对"
		}
		op.Revision = result.Revision
		op.At = time.Now().UnixMilli()
		if c.recordLocal(op) != nil {
			return nil, errors.New("已核实提交，审计写入异常")
		}
	}
	return result, nil
}

func (c *Controller) trackTask(t consoleTask) func() {
	c.console.mu.Lock()
	if c.console.tasks == nil {
		c.console.tasks = map[string]consoleTask{}
	}
	t.Source = "active"
	c.console.tasks[t.Key] = t
	c.console.taskVersion.Add(1)
	c.console.mu.Unlock()
	return func() {
		c.console.mu.Lock()
		delete(c.console.tasks, t.Key)
		c.console.taskVersion.Add(1)
		c.console.mu.Unlock()
	}
}
