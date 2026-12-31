// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type rpcConfig struct {
	ReadTimeout    time.Duration `yaml:"read_timeout"`
	WriteTimeout   time.Duration `yaml:"write_timeout"`
	TaskTimeout    time.Duration `yaml:"task_timeout"`
	CollectTimeout time.Duration `yaml:"collect_timeout"`
	ClockWarning   time.Duration `yaml:"clock_warning"`
	ClockCritical  time.Duration `yaml:"clock_critical"`
	ClockLimit     time.Duration `yaml:"clock_limit"`
	AlertAfter     int           `yaml:"connection_alert_after"`
	RecoverAfter   int           `yaml:"connection_recover_after"`
	ReplayWarning  int           `yaml:"replay_warning_percent"`
	ReplayCritical int           `yaml:"replay_critical_percent"`
	CertDays       int           `yaml:"cert_warning_days"`
}

func (c *rpcConfig) defaults() error {
	for target, d := range map[*time.Duration]time.Duration{
		&c.ReadTimeout: 5, &c.WriteTimeout: 15, &c.TaskTimeout: 20, &c.CollectTimeout: 8,
		&c.ClockWarning: 5, &c.ClockCritical: 15, &c.ClockLimit: 25,
	} {
		if *target == 0 {
			*target = d * time.Second
		}
		if *target < 100*time.Millisecond || *target >= 30*time.Second {
			return errors.New("rpc 时限须至少 100ms 且低于 30s")
		}
	}
	for target, d := range map[*int]int{&c.AlertAfter: 3, &c.RecoverAfter: 2, &c.ReplayWarning: 75, &c.ReplayCritical: 90, &c.CertDays: 14} {
		if *target == 0 {
			*target = d
		}
		if *target < 1 {
			return errors.New("rpc 告警参数需要正整数")
		}
	}
	if c.AlertAfter > 100 || c.RecoverAfter > 100 || c.CertDays > 365 || c.ClockWarning >= c.ClockCritical || c.ClockCritical >= c.ClockLimit || c.ReplayWarning >= c.ReplayCritical || c.ReplayCritical > 100 {
		return errors.New("rpc 告警阈值或顺序无效")
	}
	return nil
}

type actorKey struct{}
type principal struct{ actor, role string }

// 代理规则同时决定允许的请求、目标、权限、重试语义与时限。未登记的路径一律拒绝。
type proxyRule struct {
	component, scope, permission, budget string
	actor, query, track, requireGroup    bool
}

var proxyRoutes = buildRoutes()

