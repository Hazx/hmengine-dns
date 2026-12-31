// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func TestManagementRoutesReadsPreviewsAndWritesToMaster(t *testing.T) {
	var primary atomic.Int32
	primary.Store(2)
	var offline atomic.Bool
	var writes atomic.Int32
	const secret = "secret-backend-token-12345678"
	servers := make([]*httptest.Server, 2)
	for index := range servers {
		index := index + 1
		name := []string{"backend-1", "backend-2"}[index-1]
		servers[index-1] = httptest.NewServer(platform.NewAuth(secret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			if index == 2 && offline.Load() {
				platform.Error(w, 503, http.ErrServerClosed)
				return
			}
			leader := []string{"backend-1", "backend-2"}[primary.Load()-1]
			switch r.URL.Path {
			case "/api/status":
				platform.JSON(w, 200, map[string]any{"name": name, "mode": "pair", "cluster_id": "company", "master": leader, "members": []string{"backend-1", "backend-2"}, "ha": map[string]any{"primary": leader, "read_only": name != leader || offline.Load(), "reason": "对端失联"}})
			case "/api/state":
				if r.Method == "PUT" {
					if name != leader {
						t.Error("写入路由到备节点")
					}
					writes.Add(1)
					platform.JSON(w, 200, map[string]int{"revision": index + 1})
					return
				}
				state := model.Default()
				state.Revision = uint64(index)
				platform.JSON(w, 200, state)
			case "/api/preview", "/api/backup", "/api/backup/preview", "/api/backup/restore":
				if name != leader {
					t.Error("公共配置操作路由到备节点", r.URL.Path)
				}
				platform.JSON(w, 200, map[string]string{"node": name})
			case "/api/control":
				platform.JSON(w, 200, map[string]bool{"ok": true})
			default:
				platform.Error(w, 404, http.ErrNotSupported)
			}
		}))
		defer servers[index-1].Close()
	}
	c := controller(t, "admin", servers[0].URL)
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: servers[1].URL})
	request := func(method, route, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, r)
		return w
	}
	for _, route := range []string{"/api/state", "/api/backup", "/api/preview", "/api/backup/preview"} {
		method := "GET"
		if strings.Contains(route, "preview") {
			method = "POST"
		}
		response := request(method, "/api/node?scope=management&node=backend-1&path="+route, `{}`)
		if response.Code != 200 || response.Header().Get("X-HM-Sync-Node") != "backend-2" {
			t.Fatal(route, response.Code, response.Body.String())
		}
	}
	response := request("POST", "/api/records/import/preview", `{"node":"backend-1","data":{"format":"hmengine-dns-records/2","records":[]}}`)
	var preview struct {
		State model.State `json:"state"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &preview) != nil || preview.State.Revision != 2 {
		t.Fatal("导入未使用主节点版本", response.Code, response.Body.String())
	}
	response = request("PUT", "/api/node?scope=management&node=backend-1&path=/api/state", `{"id":"write","expected":2,"state":{}}`)
	if response.Code != 200 || writes.Load() != 1 {
		t.Fatal(response.Code, response.Body.String())
	}
	response = request("PUT", "/api/node?scope=management&group=foreign&node=backend-1&path=/api/state", `{"id":"foreign","expected":2,"state":{}}`)
	if response.Code != 503 || writes.Load() != 1 {
		t.Fatal("错误管理对象仍可写入", response.Code)
	}
	primary.Store(1)
	c.syncVersion.Add(1) // 模拟缓存窗口结束后的角色重新发现。
	response = request("GET", "/api/node?scope=management&node=backend-2&path=/api/state", ``)
	if response.Code != 200 || response.Header().Get("X-HM-Sync-Node") != "backend-1" {
		t.Fatal("未跟随切换后的主节点", response.Code, response.Body.String())
	}
	primary.Store(2)
	offline.Store(true)
	c.syncVersion.Add(1)
	response = request("GET", "/api/node?scope=management&node=backend-2&path=/api/state", ``)
	if response.Code != 200 || response.Header().Get("X-HM-Read-Only") != "true" || response.Header().Get("X-HM-Sync-Node") != "backend-1" {
		t.Fatal("失联时未回退到只读快照", response.Code, response.Body.String())
	}
	response = request("PUT", "/api/node?scope=management&node=backend-1&path=/api/state", `{"id":"blocked","expected":1,"state":{}}`)
	if response.Code != 503 || writes.Load() != 1 {
		t.Fatal("只读时接受业务写入", response.Code)
	}
	response = request("POST", "/api/node?node=backend-1&path=/api/control", `{"id":"refresh","action":"refresh"}`)
	if response.Code != 200 {
		t.Fatal("只读影响节点控制", response.Code, response.Body.String())
	}
}

func TestManagementReadCacheAndFreshWriteDiscovery(t *testing.T) {
	const secret = "secret-backend-token-12345678"
	var leader, statusCalls atomic.Int32
	leader.Store(1)
	servers := make([]*httptest.Server, 2)
	for i := range servers {
		i := i + 1
		name := []string{"backend-1", "backend-2"}[i-1]
		servers[i-1] = httptest.NewServer(platform.NewAuth(secret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			master := []string{"backend-1", "backend-2"}[leader.Load()-1]
			if r.URL.Path == "/api/status" {
				statusCalls.Add(1)
				platform.JSON(w, 200, map[string]any{"name": name, "mode": "pair", "cluster_id": "local", "master": master, "members": []string{"backend-1", "backend-2"}, "ha": map[string]any{"primary": master, "read_only": name != master}})
				return
			}
			if r.Method == "PUT" && name != master {
				t.Error("write used cached old primary")
			}
			platform.JSON(w, 200, map[string]string{"node": name})
		}))
		defer servers[i-1].Close()
	}
	c := controller(t, "admin", servers[0].URL)
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: servers[1].URL})
	c.Config.SyncInterval = time.Minute
	call := func(method string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/node?scope=management&node=backend-1&path=/api/state", strings.NewReader(`{"id":"fresh","expected":1,"state":{}}`))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, r)
		return w
	}
	for range 2 {
		if w := call("GET"); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
	}
	if statusCalls.Load() != 2 {
		t.Fatal("reads did not share valid discovery", statusCalls.Load())
	}
	leader.Store(2)
	w := call("PUT")
	if w.Code != 200 || w.Header().Get("X-HM-Sync-Node") != "backend-2" || statusCalls.Load() != 4 {
		t.Fatal("write did not rediscover", w.Code, w.Body, statusCalls.Load())
	}
}

func TestManagementKeepsIndependentNodesSeparate(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: "http://127.0.0.1:2"})
	view := synchronizationView{Nodes: []syncNode{{Name: "backend-1", Status: map[string]any{"mode": "standalone", "cluster_id": "same", "master": "backend-1"}}, {Name: "backend-2", Status: map[string]any{"mode": "standalone", "cluster_id": "same", "master": "backend-2"}}}}
	groups := c.managementOptions(view)
	if len(groups) != 2 || groups[0].Key == groups[1].Key || len(groups[0].Members) != 1 {
		t.Fatal(groups)
	}
	failed := c.managementOptions(synchronizationView{Nodes: []syncNode{{Name: "backend-1", Error: "offline"}, {Name: "backend-2", Error: "offline"}}})
	if len(failed) != 2 || !failed[0].ReadOnly || failed[0].ReadNode != "" || failed[0].Key != groups[0].Key {
		t.Fatal("失联后管理对象身份丢失", failed)
	}
}

func TestManagementRaftAndForeignMasterBoundaries(t *testing.T) {
	c := controller(t, "admin", "http://127.0.0.1:1")
	for _, name := range []string{"backend-2", "backend-3"} {
		c.Config.Backends = append(c.Config.Backends, platform.Node{Name: name, URL: "http://127.0.0.1:1"})
	}
	view := synchronizationView{}
	for _, name := range []string{"backend-1", "backend-2", "backend-3"} {
		view.Nodes = append(view.Nodes, syncNode{Name: name, Status: map[string]any{"mode": "raft", "cluster_id": "raft-main", "master": "backend-3", "members": []any{"backend-1", "backend-2", "backend-3"}}})
	}
	groups := c.managementOptions(view)
	if len(groups) != 1 || groups[0].ReadOnly || groups[0].ReadNode != "backend-3" {
		t.Fatal(groups)
	}
	for i := range view.Nodes {
		view.Nodes[i].Status["master"] = "foreign"
	}
	groups = c.managementOptions(view)
	if !groups[0].ReadOnly || groups[0].Master != "foreign" || groups[0].ReadNode == "foreign" {
		t.Fatal("越过组边界选择主节点", groups)
	}
}
