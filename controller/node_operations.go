// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"hmengine-dns/controller/internal/platform"
)

type nodeOperation struct {
	Sort    string          `json:"sort"`
	Desc    bool            `json:"desc"`
	Minutes int             `json:"minutes"`
	Op      string          `json:"op"`
	Node    string          `json:"node"`
	Nodes   []string        `json:"nodes"`
	Action  string          `json:"action"`
	ID      string          `json:"id"`
	Reason  string          `json:"reason"`
	Until   int64           `json:"until"`
	Auto    bool            `json:"auto"`
	Page    int             `json:"page"`
	Size    int             `json:"size"`
	Filter  json.RawMessage `json:"filter"`
	Confirm bool            `json:"confirm"`
}
type nodeOutcome struct {
	Group        string `json:"group,omitempty"`
	Binding      string `json:"binding,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	Expected     *int   `json:"expected,omitempty"`
	Skipped      *int   `json:"skipped,omitempty"`
	FreedBytes   *int64 `json:"freed_bytes,omitempty"`
	PlannedBytes *int64 `json:"bytes,omitempty"`
	Usable       *int   `json:"usable,omitempty"`
	AliasCount   *int   `json:"alias_count,omitempty"`
	IP           string `json:"ip,omitempty"`
	Count        int    `json:"count"`
	High         bool   `json:"high,omitempty"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Actor        string `json:"actor"`
	Action       string `json:"action"`
	Time         int64  `json:"time"`
	Duration     int64  `json:"duration"`
	Result       string `json:"result"`
	Message      string `json:"message"`
	Before       string `json:"before"`
	After        string `json:"after"`
	Details      string `json:"details"`
}
type nodeTicket struct {
	nodeOutcome
	Risk     bool     `json:"risk"`
	Impact   []string `json:"impact"`
	Count    int      `json:"count"`
	payload  []byte
	expected string
	targets  []string
}
type nodeManager struct {
	pauses     sync.Mutex
	mu         sync.Mutex
	tickets    map[string]nodeTicket
	running    map[string]bool
	refresh    sync.Mutex
	refreshGen uint64
	flight     *liveSample
	freshAt    time.Time
	fresh      map[string]map[string]any
	local      []resourcePoint
}

func operationID() string {
	var raw [16]byte
	if _, e := rand.Read(raw[:]); e != nil {
		panic(e)
	}
	return hex.EncodeToString(raw[:])
}

// 高可用操作和存储维护共用节点互斥及唯一请求登记。相同请求返回已记录的结果。
func (c *Controller) reserveNodeCommand(w http.ResponseWriter, row nodeOutcome) func() {
	if c.journal == nil {
		platform.Error(w, 503, errors.New("缺少操作审计，未下发指令"))
		return nil
	}
	c.nodeOps.mu.Lock()
	old, err := c.nodeOutcome(row.ID)
	if err == nil {
		c.nodeOps.mu.Unlock()
		if old.Binding != row.Binding || old.Actor != row.Actor || old.Name != row.Name || old.Action != row.Action {
			platform.Error(w, 409, errors.New("操作 ID 与原请求不一致"))
			return nil
		}
		platform.JSON(w, 200, old)
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) || c.nodeOps.running[row.Name] {
		c.nodeOps.mu.Unlock()
		platform.Error(w, 409, errors.New("请先核对同一节点的操作记录"))
		return nil
	}
	if c.nodeOps.running == nil {
		c.nodeOps.running = map[string]bool{}
	}
	// 同一控制器的跨节点操作 ID 先原子占用，不能由并发请求覆写原始任务。
	data, err := json.Marshal(row)
	if err == nil {
		_, err = c.journal.db.Exec("INSERT INTO node_log(id,node,at,data) VALUES(?,?,?,?)", row.ID, row.Name, row.Time, data)
		if err == nil {
			c.console.taskVersion.Add(1)
		}
	}
	if err != nil {
		c.nodeOps.mu.Unlock()
		platform.Error(w, 503, errors.New("无法登记唯一操作 ID，未下发"))
		return nil
	}
	c.nodeOps.running[row.Name] = true
	c.nodeOps.mu.Unlock()
	return func() { c.nodeOps.mu.Lock(); delete(c.nodeOps.running, row.Name); c.nodeOps.mu.Unlock() }
}