func buildRoutes() map[string]proxyRule {
	rules := map[string]proxyRule{}
	add := func(method, path string, rule proxyRule) {
		key := method + " " + path
		if _, ok := rules[key]; ok {
			panic("重复代理路由 " + key)
		}
		rules[key] = rule
	}
	read := proxyRule{component: "either", scope: "local", permission: "read", budget: "read"}
	for _, p := range []string{"status", "metrics", "about", "notices"} {
		add("GET", "/api/"+p, read)
	}
	read.component = "gateway"
	add("GET", "/api/cache", read)
	read.component = "backend"
	for _, p := range []string{"audit", "upstream-stats"} {
		add("GET", "/api/"+p, read)
	}
	read.scope = "optional"
	add("GET", "/api/state", read)
	backup := read
	backup.permission = "write"
	backup.budget = "task"
	add("GET", "/api/backup", backup)
	write := proxyRule{component: "backend", scope: "optional", permission: "write", budget: "write", track: true}
	add("PUT", "/api/state", write)
	preview := write
	preview.track = false
	add("POST", "/api/preview", preview)
	add("POST", "/api/backup/preview", preview)
	local := proxyRule{component: "backend", scope: "local", permission: "control", budget: "write", actor: true}
	add("POST", "/api/control", local)
	local.component = "gateway"
	add("POST", "/api/cache/clear", local)
	local.component = "backend"
	local.permission = "write"
	local.budget = "task"
	for _, op := range []string{"test", "refresh"} {
		add("POST", "/api/routing/"+op, local)
	}
	local.permission = "read"
	local.budget = "read"
	add("POST", "/api/routing/stats", local)
	for _, group := range []string{"policies", "views", "zones", "routing", "records", "common_records", "blocks"} {
		rule := proxyRule{component: "backend", scope: "management", permission: "read", budget: "read", actor: true, requireGroup: group == "policies" || group == "views" || group == "zones" || group == "routing"}
		path := "/api/" + group + "/"
		extra := map[string][]string{"policies": {"match", "check", "compare", "stats"}, "views": {"match", "check", "compare"}, "zones": {"match", "check"}, "blocks": {"match", "stats"}}
		for _, suffix := range extra[group] {
			r := rule
			if group == "blocks" {
				r.actor = suffix == "stats"
				r.query = r.actor
			}
			add("POST", path+suffix, r)
		}
		rule.query = true
		add("POST", path+"query", rule)
		rule.permission = "write"
		rule.budget = "write"
		rule.query = false
		add("POST", path+"preview", rule)
		rule.track = true
		add("POST", path+"apply", rule)
	}
	return rules
}
func matchRoute(method, path string) (proxyRule, bool) {
	if method == "POST" && haRoute(path) {
		return proxyRule{component: "backend", scope: "local", permission: "write", budget: "task", actor: true}, true
	}
	rule, ok := proxyRoutes[method+" "+path]
	return rule, ok
}
func (r proxyRule) allowed(backend bool, scope, group string) bool {
	if r.component != "either" && (r.component == "backend") != backend || r.requireGroup && group == "" {
		return false
	}
	return scope == "" && r.scope != "management" || scope == "management" && r.scope != "local" && backend
}
func (c *Controller) rpcTimeout(method, path string) time.Duration {
	path, _, _ = strings.Cut(path, "?")
	if storageRoute(path) || path == "/api/workspace" || path == "/api/backup/restore" || path == "/api/audit/restore" || path == "/api/audit/query" || path == "/api/diagnostics" || path == "/api/cache/execute" || path == "/api/cache/preview" {
		return c.Config.RPC.TaskTimeout
	}
	if r, ok := matchRoute(method, path); ok {
		switch r.budget {
		case "task":
			return c.Config.RPC.TaskTimeout
		case "write":
			return c.Config.RPC.WriteTimeout
		}
	}
	return c.Config.RPC.ReadTimeout
}
func (c *Controller) component(name string) string {
	if c.isBackend(name) {
		return "backend"
	}
	return "gateway"
}
func endpointID(address string) string {
	u, e := url.Parse(address)
	if e != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) + ":" + port + strings.TrimRight(u.EscapedPath(), "/")
}

type rpcIdentity struct{ cluster, instance string }
type identityIndex struct {
	mu    sync.RWMutex
	bound map[string]rpcIdentity
}

func (c *Controller) checkIdentity(node string, st map[string]any) error {
	if st == nil || st["name"] != node {
		return errors.New("节点名称与纳管配置不一致")
	}
	info := haObject(st["communication"])
	if kind := haText(info["component"]); kind != "" && kind != c.component(node) {
		return errors.New("节点组件类型不符")
	}
	if name := haText(info["name"]); name != "" && name != node {
		return errors.New("通信身份与节点名称不符")
	}
	next := rpcIdentity{haText(st["cluster_id"]), haText(st["instance_id"])}
	if x := haText(info["cluster_id"]); x != "" && x != next.cluster {
		return errors.New("集群归属与身份不符")
	}
	if x := haText(info["instance_id"]); x != "" && x != next.instance {
		return errors.New("实例与通信身份不符")
	}
	idx := &c.identities
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.bound == nil {
		idx.bound = make(map[string]rpcIdentity)
	}
	previous := idx.bound[node]
	if previous.cluster != "" && previous.cluster != next.cluster || previous.instance != "" && previous.instance != next.instance {
		return errors.New("纳管节点的集群或实例已更换，请核对配置与节点身份再重新纳管")
	}
	if next.instance != "" {
		for peer, other := range idx.bound {
			if peer != node && other.instance == next.instance {
				return errors.New("同一节点实例已被纳管，请检查重复配置")
			}
		}
	}
	idx.bound[node] = next
	return nil
}
func (c *Controller) bindRPC(req *http.Request, node platform.Node) {
	c.identities.mu.RLock()
	id := c.identities.bound[node.Name]
	c.identities.mu.RUnlock()
	platform.Expect(req, c.component(node.Name), node.Name, id.cluster, id.instance)
	if s, ok := req.Context().Value(actorKey{}).(principal); ok {
		platform.ExpectRole(req, s.actor, s.role)
	}
}

