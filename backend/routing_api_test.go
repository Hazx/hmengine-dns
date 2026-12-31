// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
	"strings"
	"testing"
	"time"
)

func draftRouting(s model.State) *routingConfig {
	s.RoutingIDs()
	return &routingConfig{Groups: s.Groups, Forwards: append([]model.Forward{}, s.Forwards...), Bootstrap: s.EffectiveBootstrap()}
}

func TestRoutingPairApplyAndHistory(t *testing.T) {
	f := newPairFixture(t)
	old := f.b[0].Store.State.Load()
	config := draftRouting(*old)
	config.Groups = append(config.Groups, model.Group{Name: "office", Servers: []string{"udp://192.0.2.1:53", "tcp://192.0.2.2:53"}, DisabledServers: []string{"tcp://192.0.2.2:53"}})
	config.Forwards = append(config.Forwards, model.Forward{Suffix: "Example.Net", Group: "office", CreatedBy: "wrong"})
	q := routingRequest{ID: "routing-1", Actor: "admin", Expected: old.Revision, Config: config}
	var p struct {
		Token, Fingerprint string
		Changes            []model.Change
		DNS                bool `json:"dns_changed"`
	}
	if f.request(t, 0, "/api/routing/preview", q, &p) != 200 || !p.DNS || len(p.Changes) != 2 {
		t.Fatal(p)
	}
	q.Token = p.Token
	q.Config.Forwards[0].Group = "default"
	if f.request(t, 0, "/api/routing/apply", q, nil) != 409 {
		t.Fatal("接受与预览不一致的请求")
	}
	q.Config.Forwards[0].Group = "office"
	var result store.Result
	for range 2 {
		if f.request(t, 0, "/api/routing/apply", q, &result) != 200 || result.Revision != old.Revision+1 {
			t.Fatal(result)
		}
	}
	eventually(t, 5*time.Second, func() bool { return f.b[1].Store.State.Load().Revision == result.Revision })
	next := f.b[1].Store.State.Load()
	if model.Hash(*next) != model.Hash(*f.b[0].Store.State.Load()) || next.Forwards[0].CreatedBy != "admin" || next.Forwards[0].Suffix != "example.net." || len(next.Groups[1].Active().Servers) != 1 {
		t.Fatal(next)
	}
	var report struct{ Group string }
	if f.request(t, 1, "/api/routing/query", routingRequest{Mode: "match", Expected: result.Revision, Name: "x.example.net", Type: "A", Source: "192.0.2.15"}, &report) != 200 || report.Group != "office" {
		t.Fatal(report)
	}
	var readback map[string]any
	if f.request(t, 0, "/api/routing/query", map[string]any{}, &readback) != 200 || readback["groups"] == nil {
		t.Fatal(readback)
	}
	for _, field := range []string{"records", "blocks", "common_records", "allowed_cidrs", "policies"} {
		if _, ok := readback[field]; ok {
			t.Fatal(field)
		}
	}
	id := next.Forwards[0].ID
	config = draftRouting(*next)
	config.Forwards[0].Remark = "用于测试"
	q = routingRequest{ID: "routing-2", Actor: "admin", Expected: next.Revision, Config: config}
	if f.request(t, 0, "/api/routing/preview", q, &p) != 200 || p.DNS || len(p.Changes) != 1 {
		t.Fatal(p)
	}
	q.Token = p.Token
	if f.request(t, 0, "/api/routing/apply", q, &result) != 200 {
		t.Fatal(result)
	}
	final := f.b[0].Store.State.Load()
	if final.DNSRevision != next.DNSRevision || model.DNSHash(*final) != model.DNSHash(*next) {
		t.Fatal("备注影响解析")
	}
	if err := f.b[0].Store.Drain(); err != nil {
		t.Fatal(err)
	}
	image, err := f.b[0].Store.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, data := range image.Pending {
		var e store.Event
		if err := json.Unmarshal(data, &e); err != nil {
			t.Fatal(err)
		}
		if e.Action == "routing.update" {
			found[e.ID] = true
		}
	}
	if !found["routing-1"] || !found["routing-2"] {
		t.Fatal("主备快照未保留上游变更", found)
	}
	var history struct{ Items []store.RoutingVersion }
	if f.request(t, 0, "/api/routing/query", routingRequest{Mode: "history", Kind: "forward", Expected: final.Revision, Target: id}, &history) != 200 || len(history.Items) != 2 || !strings.Contains(string(history.Items[0].After), "用于测试") {
		t.Fatal(history)
	}
	var receipt struct {
		Committed bool
		Revision  uint64
	}
	if f.request(t, 0, "/api/routing/query", routingRequest{Mode: "result", ID: q.ID, Actor: q.Actor, Fingerprint: p.Fingerprint}, &receipt) != 200 || !receipt.Committed || receipt.Revision != final.Revision {
		t.Fatal(receipt)
	}
	q.ID = "stale"
	if f.request(t, 0, "/api/routing/preview", q, nil) != 409 {
		t.Fatal("接受过期变更")
	}
	raw, _ := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: *final, SHA256: model.Hash(*final)})
	var restored model.Backup
	if json.Unmarshal(raw, &restored) != nil || restored.Validate() != nil || model.Hash(restored.State) != model.Hash(*final) {
		t.Fatal("全局备份不一致")
	}
}

