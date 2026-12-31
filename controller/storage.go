// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"hmengine-dns/controller/internal/audit"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

const storageAPI = "/api/storage"

func storageRoute(path string) bool {
	switch path {
	case storageAPI, storageAPI + "/preview", storageAPI + "/execute", storageAPI + "/receipt":
		return true
	}
	return false
}

type storageRequest struct {
	ID       string `json:"id"`
	Actor    string `json:"actor"`
	Database string `json:"database,omitempty"`
	Action   string `json:"action,omitempty"`
	EventID  string `json:"event_id,omitempty"`
	Token    string `json:"token,omitempty"`
}

func (q storageRequest) valid() bool {
	if (q.Action == "retry") != (q.EventID != "") || len(q.EventID) > 256 {
		return false
	}
	main := q.Database == "business" || q.Database == "audit"
	switch q.Action {
	case "inspect", "deep", "reclaim":
		return main || q.Database == "raft"
	case "reindex":
		return main
	case "backup":
		return main || q.Database == "all"
	case "retry":
		return q.Database == "audit"
	case "archive":
		return q.Database == "business"
	}
	return false
}

var databaseLabels = map[string]string{"business": "业务库", "audit": "审计库", "raft": "Raft 库", "all": "全部数据库"}

func storageState(st map[string]any) string {
	mode := "只读"
	if st["writable"] == true {
		mode = "可写"
	}
	if st["storage_healthy"] == false {
		mode = "业务存储异常"
	}
	return mode + " · " + describeNode(st)
}

