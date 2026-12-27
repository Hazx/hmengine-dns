// Copyright (c) 2026 Hazx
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
	target := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ha/switch" {
			t.Errorf("主备指令被路由到其他接口 %s", r.URL.Path)
		}
		var command struct {
			Actor string `json:"actor"`
		}
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
		}
		actor = command.Actor
		platform.JSON(w, 200, map[string]bool{"ok": true})
	}))
	defer target.Close()
	for _, role := range []string{"readonly", "operator", "admin"} {
		c := controller(t, role, target.URL)
		req := httptest.NewRequest("POST", "/api/node?node=backend-1&path=/api/ha/switch", strings.NewReader(`{"id":"switch","actor":"forged"}`))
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