type commitReply struct {
	ID        string `json:"id"`
	Revision  uint64 `json:"revision"`
	Result    string `json:"result"`
	Committed bool   `json:"committed"`
	ErrorCode string `json:"error_code"`
}

func (v commitReply) publicationPending(id string) bool {
	return id != "" && v.ID == id && v.Revision > 0 && v.Result == "partial" && v.Committed
}
func captureCommit(w http.ResponseWriter, raw []byte) {
	a, ok := w.(*auditWriter)
	if !ok {
		return
	}
	var x commitReply
	if json.Unmarshal(raw, &x) != nil || !x.publicationPending(x.ID) {
		return
	}
	a.committed = &x
}

func rpcProblem(w http.ResponseWriter, err error, write bool) {
	code := platform.ErrorCode(err)
	status := http.StatusBadGateway
	info := "节点通信异常，请核对节点连接"
	if errors.Is(err, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
		info = "节点响应超时"
	}
	if write {
		info += "，请按原操作 ID 核对结果，勿重复提交"
	}
	body := map[string]any{"error": info, "error_code": code}
	if write {
		body["result"] = "unknown"
	}
	platform.JSON(w, status, body)
}

// 同轮指标和状态并行采样，任一采集失败不妨碍另一项及时回传。所有目标共用并发及总时限。
func (c *Controller) sampleNode(ctx context.Context, n platform.Node, slots chan struct{}) Sample {
	sample := Sample{Time: time.Now()}
	var wg sync.WaitGroup
	var messages [2]string
	read := func(i int, path string, target *map[string]any) {
		defer wg.Done()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			messages[i] = "本轮采集排队超时"
			return
		}
		code, raw, e := c.call(ctx, n, "GET", path, nil, nil)
		switch {
		case e != nil:
			messages[i] = "节点通信失败 · " + platform.ErrorCode(e)
		case code != 200 || json.Unmarshal(raw, target) != nil || *target == nil:
			messages[i] = "节点返回状态异常"
			*target = nil
		}
	}
	wg.Add(2)
	go read(0, "/api/metrics", &sample.Metrics)
	go read(1, "/api/status", &sample.Status)
	wg.Wait()
	if messages[0] == "" {
		if _, ok := sample.Metrics["requests"].(float64); !ok {
			messages[0] = "指标缺少请求数"
		}
	}
	sample.Error = messages[0]
	if sample.Error == "" {
		sample.Error = messages[1]
	}
	if st := sample.Status; st != nil {
		// 兼容早期只返回主节点字段的只读样本，管理操作始终要求完整名称。
		if st["name"] != nil || st["communication"] != nil || st["ha_schema"] != nil || st["node_schema"] != nil || c.Links.Strict() {
			if c.checkIdentity(n.Name, st) != nil {
				sample.Error = "节点身份与纳管配置不一致"
				sample.Status = nil
				sample.Metrics = nil
			}
		}
	}
	if peer := haObject(sample.Metrics["communication"]); peer != nil && (peer["name"] != n.Name || peer["component"] != c.component(n.Name)) {
		sample.Error = "节点身份与纳管配置不一致"
		sample.Status = nil
		sample.Metrics = nil
	}
	return sample
}