// 存储操作只发给已指定并核实身份的后端，包括只读副本。业务恢复另走主节点。
func (c *Controller) proxyStorage(w http.ResponseWriter, r *http.Request, s session, node platform.Node, path string) {
	read := path == storageAPI
	if !c.isBackend(node.Name) || r.URL.Query().Get("scope") != "" || read && r.Method != "GET" || !read && r.Method != "POST" {
		platform.Error(w, 400, errors.New("请按节点访问存储接口"))
		return
	}
	if !platform.Can(s.Role, "control") || !read && !platform.Can(s.Role, "write") {
		platform.Error(w, 403, errors.New("权限不足"))
		return
	}
	var cmd struct {
		storageRequest
		Confirm bool `json:"confirm"`
	}
	if !read {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if platform.Decode(w, r, &cmd) != nil || strings.TrimSpace(cmd.ID) == "" || len(cmd.ID) > 128 || len(cmd.Token) > 4096 {
			platform.Error(w, 400, errors.New("存储请求或操作 ID 无效"))
			return
		}
		cmd.Actor = s.User
		if path == storageAPI+"/receipt" {
			row, err := c.nodeOutcome(cmd.ID)
			if err != nil || row.Name != node.Name || !strings.HasPrefix(row.Action, "storage.") {
				platform.Error(w, 404, errors.New("未找到当前节点的存储操作记录"))
				return
			}
			row, err = c.checkOperation(r.Context(), cmd.ID, s)
			if err != nil {
				platform.Error(w, 409, err)
				return
			}
			platform.JSON(w, 200, row)
			return
		}
		execute := path == storageAPI+"/execute"
		if !cmd.valid() || execute != (cmd.Token != "") || execute != cmd.Confirm {
			platform.Error(w, 400, errors.New("请核对数据库和操作，先预览再明确确认"))
			return
		}
	}
	st, err := c.liveNode(r.Context(), node.Name)
	if err != nil || haNumber(haObject(st["storage"])["schema"]) != 1 {
		platform.Error(w, 409, errors.New("请核对后端身份、连接及存储接口版本"))
		return
	}
	var body []byte
	if !read {
		body, _ = json.Marshal(cmd.storageRequest)
	}
	if path != storageAPI+"/execute" {
		code, raw, e := c.call(r.Context(), node, r.Method, path, body, nil)
		if e != nil || !json.Valid(raw) {
			platform.Error(w, 502, errors.New("节点未返回完整的存储信息"))
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_, _ = w.Write(raw)
		return
	}
	row := nodeOutcome{ID: cmd.ID, Name: node.Name, Actor: s.User, IP: s.Remote, Time: time.Now().UnixMilli(), High: true, Action: "storage." + cmd.Action, Details: databaseLabels[cmd.Database], Result: "running", Before: storageState(st), Binding: model.Hash([]string{node.Name, string(body)})}
	if cmd.EventID != "" {
		row.Details += " · 事件 " + cmd.EventID
	}
	release := c.reserveNodeCommand(w, row)
	if release == nil {
		return
	}
	defer release()
	start := time.Now()
	code, raw, e := c.call(r.Context(), node, r.Method, path, body, nil)
	row.Duration = time.Since(start).Milliseconds()
	row.Result, row.Message = "unknown", "请按原操作 ID 核对存储任务，不要再次提交"
	applyStorageReply(&row, code, raw, e, true)
	if after, err := c.liveNode(r.Context(), node.Name); err == nil {
		row.After = storageState(after)
	}
	if err := c.nodeLog(row); err != nil {
		platform.Error(w, 503, errors.New("存储回执保存失败，请核对原操作 ID"))
		return
	}
	platform.JSON(w, 200, row)
}

func applyStorageReply(row *nodeOutcome, code int, raw []byte, callErr error, executing bool) bool {
	var res struct{ ID, Result, Message, Error string }
	if callErr != nil || json.Unmarshal(raw, &res) != nil {
		return false
	}
	if executing && code >= 400 && code < 500 && code != 408 && res.Error != "" {
		row.Result, row.Message = "failed", audit.Short(res.Error, 512)
		return true
	}
	if code < 200 || code >= 300 || res.ID != row.ID {
		return false
	}
	switch res.Result {
	case "success", "failed", "unknown", "running", "partial":
		row.Result, row.Message = res.Result, audit.Short(res.Message, 512)
		return true
	}
	return false
}

func (c *Controller) checkStorage(ctx context.Context, row nodeOutcome) (nodeOutcome, error) {
	node, ok := c.node(row.Name)
	if !ok || !c.isBackend(row.Name) {
		return row, errors.New("原后端已不在纳管列表中")
	}
	st, err := c.liveNode(ctx, node.Name)
	if err != nil || haNumber(haObject(st["storage"])["schema"]) != 1 {
		return row, errors.New("无法核对原节点身份或存储回执")
	}
	body, _ := json.Marshal(storageRequest{ID: row.ID, Actor: row.Actor})
	code, raw, e := c.call(ctx, node, "POST", storageAPI+"/receipt", body, nil)
	if !applyStorageReply(&row, code, raw, e, false) {
		return row, nil
	}
	row.After = storageState(st)
	return row, c.nodeLog(row)
}

// 后端只给出当前观测。告警身份绑定节点、库和项目，数据缺失不算恢复。
var storageCodes = map[string]string{
	"storage_disk": "磁盘空间不足", "storage_wal": "WAL 增长过快",
	"storage_free_pages": "空闲页占比过高", "storage_integrity": "完整性检查异常",
	"storage_unavailable": "存储不可用", "storage_audit_pending": "审计转存积压",
	"storage_audit_isolated": "审计事件被隔离", "storage_audit_backfill": "审计回填异常",
	"storage_snapshot": "快照接近容量上限", "storage_checkpoint": "检查点受阻",
	"storage_slow": "数据库操作耗时偏高", "storage_receipts": "操作回执异常",
	"storage_backup": "数据库备份异常",
}

func storageLabel(kind string) string {
	code, db, _ := strings.Cut(strings.TrimSuffix(kind, "_critical"), "/")
	label := storageCodes[code]
	if label != "" && db != "" && db != "all" && databaseLabels[db] != "" {
		label = databaseLabels[db] + " · " + label
	}
	return label
}

func (c *Controller) storageAlerts(name string, st map[string]any) {
	v := haObject(st["storage"])
	if haNumber(v["schema"]) != 1 {
		issue := st["audit_error"]
		if issue == nil {
			issue = st["audit_cleanup_error"]
		}
		c.alert(name, "audit_transfer", issue != nil, issue)
		c.alert(name, "storage_error", st["storage_healthy"] == false, nil)
		return
	}
	raw, exists := v["alerts"]
	rows, ok := raw.([]any)
	if !exists || !ok && raw != nil {
		return
	}
	w := c.haObserver(name, "storage")
	// 控制器轮询可能快于后端采样，同一采样不能重复计入连续判定。
	if stamp := haNumber(v["at"]); stamp > 0 {
		t := time.Unix(int64(stamp), 0)
		if t.Equal(w.since) {
			return
		}
		w.since = t
	}
	type issue struct {
		message  string
		critical bool
	}
	active := map[string]issue{}
	for _, raw := range rows {
		a := haObject(raw)
		code, db, level := haText(a["code"]), haText(a["database"]), haText(a["severity"])
		if db == "" {
			db = "all"
		}
		if storageCodes[code] == "" || databaseLabels[db] == "" || level != "critical" && level != "warning" {
			continue
		}
		kind := code + "/" + db
		if prior := active[kind]; !prior.critical {
			active[kind] = issue{audit.Short(haText(a["message"]), 384), level == "critical"}
		}
	}
	// 新接口已细分上报故障。衔接旧告警时，不给同一故障重复发出恢复通知。
	for legacy, modern := range map[string]string{"audit_transfer": "storage_unavailable/audit", "storage_error": "storage_unavailable/business"} {
		key := alertKey{Node: name, Kind: legacy}
		if _, exists := c.alerts[key]; !exists {
			continue
		}
		if _, present := active[modern]; !present {
			c.setAlert(key, false, nil)
			continue
		}
		c.endMonitoring(key)
		delete(c.alerts, key)
		delete(c.console.starts, key)
		delete(c.console.repeats, key)
	}
	// 事件库重启恢复的未解除告警也参与本次判定。
	for key := range c.alerts {
		if key.Node == name && storageLabel(key.Kind) != "" {
			kind := strings.TrimSuffix(key.Kind, "_critical")
			if w.streaks[kind] == nil {
				w.streaks[kind] = &alertStreak{active: key.Kind}
			}
		}
	}
	for kind := range active {
		if w.streaks[kind] == nil {
			w.streaks[kind] = &alertStreak{}
		}
	}
	kinds := make([]string, 0, len(w.streaks))
	for k := range w.streaks {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		s := w.streaks[kind]
		a, high := active[kind]
		c.advance(name, pathSource{}, s, kind, high, a.critical, a.message)
		if !high && s.active == "" {
			delete(w.streaks, kind)
		}
	}
}
