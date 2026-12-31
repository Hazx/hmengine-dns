// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSynchronizationRequiresEveryMemberAndDigest(t *testing.T) {
	node := func(name string, revision float64, hash string) syncNode {
		return syncNode{Name: name, Status: map[string]any{"name": name, "cluster_id": "pair", "mode": "pair", "members": []any{"a", "b"}, "revision": revision, "data_hash": hash, "ha": map[string]any{"sync": "synced"}}}
	}
	a, b := node("a", 1, "same"), node("b", 1, "same")
	if groups := groupSynchronization([]syncNode{a, b}); len(groups) != 1 || groups[0].State != "synced" {
		t.Fatal(groups)
	}
	b.Status["data_hash"] = "different"
	if groups := groupSynchronization([]syncNode{a, b}); groups[0].State != "syncing" {
		t.Fatal(groups)
	}
	if groups := groupSynchronization([]syncNode{a}); groups[0].State != "unknown" {
		t.Fatal("缺少成员被判断为同步完成", groups)
	}
	b.Error = "unreachable"
	if groups := groupSynchronization([]syncNode{a, b}); groups[0].State != "offline" {
		t.Fatal(groups)
	}
	b.Error = ""
	b.Status["ha"] = map[string]any{"sync": "conflict"}
	if groups := groupSynchronization([]syncNode{a, b}); groups[0].State != "conflict" {
		t.Fatal(groups)
	}
}

func TestHASwitchRequiresAdminAndUsesSessionActor(t *testing.T) {
	var actor string
	serve := func(name string) *httptest.Server {
		return httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/status":
				platform.JSON(w, 200, map[string]any{"name": name, "ha_schema": 2, "mode": "pair", "cluster_id": "test", "members": []string{"backend-1", "backend-2"}, "master": "backend-1", "writable": name == "backend-1", "ha": map[string]any{"primary": "backend-1", "read_only": name != "backend-1", "sync": "synced"}})
			case "/api/ha/switch":
				if name != "backend-1" {
					t.Error("交接发往错误节点")
				}
				var command struct {
					Actor string `json:"actor"`
				}
				if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
					t.Error(err)
				}
				actor = command.Actor
				platform.JSON(w, 200, map[string]bool{"ok": true})
			case "/api/ha/receipt":
				platform.JSON(w, 200, map[string]any{"found": true, "id": "switch", "result": "success", "confirmed": true, "primary": "backend-1", "generation": 9})
			default:
				t.Errorf("主备指令被路由到其他接口 %s", r.URL.Path)
			}
		}))
	}
	target, peer := serve("backend-1"), serve("backend-2")
	defer target.Close()
	defer peer.Close()
	for _, role := range []string{"readonly", "operator", "admin"} {
		c := controller(t, role, target.URL)
		c.Config.Backends = append(c.Config.Backends, platform.Node{Name: "backend-2", URL: peer.URL})
		if err := c.openJournal(t.TempDir() + "/events.db"); err != nil {
			t.Fatal(err)
		}
		defer c.journal.db.Close()
		req := httptest.NewRequest("POST", "/api/node?node=backend-1&path=/api/ha/switch", strings.NewReader(`{"id":"switch","actor":"forged","target":"backend-1","token":"opaque"}`))
		req.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		c.Handler().ServeHTTP(response, req)
		if role == "admin" {
			if response.Code != 200 || actor != "user" {
				t.Fatal(response.Code, actor)
			}
		} else if response.Code != 403 {
			t.Fatal(role, response.Code)
		}
	}
}

func TestSynchronizationIncludesMembersFromAllNodeViews(t *testing.T) {
	makeNode := func(name string, members []any, digest string) syncNode {
		return syncNode{Name: name, Status: map[string]any{"cluster_id": "raft", "mode": "raft", "members": members, "master": "a", "revision": float64(1), "data_hash": digest}}
	}
	nodes := []syncNode{makeNode("a", []any{"a", "b"}, "same"), makeNode("b", []any{"a", "b", "c"}, "same"), makeNode("c", []any{"a", "b", "c"}, "lagging")}
	groups := groupSynchronization(nodes)
	if len(groups) != 1 || len(groups[0].Nodes) != 3 || groups[0].State != "syncing" {
		t.Fatal("忽略了其他节点报告的集群成员", groups)
	}
}
