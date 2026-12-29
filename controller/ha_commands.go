// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func haRoute(path string) bool {
	switch path {
	case "/api/ha/audit-conflicts", "/api/ha/preview", "/api/ha/switch", "/api/ha/cancel", "/api/ha/resume", "/api/ha/receipt", "/api/cluster/preview", "/api/cluster/apply", "/api/cluster/receipt":
		return true
	}
	return false
}
func raftAction(action string) string {
	return map[string]string{"join": "添加非投票成员", "promote": "提升投票资格", "transfer": "转移领导权", "remove": "移除成员", "replace": "替换投票成员"}[action]
}
func (c *Controller) haContext(ctx context.Context, name, mode, key string) (managementGroup, synchronizationView, error) {
	view := c.synchronizationSnapshot(ctx, true)
	for _, g := range c.managementOptions(view) {
		if g.Mode == mode && containsMember(g.Members, name) && (key == "" || g.Key == key) {
			return g, view, nil
		}
	}
	return managementGroup{}, view, errors.New("无法核实集群归属，请刷新后重试")
}
func haReply(w http.ResponseWriter, code int, raw []byte, e error) {
	if e != nil || !json.Valid(raw) {
		platform.Error(w, 502, errors.New("集群未返回完整结果，请先核对原操作 ID"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

type haCommand struct {
	ID, Target, Actor, Token, Action, Replace string
	Generation                                uint64
	Force                                     bool
}

func (c *Controller) startSwitch(name string, body []byte, user session, confirmed string) (nodeOutcome, error) {
	var q haCommand
	if !c.isBackend(name) || json.Unmarshal(body, &q) != nil || q.ID == "" || q.Target != name || q.Actor != user.User {
		return nodeOutcome{}, errors.New("主备交接参数无效")
	}
	typed, _ := url.PathUnescape(confirmed)
	if q.Force && typed != q.Target {
		return nodeOutcome{}, errors.New("强制覆盖时请核对保留节点名称")
	}
	row := nodeOutcome{ID: q.ID, TaskID: q.ID, Name: name, Actor: user.User, IP: user.Remote, Time: time.Now().UnixMilli(), Result: "running", High: true, Action: "switch", Details: "主备交接 · " + q.Target}
	if q.Force {
		row.Details = "强制覆盖 · 保留 " + q.Target
	}
	return row, nil
}

func (c *Controller) proxyHA(w http.ResponseWriter, r *http.Request, s session, node platform.Node, path string, body []byte) {
	var q haCommand
	if !platform.Can(s.Role, "write") || !c.isBackend(node.Name) {
		http.Error(w, "权限不足", 403)
		return
	}
	if path == "/api/ha/audit-conflicts" {
		st, e := c.liveNode(r.Context(), node.Name)
		if e != nil || !haModern(st) || st["mode"] != "pair" {
			platform.Error(w, 409, errors.New("请核对节点身份和版本"))
			return
		}
		code, raw, e := c.call(r.Context(), node, http.MethodPost, path, []byte(`{"limit":20}`), nil)
		haReply(w, code, raw, e)
		return
	}
	if err := json.Unmarshal(body, &q); err != nil || q.Actor != s.User || len(q.ID) > 128 || len(q.Target) > 256 || len(q.Replace) > 256 || len(q.Token) > 4096 {
		platform.Error(w, 400, errors.New("集群操作参数无效"))
		return
	}
	preview, receipt := strings.HasSuffix(path, "/preview"), strings.HasSuffix(path, "/receipt")
	pair := strings.HasPrefix(path, "/api/ha/")
	mode := "raft"
	if pair {
		mode = "pair"
	}
	if !preview && q.ID == "" {
		platform.Error(w, 400, errors.New("缺少操作 ID"))
		return
	}
	g, view, e := c.haContext(r.Context(), node.Name, mode, r.URL.Query().Get("group"))
	if e != nil {
		platform.Error(w, 409, e)
		return
	}
	index := haStatusIndex(view.Nodes)
	if receipt {
		out := c.haReceipt(r.Context(), g, view, node.Name, q.ID, s.User)
		platform.JSON(w, 200, out)
		return
	}
	original := node.Name
	row := nodeOutcome{ID: q.ID, Actor: s.User, Name: original, Time: time.Now().UnixMilli(), Result: "running", High: true, IP: s.Remote, Group: g.Key, TaskID: q.ID}
	if pair {
		if len(g.Members) != 2 {
			platform.Error(w, 409, errors.New("需要纳管完整的主备组"))
			return
		}
		for _, name := range g.Members {
			n := index[name]
			if n.Error != "" || !haModern(n.Status) || !sameManagementGroup(g, n) {
				platform.Error(w, 409, errors.New("主备成员需在线且均支持新版交接协议"))
				return
			}
		}
		if path == "/api/ha/preview" || path == "/api/ha/switch" {
			if q.Target != node.Name || !preview && q.Token == "" {
				platform.Error(w, 409, errors.New("切换目标或预览已改变"))
				return
			}
			if !preview {
				row, e = c.startSwitch(original, body, s, r.Header.Get("X-HM-Confirm-Primary"))
				if e != nil {
					platform.Error(w, 409, e)
					return
				}
				row.Group = g.Key
			}
		} else {
			row.ID = operationID()
			row.Action = "ha." + strings.TrimPrefix(path, "/api/ha/")
			row.Details = "交接任务 " + q.ID
		}
	} else {
		if q.ID == "" || raftAction(q.Action) == "" || q.Target == "" || g.ReadOnly || g.Master == "" || g.Master != node.Name || !haModern(index[node.Name].Status) {
			platform.Error(w, 409, errors.New("需要向当前可写主节点重新预览 Raft 操作"))
			return
		}
		if !preview && q.Token == "" {
			platform.Error(w, 409, errors.New("缺少成员操作预览"))
			return
		}
		if q.Action != "remove" && !c.isBackend(q.Target) {
			platform.Error(w, 409, errors.New("请先在控制器中纳管目标节点"))
			return
		}
		if q.Action != "remove" {
			t := index[q.Target]
			if !haModern(t.Status) || t.Error != "" || t.Status["retired"] == true || !sameManagementGroup(g, t) {
				platform.Error(w, 409, errors.New("目标节点身份、归属或版本未确认"))
				return
			}
		}
		if q.Action == "replace" && q.Replace == "" {
			platform.Error(w, 400, errors.New("请选择被替换的成员"))
			return
		}
		row.Action = "raft." + q.Action
		row.Details = raftAction(q.Action) + " · " + q.Target
		if q.Replace != "" {
			row.Details += " · 原成员 " + q.Replace
		}
	}
	if preview {
		code, raw, err := c.call(r.Context(), node, http.MethodPost, path, body, nil)
		haReply(w, code, raw, err)
		return
	}
	row.Binding = model.Hash([]string{g.Key, original, string(body)})
	row.Before = describeNode(index[original].Status)
	if c.journal == nil {
		platform.Error(w, 503, errors.New("缺少操作审计，未执行交接"))
		return
	}
	c.nodeOps.mu.Lock()
	old, err := c.nodeOutcome(row.ID)
	if err == nil {
		c.nodeOps.mu.Unlock()
		if old.Binding != row.Binding || old.Actor != s.User || old.Name != original || old.Action != row.Action {
			platform.Error(w, 409, errors.New("操作 ID 与原请求不一致"))
			return
		}
		platform.JSON(w, 200, old)
		return
	}
	if !errors.Is(err, sql.ErrNoRows) || c.nodeOps.running[original] {
		c.nodeOps.mu.Unlock()
		platform.Error(w, 409, errors.New("请先核对同一节点的操作记录"))
		return
	}
	if c.nodeOps.running == nil {
		c.nodeOps.running = map[string]bool{}
	}
	// 同一控制器的跨节点操作 ID 先原子占用，不能由并发请求覆写原始任务。
	data, err := json.Marshal(row)
	if err == nil {
		_, err = c.journal.db.Exec("INSERT INTO node_log(id,node,at,data) VALUES(?,?,?,?)", row.ID, row.Name, row.Time, data)
	}
	if err != nil {
		c.nodeOps.mu.Unlock()
		platform.Error(w, 503, errors.New("无法登记唯一操作 ID，未下发"))
		return
	}
	c.nodeOps.running[original] = true
	c.nodeOps.mu.Unlock()
	defer func() { c.nodeOps.mu.Lock(); delete(c.nodeOps.running, original); c.nodeOps.mu.Unlock() }()
	start := time.Now()
	code, raw, callErr := c.call(r.Context(), node, http.MethodPost, path, body, nil)
	c.syncVersion.Add(1)
	row.Duration = time.Since(start).Milliseconds()
	row.Result = "unknown"
	row.Message = "请先核对原操作 ID 和集群状态"
	var response struct {
		ID, Result, Message, Error string
		Found                      bool
	}
	valid := callErr == nil && json.Unmarshal(raw, &response) == nil
	if valid && code >= 400 && code < 500 {
		row.Result = "failed"
		row.Message = response.Error
	}
	if valid && code >= 200 && code < 300 {
		row.Result = "running"
		row.Message = "已受理，等待节点确认"
		if !pair && response.ID == q.ID && response.Found && slices.Contains([]string{"success", "failed", "partial", "unknown", "running"}, response.Result) {
			row.Result = response.Result
			row.Message = response.Message
		}
	}
	if pair && r.Context().Err() == nil {
		prior := row
		row = c.refreshHAReceipt(r.Context(), row)
		if prior.Result == "failed" && row.Result == "unknown" {
			row = prior
		}
	}
	if err = c.nodeLog(row); err != nil {
		platform.Error(w, 503, errors.New("集群回执保存失败，请核对当前节点状态"))
		return
	}
	platform.JSON(w, 200, row)
}

type haResult struct {
	ID         string `json:"id"`
	Found      bool   `json:"found"`
	Result     string `json:"result"`
	Message    string `json:"message"`
	Reason     string `json:"reason"`
	Phase      string `json:"phase"`
	Primary    string `json:"primary"`
	Generation uint64 `json:"generation"`
	Confirmed  bool   `json:"confirmed"`
}

func (c *Controller) haReceipt(ctx context.Context, g managementGroup, view synchronizationView, original, id, actor string) haResult {
	unknown := haResult{ID: id, Result: "unknown", Message: "暂无可核实的集群回执，请保留原操作 ID"}
	index := haStatusIndex(view.Nodes)
	request := func(name, path string) (haResult, bool) {
		n, ok := c.node(name)
		target := index[name]
		if !ok || !c.isBackend(name) || target.Error != "" || !sameManagementGroup(g, target) || !haModern(target.Status) {
			return unknown, false
		}
		body, _ := json.Marshal(map[string]string{"id": id, "actor": actor})
		code, data, e := c.call(ctx, n, http.MethodPost, path, body, nil)
		var out haResult
		if e != nil || code != 200 || json.Unmarshal(data, &out) != nil || !out.Found || out.ID != id {
			return unknown, false
		}
		if out.Message == "" {
			out.Message = out.Reason
		}
		return out, true
	}
	if g.Mode == "raft" {
		for _, name := range []string{original, g.Master} {
			if out, ok := request(name, "/api/cluster/receipt"); ok {
				return out
			}
		}
		return unknown
	}
	if len(g.Members) != 2 {
		return unknown
	}
	a, ok := request(g.Members[0], "/api/ha/receipt")
	if !ok {
		return unknown
	}
	b, ok := request(g.Members[1], "/api/ha/receipt")
	if !ok {
		return unknown
	}
	if a.Result == b.Result && (a.Result == "cancelled" || a.Result == "failed") {
		return a
	}
	if a.Result == "success" && b.Result == "success" && a.Confirmed && b.Confirmed && a.Primary == b.Primary && a.Generation == b.Generation {
		if a.Primary == "" && a.Generation == 0 {
			a.Message = "双方历史回执均已确认交接"
			return a
		}
		if a.Primary == g.Master && !g.ReadOnly {
			a.Message = fmt.Sprintf("双方已确认，主节点 %s，交接代次 %d", a.Primary, a.Generation)
			return a
		}
		a.Message = "双方已安装，等待主节点恢复写入"
	} else {
		a.Message = "交接进度 · " + g.Members[0] + " " + a.Phase + " / " + g.Members[1] + " " + b.Phase
	}
	a.Result = "running"
	a.Confirmed = false
	return a
}
func (c *Controller) refreshHAReceipt(ctx context.Context, row nodeOutcome) nodeOutcome {
	mode := "pair"
	if strings.HasPrefix(row.Action, "raft.") {
		mode = "raft"
	}
	g, view, e := c.haContext(ctx, row.Name, mode, row.Group)
	if e != nil {
		return row
	}
	id := row.TaskID
	if id == "" {
		id = row.ID
	}
	out := c.haReceipt(ctx, g, view, row.Name, id, row.Actor)
	if out.Found {
		row.Result = out.Result
		if out.Result == "cancelled" && row.Action == "ha.cancel" {
			row.Result = "success"
		}
		row.Message = out.Message
		row.After = describeNode(haStatusIndex(view.Nodes)[row.Name].Status)
	}
	return row
}

func receiptHash(path string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(path + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// 只在新主上核对原操作，未找到不能判定为失败。核对不重发写入。
func (c *Controller) businessReceipt(ctx context.Context, group, id, actor, hash string) (bool, uint64, string, error) {
	if len(hash) != 64 || group == "" || id == "" {
		return false, 0, "", errors.New("缺少可核对的请求指纹")
	}
	view := c.synchronizationSnapshot(ctx, true)
	for _, g := range c.managementOptions(view) {
		if g.Key != group || g.Master == "" || g.ReadOnly {
			continue
		}
		n, ok := c.node(g.Master)
		if !ok || !haModern(haStatusIndex(view.Nodes)[g.Master].Status) {
			break
		}
		body, _ := json.Marshal(map[string]string{"id": id, "actor": actor, "request_hash": hash})
		code, raw, e := c.call(ctx, n, "POST", "/api/operations/receipt", body, nil)
		var x struct {
			Matched    bool
			ID, Result string
			Found      bool
			Revision   uint64
		}
		if e != nil || code != 200 || json.Unmarshal(raw, &x) != nil || x.ID != id {
			return false, 0, "", errors.New("暂时无法核对操作回执")
		}
		if x.Result == "success" && x.Found && x.Matched {
			return true, x.Revision, n.Name, nil
		}
		return false, 0, "", nil
	}
	return false, 0, "", errors.New("等待原管理组的可写主节点确认操作")
}
