// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

// 通过实际签名通道核对心跳、规则快照与 CNAME 屏蔽的最终归因。
func TestSignedBlockSnapshotCompatibility(t *testing.T) {
	b, err := Open(baseConfig(t, "block-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	server := httptest.NewServer(b.Handler())
	defer server.Close()
	client := &http.Client{Timeout: 2 * time.Second, Transport: platform.NewTransport(testToken, &http.Transport{})}
	request := func(method, path string, data []byte) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %s", path, err, body)
		}
		return body, resp.Header.Get("Content-Type")
	}
	state := *b.Store.State.Load()
	state.Zones = []model.Zone{{Name: "example."}}
	state.Blocks = []model.Block{{ID: "one", Name: "**.target.example.", Generation: 13}}
	state.Records = []model.Record{{ID: "alias", Name: "a.example.", Type: "CNAME", Value: "www.target.example.", TTL: 60}}
	if v := b.Store.ApplyCommand(store.Command{ID: "blocks", Actor: "admin", State: state, Time: time.Now().Unix(), Expected: state.Revision}); v.Error != "" {
		t.Fatal(v)
	}
	state = *b.Store.State.Load()
	b.Engine.Set(state)
	want := model.NewBlockPolicy(state)
	for _, args := range []string{"?blocks=2", ""} {
		var hb struct {
			Version string `json:"block_version"`
			Cache   string `json:"cache_version"`
		}
		var snap struct {
			Version string            `json:"block_version"`
			Policy  model.BlockPolicy `json:"policy"`
		}
		body, _ := request("GET", "/heartbeat"+args, nil)
		if err := json.Unmarshal(body, &hb); err != nil {
			t.Fatal(err)
		}
		body, _ = request("GET", "/api/blocks"+args, nil)
		if err := json.Unmarshal(body, &snap); err != nil {
			t.Fatal(err)
		}
		if hb.Version != snap.Version || snap.Version != snap.Policy.Version() || len(snap.Policy.Rules) != 1 || hb.Cache == "" {
			t.Fatalf("%#v %#v", hb, snap)
		}
		if args != "" {
			if hb.Version != want.Version() || snap.Policy.Rules[0].ID != "one" {
				t.Fatal("管理与网关的快照摘要不一致")
			}
		} else if snap.Policy.Rules[0] != (model.BlockRule{Name: "**.target.example."}) {
			t.Fatal("旧快照包含额外字段")
		}
	}
	q, _ := new(dns.Msg).SetQuestion("a.example.", dns.TypeA).Pack()
	_, legacy := request("POST", "/api/resolve?details=1", q)
	if legacy != "application/dns-message; blocked=1" {
		t.Fatal(legacy)
	}
	data, content := request("POST", "/api/resolve?details=1&blocks=2", q)
	m := new(dns.Msg)
	if err := m.Unpack(data); err != nil || m.Rcode != dns.RcodeNameError || len(m.Answer) != 0 {
		t.Fatal(err, m)
	}
	_, raw, ok := strings.Cut(content, "; rule=")
	var hit model.BlockRule
	bin, err := base64.RawURLEncoding.DecodeString(raw)
	if !ok || err != nil || json.Unmarshal(bin, &hit) != nil || hit.ID != "one" || hit.Generation != state.Blocks[0].Generation || hit.Matched != "www.target.example." {
		t.Fatalf("归因错误 %+v %s", hit, content)
	}
}
