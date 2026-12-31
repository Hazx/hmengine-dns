// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func modernRaftNode(name string) syncNode {
	role := "Follower"
	if name == "backend-1" {
		role = "Leader"
	}
	members := []any{"backend-1", "backend-2", "backend-3"}
	var rows []any
	for _, v := range members {
		rows = append(rows, map[string]any{"id": v, "voter": true})
	}
	ri := map[string]any{"state": role, "voters": float64(3), "required": float64(2), "peers_seen": true, "online_voters": float64(3), "term": float64(7), "commit_index": float64(15), "applied_index": float64(15), "durable_index": float64(14), "quorum": true, "members": rows, "candidates": []any{map[string]any{"id": "backend-4"}}}
	return syncNode{Name: name, Status: map[string]any{"name": name, "ha_schema": float64(2), "mode": "raft", "cluster_id": "local", "members": members, "storage_healthy": true, "master": "backend-1", "writable": role == "Leader", "dns_ready": true, "published_revision": float64(8), "revision": float64(8), "data_hash": "same", "raft_info": ri}}
}
func TestHaIndependentPublicationAndQuorum(t *testing.T) {
	nodes := []syncNode{modernRaftNode("backend-1"), modernRaftNode("backend-2"), modernRaftNode("backend-3")}
	candidate := modernRaftNode("backend-4")
	candidate.Status["members"] = []any{}
	candidate.Status["data_hash"] = "empty"
	candidate.Status["master"] = ""
	retired := modernRaftNode("backend-5")
	retired.Status["retired"] = true
	retired.Status["master"] = retired.Name
	retired.Status["members"] = []any{"backend-5", "ghost"}
	nodes = append(nodes, candidate, retired)
	all := groupSynchronization(nodes)
	if len(all) != 1 {
		t.Fatal("已退役成员不应另报同步异常", all)
	}
	g := all[0]
	if g.State != "synced" || !g.Modern || !g.Writable || len(g.Nodes) != 3 || !slices.Equal(g.Candidates, []string{"backend-4"}) {
		t.Fatal(g)
	}
	nodes[1].Status["published_revision"] = float64(7)
	if groupSynchronization(nodes)[0].State != "syncing" {
		t.Fatal("数据库相同不能代替索引发布")
	}
	nodes[1].Status["published_revision"] = float64(8)
	leader := nodes[0].Status
	ri := haObject(leader["raft_info"])
	ri["quorum"] = false
	if g := groupSynchronization(nodes)[0]; g.Writable || g.State == "synced" {
		t.Fatal(g)
	}
	ri["quorum"] = true
	leader["master"] = ""
	if groupSynchronization(nodes)[0].Writable {
		t.Fatal("跟随者报告旧主不能授权主节点写入")
	}
	leader["master"] = "backend-1"
	other := haObject(nodes[2].Status["raft_info"])
	other["term"] = float64(8)
	if groupSynchronization(nodes)[0].Writable {
		t.Fatal("旧任期不能覆盖更新的任期")
	}
	other["term"] = float64(7)
	other["state"] = "Leader"
	nodes[2].Status["master"] = "backend-3"
	if g := groupSynchronization(nodes)[0]; g.Writable || g.State != "conflict" {
		t.Fatal(g)
	}
}
func TestHaCrossLeaderReceiptAndMembership(t *testing.T) {
	var primary atomic.Int32
	primary.Store(1)
	var commands atomic.Int32
	var originalHash string
	serve := func(index int, name string) *httptest.Server {
		return httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			leader := int(primary.Load()) == index
			if r.URL.Path == "/api/status" {
				n := modernRaftNode(name)
				n.Status["master"] = []string{"backend-1", "backend-2"}[int(primary.Load())-1]
				n.Status["writable"] = leader
				info := haObject(n.Status["raft_info"])
				if leader {
					info["state"] = "Leader"
				} else {
					info["state"] = "Follower"
				}
				platform.JSON(w, 200, n.Status)
				return
			}
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["actor"] != "user" {
				t.Error("缺少真实操作员")
				return
			}
			if !leader {
				t.Error("操作未路由到新主")
				return
			}
			switch r.URL.Path {
			case "/api/operations/receipt":
				platform.JSON(w, 200, map[string]any{"id": body["id"], "found": true, "result": "success", "matched": body["request_hash"] == originalHash, "revision": 12})
			case "/api/cluster/preview":
				platform.JSON(w, 200, map[string]any{"token": "preview"})
			case "/api/cluster/apply":
				commands.Add(1)
				platform.JSON(w, 200, map[string]any{"id": body["id"], "found": true, "result": "success", "message": "ok"})
			default:
				t.Error("意外请求", r.URL.Path)
			}
		}))
	}
	a, b, c3 := serve(1, "backend-1"), serve(2, "backend-2"), serve(3, "backend-3")
	defer a.Close()
	defer b.Close()
	defer c3.Close()
	c := controller(t, "admin", a.URL)
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: b.URL}, platform.Node{Name: "backend-3", URL: c3.URL})
	if e := c.openJournal(t.TempDir() + "/events.db"); e != nil {
		t.Fatal(e)
	}
	defer c.journal.db.Close()
	g := c.managementOptions(c.synchronizationSnapshot(t.Context(), true))[0]
	originalHash = receiptHash("/api/state", []byte("test"))
	primary.Store(2)
	ok, rev, target, e := c.businessReceipt(t.Context(), g.Key, "write", "user", originalHash)
	if !ok || rev != 12 || e != nil || target != "backend-2" {
		t.Fatal(ok, rev, target, e)
	}
	if ok, _, _, _ := c.businessReceipt(t.Context(), g.Key, "write", "user", strings.Repeat("x", 64)); ok {
		t.Fatal("不同请求被确认为原请求")
	}
	request := func(path, command string, expect int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/node?node=backend-2&path=/api/cluster/"+path+"&group="+g.Key, strings.NewReader(command))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, r)
		if w.Code != expect {
			t.Fatal(w.Code, w.Body)
		}
	}
	request("preview", `{"id":"transfer","action":"transfer","target":"backend-3","actor":"invalid"}`, 200)
	cmd := `{"id":"transfer","action":"transfer","target":"backend-3","token":"preview"}`
	request("apply", cmd, 200)
	request("apply", cmd, 200)
	request("apply", strings.ReplaceAll(cmd, "backend-3", "backend-1"), 409)
	request("voter", cmd, 400)
	if commands.Load() != 1 {
		t.Fatal("不应向节点重复发送成员变更", commands.Load())
	}
	row, err := c.nodeOutcome("transfer")
	if err != nil || row.Result != "success" || row.Actor != "user" || row.Group != g.Key || row.Binding == "" {
		t.Fatal(err, row)
	}
}
func TestHaAlertAndMaintenance(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2"}, platform.Node{Name: "backend-3"})
	if c.Config.HAAlerts.Elections != 3 || c.Config.HAAlerts.SwitchTimeout != 2*time.Minute {
		t.Fatal("默认阈值不正确")
	}
	c.Config.LatencyConsecutive = 2
	c.Config.LatencyRecovery = 2
	n := []syncNode{modernRaftNode("backend-1"), modernRaftNode("backend-2"), modernRaftNode("backend-3")}
	idx := haStatusIndex(n)
	states := map[string]map[string]any{}
	for _, x := range n {
		states[x.Name] = x.Status
	}
	notes, risk := c.haImpact(states, []string{"backend-1", "backend-2"})
	if !risk || !strings.Contains(strings.Join(notes, " "), "多数派") || !strings.Contains(strings.Join(notes, " "), "转移领导权") {
		t.Fatal(notes)
	}
	key := alertKey{Node: "local", Kind: "ha_tolerance"}
	ri := haObject(n[0].Status["raft_info"])
	ri["online_voters"] = float64(2)
	cycle := func() { c.haGroupAlert(groupSynchronization(n)[0], idx, time.Now()) }
	cycle()
	if _, ok := c.alerts[key]; ok {
		t.Fatal("单次波动误报")
	}
	cycle()
	if _, ok := c.alerts[key]; !ok {
		t.Fatal("冗余不足未告警")
	}
	ri["online_voters"] = float64(3)
	cycle()
	cycle()
	if _, ok := c.alerts[key]; ok {
		t.Fatal("恢复后仍告警")
	}
	st := n[1].Status
	st["published_revision"] = float64(7)
	for range 2 {
		c.haNodeAlert(n[1].Name, Sample{Time: time.Now(), Status: st})
	}
	alert := alertKey{Node: "backend-2", Kind: "ha_publish_critical"}
	if _, ok := c.alerts[alert]; !ok {
		t.Fatal("索引发布故障缺少告警")
	}
	if level, category, _ := eventLabels(alert.Kind, pathSource{}); level != "严重" || category != "数据同步" {
		t.Fatal(level, category)
	}
}
func TestHaSwitchReceiptRequiresBoth(t *testing.T) {
	var confirmed atomic.Bool
	endpoint := func(name string) *httptest.Server {
		return httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/ha/receipt" {
				t.Error(r.URL.Path)
			}
			platform.JSON(w, 200, map[string]any{"found": true, "id": "pair", "primary": "backend-1", "confirmed": name == "backend-1" || confirmed.Load(), "generation": 11, "result": "success"})
		}))
	}
	a, b := endpoint("backend-1"), endpoint("backend-2")
	defer a.Close()
	defer b.Close()
	c := controller(t, "admin", a.URL)
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: b.URL})
	g := managementGroup{Mode: "pair", Cluster: "test", Members: []string{"backend-1", "backend-2"}, Master: "backend-1"}
	view := synchronizationView{}
	for _, name := range g.Members {
		view.Nodes = append(view.Nodes, syncNode{Name: name, Status: map[string]any{"mode": "pair", "cluster_id": "test", "ha_schema": float64(2)}})
	}
	read := func() haResult { return c.haReceipt(context.Background(), g, view, "backend-1", "pair", "user") }
	if x := read(); x.Result != "running" || x.Confirmed {
		t.Fatal("单边成功不能确认", x)
	}
	confirmed.Store(true)
	if x := read(); x.Result != "success" || !x.Confirmed {
		t.Fatal(x)
	}
	g.ReadOnly = true
	if x := read(); x.Result != "running" || x.Confirmed {
		t.Fatal("未恢复主节点写入即成功", x)
	}
}