func TestRoutingValidationAndLegacy(t *testing.T) {
	s := model.Default()
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.Groups = append(s.Groups, model.Group{Name: "dept", Servers: []string{"tcp://192.0.2.11:53"}})
	s.Forwards = []model.Forward{{Suffix: "example.", Group: "default"}, {Suffix: "example.", View: "office", Group: "dept"}}
	prev := model.Hash(s)
	if len(routingLegacy(s)) == 0 || model.MatchForward(s.Forwards, "a.example.", "office") != 0 {
		t.Fatal("旧规则不应静默改道")
	}
	run := func(edit func(*routingConfig)) (model.State, error) {
		cfg := draftRouting(s)
		edit(cfg)
		next, _, _, err := routingPlan(s, routingRequest{ID: "preview", Actor: "one", Config: cfg}, 100, "")
		return next, err
	}
	next, err := run(func(c *routingConfig) { c.Forwards[1].ViewFirst = true })
	if err != nil || model.MatchForward(next.Forwards, "a.example.", "office") != 1 {
		t.Fatal(next, err)
	}
	next, err = run(func(c *routingConfig) { c.Groups[1].Name = "renamed" })
	if err != nil || next.Forwards[1].Group != "renamed" {
		t.Fatal(next, err)
	}
	for i, invalid := range []func(*routingConfig){
		func(c *routingConfig) { c.Groups[0].Disabled = true },
		func(c *routingConfig) { c.Groups[0].Name = "abc" },
		func(c *routingConfig) { c.Groups[1].Disabled = true },
		func(c *routingConfig) { c.Groups = c.Groups[:1] },
		func(c *routingConfig) { c.Groups[1].DisabledServers = c.Groups[1].Servers },
		func(c *routingConfig) { c.Groups[1].Servers = []string{"udp://192.0.2.5:0"} },
		func(c *routingConfig) { c.Groups[1].Servers = []string{"udp://192.0.2.5:53/path"} },
		func(c *routingConfig) { c.Groups[1].Servers = []string{"udp://192.0.2.5:53", "udp://192.0.2.5:053"} },
		func(c *routingConfig) { c.Forwards[0].Suffix = " " },
		func(c *routingConfig) {
			c.Forwards = append(c.Forwards, model.Forward{Suffix: "EXAMPLE", Group: "dept"})
		},
	} {
		if _, err = run(invalid); err == nil {
			t.Fatal("误接受非法配置", i)
		}
	}
	if model.Hash(s) != prev {
		t.Fatal("预览修改原配置")
	}
}

func TestRoutingImpactAndLegacyNormalization(t *testing.T) {
	old := model.Default()
	old.Zones = []model.Zone{{Name: "zone.example."}}
	old.Policies = []model.Policy{{Suffix: "example.", Action: "refuse"}}
	old.Blocks = []model.Block{{ID: "b", Name: "*.example."}}
	config := draftRouting(old)
	config.Forwards = []model.Forward{{Group: "default", Suffix: "_msdcs.zone.example"}}
	next, ch, notes, err := routingPlan(old, routingRequest{ID: "one", Actor: "user", Config: config}, 100, "")
	if err != nil || len(ch) != 1 || len(notes) != 3 || next.Forwards[0].Suffix != "_msdcs.zone.example." {
		t.Fatal(err, ch, notes)
	}
	config.Groups[0].Servers = []string{"udp://[::1]:53", "https://dns.example/dns-query"}
	config.Groups[0].FallbackServers = []string{"udp://[0:0:0:0:0:0:0:1]:53"}
	config.Forwards[0].Suffix = "."
	_, _, notes, err = routingPlan(old, routingRequest{ID: "two", Actor: "user", Config: config}, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"根后缀", "相同地址", "循环转发"} {
		if !strings.Contains(strings.Join(notes, " "), label) {
			t.Fatal(notes)
		}
	}
}
