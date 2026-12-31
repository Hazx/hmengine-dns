// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/diagnostic"
	"hmengine-dns/backend/internal/model"
)

func traceItem(t *testing.T, name string, typ uint16) diagnostic.Question {
	t.Helper()
	b, err := question(name, typ).Pack()
	if err != nil {
		t.Fatal(err)
	}
	return diagnostic.Question{Wire: b}
}

func TestDiagnosticPathAndProbeIsolation(t *testing.T) {
	a, b := testUDP(t), testUDP(t)
	a.mode.Store(1)
	s := model.Default()
	s.Groups[0].Servers = []string{a.url}
	s.Groups[0].FallbackServers = []string{b.url}
	s.Forwards = []model.Forward{{Suffix: "outside.test.", Group: "default"}}
	s.Records = []model.Record{{ID: "a", Name: "app.test.", Type: "CNAME", TTL: 300, Value: "outside.test."}}
	e := engine(t, s)
	ip := netip.MustParseAddr("127.0.0.1")
	req := diagnostic.Request{Mode: "preview", Items: []diagnostic.Question{traceItem(t, "app.test.", dns.TypeA)}}
	rows, err := e.Diagnostics(context.Background(), req, ip)
	if err != nil || len(rows) != 1 || rows[0].Group != "default" || len(rows[0].Wire) != 0 || a.calls.Load() != 0 || b.calls.Load() != 0 {
		t.Fatal(rows, err)
	}
	linked := false
	for _, v := range rows[0].Links {
		if v.Page == "routing" && strings.HasPrefix(v.ID, "f-") {
			linked = true
		}
	}
	if !linked {
		t.Fatal(rows[0].Links)
	}
	req.Mode = "query"
	rows, err = e.Diagnostics(context.Background(), req, ip)
	if err != nil || len(rows) != 1 || rows[0].Origin != "上游解析" || rows[0].LocalAnswers != 1 {
		t.Fatal(rows, err)
	}
	attempts := rows[0].Attempts.([]routingAttempt)
	if len(attempts) != 2 || attempts[0].Reason == "" || attempts[1].Tier != "fallback" {
		t.Fatal(attempts)
	}
	if e.Metrics.Requests.Load() != 0 || e.Metrics.Forwarded.Load() != 0 || e.index.Load().upstreams["default"].primary.Load() != 0 {
		t.Fatal("诊断写入业务统计或轮询")
	}
	req.Items = append(req.Items, req.Items[0])
	if _, err = e.Diagnostics(context.Background(), req, ip); err == nil {
		t.Fatal("同一真实请求不允许批量发出")
	}
}
func TestDiagnosticViewBlockAndAuthority(t *testing.T) {
	s := model.Default()
	s.AllowedCIDRs = []string{"192.0.2.0/24"}
	s.Views = []model.View{{Name: "office", CIDRs: s.AllowedCIDRs}}
	s.Zones = []model.Zone{{Name: "internal.test."}}
	s.Blocks = []model.Block{{ID: "b", Name: "blocked.test."}}
	s.Policies = []model.Policy{{Suffix: "deny.test.", Action: "refuse"}}
	s.Records = []model.Record{
		{ID: "c", Name: "alias.test.", Type: "CNAME", Value: "blocked.test.", TTL: 30},
		{ID: "a", Name: "*.internal.test.", Type: "A", Value: "192.0.2.15", View: "office", TTL: 300, ExpiresAt: time.Now().Unix() + 81},
		{ID: "f", Name: "forced.test.", Type: "A", Value: "192.0.2.1", TTL: 300, ForceResolve: true}}
	e := engine(t, s)
	ip := netip.MustParseAddr("192.0.2.1")
	for _, tc := range []struct {
		name   string
		typ    uint16
		origin string
		code   int
	}{
		{"alias.test.", dns.TypeA, "域名屏蔽", 3}, {"deny.test.", dns.TypeA, "访问策略", 5},
		{"app.internal.test.", dns.TypeA, "内网记录", 0}, {"forced.test.", dns.TypeAAAA, "强制解析", 0},
		{"app.internal.test.", dns.TypeMX, "权威区域", 0}} {
		item := traceItem(t, tc.name, tc.typ)
		for _, mode := range []string{"query", "preview"} {
			rows, err := e.Diagnostics(context.Background(), diagnostic.Request{Mode: mode, Items: []diagnostic.Question{item}}, ip)
			if err != nil || len(rows) != 1 {
				t.Fatal(err)
			}
			r := rows[0]
			m := new(dns.Msg)
			if m.Unpack(r.Wire) != nil || r.Origin != tc.origin || r.View != "office" || m.Rcode != tc.code {
				t.Fatal(mode, tc, r)
			}
			if tc.origin == "权威区域" {
				found := false
				for _, link := range r.Links {
					if link.Page == "zones" && link.ID == model.ZoneKey(s.Zones[0]) {
						found = true
					}
				}
				if !found {
					t.Fatal(r.Links)
				}
			}
			if tc.origin == "内网记录" && (!strings.Contains(strings.Join(r.Steps, " "), "通配") || TTL(m) > 81) {
				t.Fatal(r)
			}
		}
	}
	v := "office"
	item := traceItem(t, "app.internal.test.", dns.TypeA)
	forced := item
	forced.View = &v
	req := diagnostic.Request{Mode: "preview", Items: []diagnostic.Question{item, forced}}
	rows, err := e.Diagnostics(context.Background(), req, netip.MustParseAddr("127.0.0.1"))
	if err != nil || rows[0].Origin != "来源拒绝" || rows[1].Origin != "内网记录" || rows[1].Source != "" {
		t.Fatal(rows, err)
	}
	req.Mode = "query"
	req.Items = req.Items[1:]
	if _, err = e.Diagnostics(context.Background(), req, ip); err == nil {
		t.Fatal("真实查询不得强制视图")
	}
}
