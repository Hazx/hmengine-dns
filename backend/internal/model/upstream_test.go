// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestUpstreamFallbackDefaultsAndValidation(t *testing.T) {
	var group Group
	if err := json.Unmarshal([]byte(`{"name":"default","servers":["udp://223.5.5.5:53"]}`), &group); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(group)
	if strings.Contains(string(raw), "timeout") || strings.Contains(string(raw), "fallback_servers") {
		t.Fatal("旧配置序列化内容发生变化", string(raw))
	}
	a, b, c, err := group.Timeouts()
	if err != nil || a != 2*time.Second || b != time.Second || c != 300*time.Millisecond {
		t.Fatal(a, b, c, err)
	}
	group.FallbackServers = []string{"udp://223.6.6.6:53"}
	for _, value := range []string{"0s", "-1s", "bad"} {
		group.PrimaryTimeout = value
		state := Default()
		state.Groups = []Group{group}
		if err := Normalize(&state); err == nil {
			t.Fatal("接受无效首选超时", value)
		}
	}
	group.PrimaryTimeout = "1500ms"
	group.FallbackServerTimeout = "200ms"
	state := Default()
	state.Groups = []Group{group}
	if err := Normalize(&state); err != nil {
		t.Fatal(err)
	}
	state.Groups[0].FallbackServers = []string{"udp://invalid.example:53"}
	if err := Normalize(&state); err == nil {
		t.Fatal("备用上游未执行地址校验")
	}
}