func (c *Controller) nodeLog(row nodeOutcome) error {
	defer c.console.taskVersion.Add(1)
	if c.journal == nil {
		return errors.New("节点审计库不可用")
	}
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	_, err = c.journal.db.Exec("INSERT INTO node_log(id,node,at,data) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", row.ID, row.Name, row.Time, data)
	if err == nil && (row.Result == "success" || row.Result == "partial") && row.High {
		c.riskNotice(row.Name, row.ID)
	}
	return err
}
func (c *Controller) nodeOutcome(id string) (nodeOutcome, error) {
	var raw []byte
	var row nodeOutcome
	if c.journal == nil {
		return row, errors.New("节点审计库不可用")
	}
	if e := c.journal.db.QueryRow("SELECT data FROM node_log WHERE id=?", id).Scan(&raw); e != nil {
		return row, e
	}
	return row, json.Unmarshal(raw, &row)
}
func (c *Controller) nodeLogs(name string, page int) ([]nodeOutcome, error) {
	if c.journal == nil {
		return nil, errors.New("节点审计库不可用")
	}
	if page < 1 || page > 1000000 {
		page = 1
	}
	rows, err := c.journal.db.Query("SELECT data FROM node_log WHERE (?='' OR node=?) ORDER BY at DESC,id DESC LIMIT 26 OFFSET ?", name, name, (page-1)*25)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []nodeOutcome{}
	for rows.Next() {
		var raw []byte
		var v nodeOutcome
		if e := rows.Scan(&raw); e != nil {
			return nil, e
		}
		if e := json.Unmarshal(raw, &v); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (c *Controller) liveNode(ctx context.Context, name string) (map[string]any, error) {
	node, ok := c.node(name)
	if !ok {
		return nil, errors.New("节点未纳管")
	}
	code, raw, err := c.call(ctx, node, "GET", "/api/status", nil, nil)
	var st map[string]any
	if err != nil || code != 200 || json.Unmarshal(raw, &st) != nil || c.checkIdentity(name, st) != nil {
		return nil, errors.New("无法确认当前节点身份和状态")
	}
	return st, nil
}
func (c *Controller) liveNodes(ctx context.Context) map[string]map[string]any {
	targets := append(slices.Clone(c.Config.Backends), c.Config.Gateways...)
	values := make([]map[string]any, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	for i, n := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			values[i], _ = c.liveNode(ctx, n.Name)
		}()
	}
	wg.Wait()
	out := map[string]map[string]any{}
	for i, n := range targets {
		out[n.Name] = values[i]
	}
	return out
}
func describeNode(st map[string]any) string {
	if st == nil {
		return "未知"
	}
	if st["backends"] != nil {
		return fmt.Sprintf("缓存 %v 条", st["cache_entries"])
	}
	if st["maintenance"] != nil {
		return "维护中"
	}
	if st["paused"] == true {
		return "已暂停"
	}
	if st["storage_healthy"] == false {
		return "存储异常"
	}
	return fmt.Sprintf("提供解析 · 业务 %v", st["revision"])
}
func (c *Controller) pauseImpact(states map[string]map[string]any, targets []string) ([]string, bool) {
	var notes []string
	risk := len(c.Config.Gateways) == 0
	if risk {
		notes = append(notes, "未纳管网关，无法确认下游影响")
	}
	for _, gateway := range c.Config.Gateways {
		status := states[gateway.Name]
		peers, _ := status["backends"].([]any)
		if len(peers) == 0 {
			risk = true
			notes = append(notes, gateway.Name+" · 无法核对后端连接")
			continue
		}
		before, after, affected := 0, 0, false
		for _, v := range peers {
			p, _ := v.(map[string]any)
			name, _ := p["name"].(string)
			targeted := slices.Contains(targets, name)
			affected = affected || targeted
			ready, known := p["ready"].(bool)
			if !known {
				risk = true
				ready = p["healthy"] == true
			}
			if ready {
				before++
				other := states[name]
				if !targeted && other != nil && other["paused"] == false && other["dns_ready"] != false && other["storage_healthy"] == true && other["cluster_id"] == p["cluster_id"] {
					after++
				}
			}
		}
		if !affected {
			continue
		}
		text := fmt.Sprintf("%s · 可转发 %d/%d → %d/%d", gateway.Name, before, len(peers), after, len(peers))
		if after == 0 {
			risk = true
			text += " · 可能没有可转发后端。全部心跳不健康后将进入故障缓存模式，未命中返回 SERVFAIL"
		}
		notes = append(notes, text)
	}
	cluster, high := c.haImpact(states, targets)
	return append(notes, cluster...), risk || high
}
func (c *Controller) previewNode(ctx context.Context, q nodeOperation, user string) ([]nodeTicket, error) {
	manager := &c.nodeOps
	if len(q.Nodes) == 0 || len(q.Nodes) > 256 || len(q.Filter) > 4096 || len(q.Reason) > 1024 {
		return nil, errors.New("请选择有效节点和条件")
	}
	if q.Action != "refresh" && q.Action != "resume" && q.Action != "pause" && q.Action != "maintenance" && q.Action != "clear" {
		return nil, errors.New("不支持的节点动作")
	}
	if q.Action == "maintenance" && (strings.TrimSpace(q.Reason) == "" || (q.Auto || q.Until != 0) && q.Until <= time.Now().Unix()) {
		return nil, errors.New("请填写维护原因，预计恢复时间须晚于当前时间")
	}
	seen := map[string]bool{}
	for _, name := range q.Nodes {
		if _, ok := c.node(name); !ok || seen[name] || c.isBackend(name) == (q.Action == "clear") {
			return nil, errors.New("目标重复或类型不符")
		}
		seen[name] = true
	}
	states := c.liveNodes(ctx)
	var impact []string
	var high bool
	if q.Action == "maintenance" || q.Action == "pause" {
		impact, high = c.pauseImpact(states, q.Nodes)
	}
	result := []nodeTicket{}
	for _, name := range q.Nodes {
		st := states[name]
		plan := nodeTicket{nodeOutcome: nodeOutcome{ID: operationID(), Name: name, Time: time.Now().UnixMilli(), Action: q.Action, Actor: user, Before: describeNode(st)}, Risk: high || len(q.Nodes) > 1, Impact: impact, targets: q.Nodes}
		node, _ := c.node(name)
		if st == nil || st["node_schema"] != float64(1) {
			plan.Result = "skipped"
			plan.Message = "节点不可用或版本不支持此操作"
		} else if q.Action == "clear" {
			if st["cache_schema"] != float64(2) && cacheNeedsV2(q.Filter) {
				plan.Result = "skipped"
				plan.Message = "该网关不支持所选清理条件，请分开预览"
				result = append(result, plan)
				continue
			}
			data := map[string]any{"id": plan.ID, "actor": user, "filter": q.Filter}
			raw, _ := json.Marshal(data)
			code, reply, e := c.call(ctx, node, "POST", "/api/cache/preview", raw, nil)
			var res struct {
				Token, Error string
				Bytes        *int64
				Usable       *int
				AliasCount   *int `json:"alias_count"`
				Count        int
				Outage       bool
				Filter       json.RawMessage
			}
			if e != nil || json.Unmarshal(reply, &res) != nil || code != 200 || res.Token == "" {
				plan.Result = "skipped"
				plan.Message = "清理条件核验失败 " + res.Error
			} else {
				plan.Count = res.Count
				plan.Expected = &res.Count
				plan.PlannedBytes = res.Bytes
				plan.Usable = res.Usable
				plan.AliasCount = res.AliasCount
				plan.Details = string(res.Filter)
				plan.Risk = true
				if res.Outage {
					plan.Impact = []string{"网关处于故障缓存模式，清理会影响已有解析能力"}
				}
				data["token"] = res.Token
				plan.payload, _ = json.Marshal(data)
			}
		} else {
			plan.expected, _ = st["control_state"].(string)
			if plan.expected == "" {
				plan.Result = "skipped"
				plan.Message = "节点缺少状态标识"
			}
			if q.Action == "pause" && st["paused"] == true || q.Action == "resume" && st["paused"] == false {
				plan.Result = "skipped"
				plan.Message = "节点已处于目标状态"
			}
			if q.Action == "maintenance" {
				plan.Details = q.Reason
				if q.Until > 0 {
					plan.Details += " · " + time.Unix(q.Until, 0).Format("2006-01-02 15:04")
				}
				if q.Auto {
					plan.Details += " · 自动恢复"
				}
				plan.Risk = true
			}
			plan.payload, _ = json.Marshal(map[string]any{"id": plan.ID, "actor": user, "action": q.Action, "reason": q.Reason, "until": q.Until, "auto": q.Auto, "expected": plan.expected})
		}
		result = append(result, plan)
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.tickets == nil {
		manager.tickets = map[string]nodeTicket{}
		if manager.running == nil {
			manager.running = map[string]bool{}
		}
	}
	for k, t := range manager.tickets {
		if time.Since(time.UnixMilli(t.Time)) > 2*time.Minute {
			delete(manager.tickets, k)
		}
	}
	if len(manager.tickets)+len(result) > 4096 {
		return nil, errors.New("待确认操作过多")
	}
	for _, v := range result {
		if v.Result == "" {
			manager.tickets[v.ID] = v
		}
	}
	return result, nil
}
func (c *Controller) checkOperation(ctx context.Context, id string, user session) (nodeOutcome, error) {
	row, e := c.nodeOutcome(id)
	if e != nil {
		return row, errors.New("未找到当前实例的操作记录，请先核对节点状态")
	}
	if row.Actor != user.User && user.Role != "admin" {
		return nodeOutcome{}, errors.New("仅可核对自己的操作")
	}
	c.nodeOps.mu.Lock()
	running := c.nodeOps.running[row.Name]
	c.nodeOps.mu.Unlock()
	if running {
		return row, nil
	}
	if row.Action == "diagnose" || row.Result != "unknown" && row.Result != "timeout" && row.Result != "running" {
		return row, nil
	}
	if strings.HasPrefix(row.Action, "storage.") {
		if user.Role != "admin" {
			return nodeOutcome{}, errors.New("仅管理员可核对存储维护操作")
		}
		return c.checkStorage(ctx, row)
	}
	if row.Action == "switch" || strings.HasPrefix(row.Action, "ha.") || strings.HasPrefix(row.Action, "raft.") {
		if user.Role != "admin" {
			return nodeOutcome{}, errors.New("成员操作需管理员核对")
		}
		row = c.refreshHAReceipt(ctx, row)
		return row, c.nodeLog(row)
	}
	n, ok := c.node(row.Name)
	if !ok {
		return row, errors.New("节点不再纳管")
	}
	method, path, body := "GET", "/api/control/receipt?id="+url.QueryEscape(id), []byte(nil)
	if !c.isBackend(row.Name) {
		method, path = "POST", "/api/cache/receipt"
		body, _ = json.Marshal(map[string]any{"id": id, "actor": row.Actor})
	}
	code, data, err := c.call(ctx, n, method, path, body, nil)
	var result struct {
		Found                 bool
		Actor, Action, Result string
		cacheReceipt
	}
	if err != nil || code != 200 || json.Unmarshal(data, &result) != nil || !result.Found || result.Result == "requested" {
		return row, nil
	}
	if c.isBackend(row.Name) && (result.Actor != row.Actor || result.Action != row.Action) {
		return row, errors.New("回执与操作不匹配")
	}
	row.Result = "success"
	row.Message = "已通过原操作 ID 核对成功"
	if result.Result != "success" {
		row.Result = "failed"
		row.Message = result.Result
	}
	if row.Action == "clear" {
		if result.Result == "success" || result.Result == "partial" {
			row.Result = result.Result
			if !result.cacheReceipt.apply(&row) {
				return row, errors.New("缓存清理回执与预览不符")
			}
			row.Message = "已核对 · " + row.Message
		}
	}
	st, _ := c.liveNode(ctx, row.Name)
	row.After = describeNode(st)
	return row, c.nodeLog(row)
}
func (c *Controller) executeNode(ctx context.Context, q nodeOperation, s session) (nodeOutcome, error) {
	m := &c.nodeOps
	m.mu.Lock()
	plan, ok := m.tickets[q.ID]
	if !ok || plan.Actor != s.User || plan.Risk && !q.Confirm || time.Since(time.UnixMilli(plan.Time)) > 2*time.Minute {
		m.mu.Unlock()
		if row, e := c.nodeOutcome(q.ID); e == nil && row.Actor == s.User {
			return row, nil
		}
		return nodeOutcome{}, errors.New("操作未确认或预览已过期，请重新预览")
	}
	if m.running[plan.Name] {
		m.mu.Unlock()
		return nodeOutcome{}, errors.New("该节点有其他指令正在执行")
	}
	delete(m.tickets, q.ID)
	m.running[plan.Name] = true
	m.mu.Unlock()
	defer func() { m.mu.Lock(); delete(m.running, plan.Name); m.mu.Unlock() }()
	row := plan.nodeOutcome
	row.IP = s.Remote
	row.High = plan.Risk
	if plan.Action != "clear" {
		row.Count = plan.Count
	}
	start := time.Now()
	row.Time = start.UnixMilli()
	row.Result = "running"
	if err := c.nodeLog(row); err != nil {
		return row, errors.New("无法保存操作审计，未下发")
	}
	finish := func(result, msg string) (nodeOutcome, error) {
		row.Result = result
		row.Message = msg
		row.Duration = time.Since(start).Milliseconds()
		if e := c.nodeLog(row); e != nil {
			return row, errors.New("操作回执保存失败，请核对节点状态")
		}
		return row, nil
	}
	n, _ := c.node(plan.Name)
	path := "/api/control"
	if plan.Action == "clear" {
		path = "/api/cache/execute"
	} else {
		var status map[string]any
		if plan.Action == "pause" || plan.Action == "maintenance" {
			m.pauses.Lock()
			defer m.pauses.Unlock()
			live := c.liveNodes(ctx)
			status = live[plan.Name]
			if nowRisk, risk := c.pauseImpact(live, plan.targets); risk && !samePauseImpact(plan.Impact, nowRisk) {
				return finish("skipped", "转发能力已变化，请重新预览")
			}
		} else {
			status, _ = c.liveNode(ctx, plan.Name)
		}
		if status == nil || status["control_state"] != plan.expected {
			return finish("skipped", "节点状态已变化，请重新预览")
		}
	}
	code, data, err := c.call(ctx, n, "POST", path, plan.payload, nil)
	c.syncVersion.Add(1)
	m.refresh.Lock()
	m.freshAt = time.Time{}
	m.refreshGen++
	m.refresh.Unlock()
	st, _ := c.liveNode(ctx, plan.Name)
	row.After = describeNode(st)
	if err != nil {
		if e, ok := err.(interface{ Timeout() bool }); ok && e.Timeout() {
			return finish("timeout", "等待响应超时，请核对回执")
		}
		return finish("unknown", "未收到完整回执，请核对后再操作")
	}
	var reply struct {
		Error  string
		OK     bool
		Result string
		cacheReceipt
	}
	if json.Unmarshal(data, &reply) != nil {
		return finish("unknown", "无法识别返回结果")
	}
	if code >= 500 {
		return finish("unknown", reply.Error)
	}
	if code != 200 {
		return finish("failed", reply.Error)
	}
	if plan.Action == "clear" {
		row.Result = reply.Result
		if row.Result == "" {
			row.Result = "success"
		}
		if !reply.cacheReceipt.apply(&row) {
			return finish("unknown", "清理回执不完整，请通过原操作 ID 核对")
		}
		return finish(row.Result, row.Message)
	}
	if !reply.OK || st == nil {
		return finish("unknown", "已下发，节点状态待核对")
	}
	if plan.Action == "maintenance" && st["maintenance"] == nil {
		return finish("unknown", "请核对维护状态")
	}
	if plan.Action != "refresh" && (st["paused"] == true) != (plan.Action != "resume") {
		return finish("unknown", "节点状态发生变化，请核对")
	}
	return finish("success", "执行成功")
}
func (c *Controller) nodeOperationAPI(w http.ResponseWriter, r *http.Request, s session) {
	var q nodeOperation
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	if q.Op != "history" && q.Op != "cache" && q.Op != "cache_stats" && !platform.Can(s.Role, "control") {
		http.Error(w, "权限不足", 403)
		return
	}
	var out any
	var err error
	switch q.Op {
	case "history":
		var list []nodeOutcome
		list, err = c.nodeLogs(q.Node, q.Page)
		if s.Role != "admin" {
			for j := range list {
				list[j].IP = ""
			}
		}
		out = map[string]any{"items": list[:min(len(list), 25)], "more": len(list) > 25}
	case "cache", "cache_stats":
		n, ok := c.node(q.Node)
		if !ok || c.isBackend(q.Node) {
			platform.Error(w, 400, errors.New("请选择网关"))
			return
		}
		if q.Op == "cache_stats" {
			if q.Minutes <= 0 || q.Minutes > 1440 {
				q.Minutes = 60
			}
			now := time.Now()
			rows, _, _ := c.minuteSnapshot(q.Node, now.Add(-time.Duration(q.Minutes)*time.Minute), now)
			platform.JSON(w, 200, map[string]any{"minutes": q.Minutes, "cache": cacheWindowReport(rows, now)})
			return
		}
		params := map[string]any{"filter": q.Filter, "page": q.Page, "size": q.Size}
		if q.Sort != "" {
			params["sort"] = q.Sort
			params["desc"] = q.Desc
		}
		raw, _ := json.Marshal(params)
		code, data, e := c.call(r.Context(), n, "POST", "/api/cache/query", raw, nil)
		if e != nil || !json.Valid(data) {
			platform.Error(w, 503, errors.New("网关缓存列表不可用，请检查连接与版本"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		w.Write(data)
		return
	case "preview":
		out, err = c.previewNode(r.Context(), q, s.User)
	case "execute":
		out, err = c.executeNode(r.Context(), q, s)
	case "receipt":
		out, err = c.checkOperation(r.Context(), q.ID, s)
	default:
		err = errors.New("无效的节点操作")
	}
	if err != nil {
		if err == sql.ErrNoRows {
			err = errors.New("未找到对应操作")
		}
		platform.Error(w, 400, err)
		return
	}
	if row, ok := out.(nodeOutcome); ok && s.Role != "admin" {
		row.IP = ""
		out = row
	}
	platform.JSON(w, 200, out)
}

// 切换期间已暂停的前序目标会改变“当前”数量，只比较受影响网关和剩余就绪数。
func samePauseImpact(a, b []string) bool {
	normalize := func(text string) string {
		before, after, has := strings.Cut(text, " → ")
		if !has {
			return text
		}
		name, _, _ := strings.Cut(before, " · 可转发 ")
		return name + " → " + after
	}
	return slices.EqualFunc(a, b, func(x, y string) bool { return normalize(x) == normalize(y) })
}

// 新筛选条件不可静默降级为更宽的清理范围。
func cacheNeedsV2(filter json.RawMessage) bool {
	var f map[string]any
	if json.Unmarshal(filter, &f) != nil {
		return true
	}
	for k, v := range f {
		switch k {
		case "id", "source", "backend", "type", "name", "zone", "view", "all":
		case "state":
			if v != "" && v != "active" && v != "negative" && v != "expired" {
				return true
			}
		default:
			return true
		}
	}
	return false
}

type cacheReceipt struct {
	Cleared    *int   `json:"cleared"`
	Expected   *int   `json:"expected,omitempty"`
	Skipped    *int   `json:"skipped,omitempty"`
	FreedBytes *int64 `json:"freed_bytes,omitempty"`
}

func (r cacheReceipt) apply(row *nodeOutcome) bool {
	if r.Cleared == nil || *r.Cleared < 0 || (row.Result != "partial" && row.Result != "success") {
		return false
	}
	expected := row.Expected
	if r.Expected != nil {
		if expected != nil && *r.Expected != *expected {
			return false
		}
		expected = r.Expected
	}
	if expected == nil && row.Count > 0 {
		n := row.Count
		expected = &n
	}
	if expected == nil {
		n := *r.Cleared
		expected = &n
	}
	skipped := *expected - *r.Cleared
	if skipped < 0 || r.Skipped != nil && *r.Skipped != skipped || r.FreedBytes != nil && *r.FreedBytes < 0 {
		return false
	}
	row.Expected = expected
	row.Skipped = &skipped
	row.FreedBytes = r.FreedBytes
	row.Count = *r.Cleared
	row.Message = fmt.Sprintf("预计 %d 条 · 实际清理 %d 条 · 跳过 %d 条", *expected, row.Count, skipped)
	if row.Result == "partial" {
		row.Message += " · 故障模式改变，请重新预览"
	}
	return true
}
