// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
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
)

func TestHeartbeatAndResolveWireCompatibility(t *testing.T) {
	b, e := Open(baseConfig(t, "backend-test"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	putRaftFixture(t, b, "resolve-v2", "192.0.2.100")
	state := b.Engine.State()
	if len(state.Records) == 0 {
		t.Fatal("缺少解析记录")
	}
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()
	client := &http.Client{Transport: platform.NewTransport(testToken, nil), Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	for _, v2 := range []bool{false, true} {
		path := "/heartbeat?blocks=2"
		if v2 {
			path += "&acl_schema=2"
		}
		r, e := client.Get(srv.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		var info struct {
			Resolve int    `json:"resolve_schema"`
			Policy  string `json:"policy_version"`
			ACL     struct {
				Revision uint64   `json:"revision"`
				Digest   string   `json:"policy_digest"`
				Values   []string `json:"allowed_cidrs"`
			} `json:"query_acl"`
		}
		err := json.NewDecoder(r.Body).Decode(&info)
		r.Body.Close()
		if err != nil || r.StatusCode != 200 || info.Resolve != 2 || info.ACL.Revision != state.DNSRevision {
			t.Fatal(err, r.StatusCode, info)
		}
		if v2 && (info.ACL.Digest != info.Policy || info.Policy == "" || info.ACL.Values != nil) || !v2 && (info.ACL.Digest != "" || info.ACL.Values == nil) {
			t.Fatal("心跳版本协商失败", info)
		}
		query := new(dns.Msg).SetQuestion(state.Records[0].Name, dns.TypeA)
		wire, err := query.Pack()
		if err != nil {
			t.Fatal(err)
		}
		path = "/api/resolve?blocks=2&details=1&policies=1&budget_ms=1000"
		if v2 {
			path += "&resolve_schema=2"
		}
		req, e := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(wire))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/dns-message")
		req.Header.Set("X-DNS-Client-IP", "192.0.2.18")
		answer, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		raw, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		if err != nil || answer.StatusCode != 200 {
			t.Fatal(err, answer.StatusCode)
		}
		media := answer.Header.Get("Content-Type")
		if v2 {
			meta, body, err := model.UnpackResolve(raw)
			if err != nil || media != model.ResolveMedia || meta.Backend != b.Config.Name || meta.Cluster != b.Config.ClusterID || meta.Instance != b.ha.identity.Instance || meta.Version != b.Engine.Version() || meta.Receipt.PublishedRevision != state.Revision || meta.Receipt.Version != info.Policy {
				t.Fatal("解析元数据与心跳不一致", err, meta)
			}
			raw = body
		} else if !strings.HasPrefix(media, "application/dns-message; access=") || answer.Header.Get("X-DNS-Version") != b.Engine.Version() {
			t.Fatal("旧协议兼容性", media)
		}
		reply := new(dns.Msg)
		if reply.Unpack(raw) != nil || reply.Id != query.Id || len(reply.Answer) != 1 {
			t.Fatal(reply)
		}
	}
}
