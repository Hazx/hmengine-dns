// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBlockQueryScopeAndIdentity(t *testing.T) {
	const now int64 = 200000
	b := &Backend{}
	s := model.Default()
	for i := 0; i < 55; i++ {
		s.Blocks = append(s.Blocks, model.Block{ID: fmt.Sprint(i), Name: fmt.Sprintf("rule%d.test.", i), Owner: fmt.Sprint(i % 2), CreatedAt: int64(i + 1)})
	}
	s.Blocks[54].Generation = 4
	q := blockQuery{Page: 2, Size: 25, IDs: []string{"0", "1", "missing"}, Filter: map[string]string{"owner": "0"}}
	out, err := b.queryBlocks(context.Background(), &s, q, now)
	if err != nil || out["total"] != 28 || len(out["inside"].([]string)) != 1 || len(out["outside"].([]string)) != 1 || out["rows"].([]*blockRow)[0].ID != "4" {
		t.Fatal(out, err)
	}
	q.Mode = "export"
	if _, err = b.queryBlocks(context.Background(), &s, q, now); err == nil {
		t.Fatal("不可静默忽略已删除的选中项")
	}
	q.IDs = q.IDs[:2]
	out, err = b.queryBlocks(context.Background(), &s, q, now)
	if err != nil || len(out["rows"].([]*blockRow)) != 2 {
		t.Fatal(out, err)
	}
	q.Mode = ""
	q.Page = 1
	q.Sort = "hits"
	q.Desc = true
	hit := model.RuleHits{ID: "54", Name: "rule54.test.", Generation: 4, Hits: 4, Direct: 4, LastHit: now}
	stale := hit
	stale.Generation--
	g := model.BlockGateway{Gateway: "g", Started: now - 86500, Healthy: true, Version: model.NewBlockPolicy(s).Version(), Rules: []model.RuleHits{hit, stale}}
	q.Gateways = []model.BlockGateway{g, {Gateway: "other", Unavailable: true}}
	out, err = b.queryBlocks(context.Background(), &s, q, now)
	if err != nil || out["rows"].([]*blockRow)[0].Hits != 4 || out["sync"].(map[string]any)["partial"] != true {
		t.Fatal(err, out)
	}
	q.Filter = map[string]string{"search": "domain:RULE54.TEST", "min_hits": "4", "last_from": "150000"}
	out, err = b.queryBlocks(context.Background(), &s, q, now)
	if err != nil || out["total"] != 1 {
		t.Fatal(out, err)
	}
}
func TestBlockQueryMissingHitCoverage(t *testing.T) {
	const now int64 = 200000
	b := &Backend{}
	s := model.Default()
	s.Blocks = []model.Block{{ID: "a", Name: "a.test."}, {ID: "b", Name: "b.test."}}
	g := model.BlockGateway{Gateway: "g", Started: now - 86500, Healthy: true, Version: model.NewBlockPolicy(s).Version(),
		Rules: []model.RuleHits{{ID: "a", Name: "a.test.", Hits: 3, LastHit: now}}}
	offline := model.BlockGateway{Gateway: "other", Unavailable: true}
	restarted := g
	restarted.Started = now - 3600
	query := func(mode string, gateways []model.BlockGateway, filter map[string]string) (map[string]any, error) {
		return b.queryBlocks(context.Background(), &s, blockQuery{Mode: mode, Gateways: gateways, Filter: filter}, now)
	}
	for _, mode := range []string{"", "ids", "selection", "export"} {
		for _, gateways := range [][]model.BlockGateway{nil, {offline}, {g, offline}, {restarted}} {
			for _, filter := range []map[string]string{{"hits": "no"}, {"max_hits": "0"}, {"max_hits": "5"}, {"last_to": "200000"}} {
				if _, err := query(mode, gateways, filter); err == nil {
					t.Fatalf("统计缺失时不能基于上限或零命中选择规则 mode=%q filter=%v gateways=%v", mode, filter, gateways)
				}
			}
		}
		for _, filter := range []map[string]string{{"hits": "yes"}, {"min_hits": "1"}, {"last_from": "180000"}} {
			if _, err := query(mode, nil, filter); err == nil {
				t.Fatalf("统计不可用时接受了筛选 mode=%q filter=%v", mode, filter)
			}
		}
	}
	if out, err := query("", nil, map[string]string{"search": "a.test"}); err != nil || out["total"] != 1 {
		t.Fatal("普通筛选应当继续工作", out, err)
	}
	if out, err := query("", []model.BlockGateway{g, offline}, map[string]string{"hits": "yes", "min_hits": "3", "last_from": "180000"}); err != nil || out["total"] != 1 {
		t.Fatal("部分覆盖时应保留已经观察到的命中", out, err)
	}
	out, err := query("ids", []model.BlockGateway{g}, map[string]string{"hits": "no", "max_hits": "0"})
	if err != nil || len(out["ids"].([]string)) != 1 || out["ids"].([]string)[0] != "b" {
		t.Fatal("完整覆盖时应能筛选零命中规则", out, err)
	}
}

func TestBlockMatchImpactAndRelease(t *testing.T) {
	s := model.Default()
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.Blocks = []model.Block{{ID: "all", Name: "**.example.test."}, {ID: "sub", Name: "*.example.test."}, {ID: "except", Name: "a.example.test.", Action: "allow", View: "office", ExpiresAt: 500}, {ID: "off", Name: "a.example.test.", Disabled: true}}
	s.Records = []model.Record{
		{ID: "local", Name: "a.example.test.", Type: "A", Value: "192.0.2.1", TTL: 60, ForceResolve: true},
		{ID: "first", Name: "alias.test.", Type: "CNAME", Value: "via.test.", TTL: 60},
		{ID: "second", Name: "via.test.", Type: "CNAME", Value: "a.example.test.", TTL: 60},
		{ID: "wild", Name: "*.wild.test.", Type: "A", Value: "192.0.2.8", TTL: 60},
	}
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		now     int64
		ip      string
		blocked bool
	}{{300, "192.0.2.17", false}, {500, "192.0.2.17", true}, {300, "", true}} {
		m, err := matchBlocks(&s, blockCheck{Name: "alias.test", IP: tc.ip}, tc.now)
		if err != nil || m["blocked"] != tc.blocked || len(m["steps"].([]any)) != 3 {
			t.Fatal(err, m)
		}
	}
	b := &Backend{}
	for _, action := range []struct {
		ids    []string
		expect string
	}{{[]string{"sub"}, "retained"}, {[]string{"all", "sub"}, "released"}} {
		cmd := blockCommand{ID: "change", Actor: "operator", Action: "disable", IDs: action.ids, Expected: s.Revision}
		next, p, err := blockPlan(s, cmd, 300)
		if err != nil {
			t.Fatal(err)
		}
		report := b.enrichBlockPreview(&s, &next, p, 300)
		if len(report.Impact) != 3 || report.Impact[0].Change != action.expect {
			t.Fatal(report)
		}
	}
	next, p, err := blockPlan(s, blockCommand{ID: "w", Actor: "a", Action: "save", Rule: model.Block{Name: "one.wild.test"}, Expected: s.Revision}, 300)
	if err != nil {
		t.Fatal(err)
	}
	if r := b.enrichBlockPreview(&s, &next, p, 300); !r.HighRisk || len(r.Impact) != 2 || r.Impact[0].ID != "wild" || r.Impact[1].View != "office" {
		t.Fatal(r)
	}
	if len(riskWarnings(&s, model.Block{Name: "**.co.uk."})) == 0 || len(riskWarnings(&s, model.Block{Name: "*.example.test."})) != 0 {
		t.Fatal("公共后缀检测不正确")
	}
}
func TestBlockQueryEndpointValidation(t *testing.T) {
	s := model.Default()
	s.Revision = 8
	n, err := model.BlockName("*.例子.test")
	if err != nil {
		t.Fatal(err)
	}
	s.Blocks = []model.Block{{Name: n, ID: "x", ExpiresAt: time.Now().Unix() + 3600}}
	b := Backend{Store: &store.Store{}}
	b.Store.State.Store(&s)
	for _, tc := range []struct {
		raw  string
		code int
	}{
		{`{"mode":"detail","expected":7,"id":"x"}`, 409},
		{`{"filter":{"min_hits":"-4"}}`, 400},
		{`{"filter":{"search":"match:测试.例子.test."}}`, 200},
		{`{"filter":{"search":"例子"}}`, 200},
		{`{"filter":{"search":"domain:*.例子.test"}}`, 200},
	} {
		w := httptest.NewRecorder()
		b.blockAPI(w, httptest.NewRequest("POST", "/api/blocks/query", bytes.NewBufferString(tc.raw)))
		if w.Code != tc.code {
			t.Fatal(tc.raw, w.Code, w.Body)
		}
		if w.Code == 200 {
			var data struct{ Total int }
			if json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Total != 1 {
				t.Fatal(w.Body)
			}
		}
	}
}

func TestBlockCoveragePairIdentity(t *testing.T) {
	s := model.Default()
	s.Blocks = []model.Block{{ID: "base", Name: "**.example.test."}, {ID: "sub", Name: "*.example.test."}, {ID: "allow", Name: "host.other.test.", Action: "allow"}, {ID: "office", View: "office", Name: "host.other.test."}}
	a := analyzeBlocks(&s, 10)
	if len(a.relations["base"]) != 1 || len(a.relations["sub"]) != 1 || a.coverage["sub"] != "covered" || a.coverage["base"] != "covers" || a.coverage["allow"] != "orphan" {
		t.Fatal(a.relations, a.coverage)
	}
}

func TestBlockPreviewReceiptAndConflict(t *testing.T) {
	b, err := Open(baseConfig(t, "node"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	call := func(path string, input any, code int) map[string]any {
		t.Helper()
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		b.blockAPI(w, httptest.NewRequest("POST", "/api/blocks/"+path, bytes.NewReader(data)))
		if w.Code != code {
			t.Fatalf("%v: %d %s", path, w.Code, w.Body)
		}
		var result map[string]any
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	initial := b.Store.State.Load().Revision
	change := blockCommand{ID: "one", Actor: "alice", Action: "save", Expected: initial, Rule: model.Block{Name: "**.test."}}
	preview := call("preview", change, 200)
	if preview["high_risk"] != true || preview["changed"] != float64(1) {
		t.Fatal(preview)
	}
	change.Token = preview["token"].(string)
	altered := change
	altered.Rule.Name = "**.different.test."
	call("apply", altered, 409)
	if b.Store.State.Load().Revision != initial {
		t.Fatal("预览或不匹配的确认修改了业务状态")
	}
	call("apply", change, 200)
	call("apply", change, 200)
	check := blockQuery{Mode: "result", ID: change.ID, Actor: change.Actor, Fingerprint: preview["fingerprint"].(string)}
	if r := call("query", check, 200); r["committed"] != true {
		t.Fatal(r)
	}
	state := b.Store.State.Load()
	if len(state.Blocks) != 1 || state.Revision != initial+1 || state.Blocks[0].CreatedBy != "alice" {
		t.Fatal("重复提交或创建人错误")
	}
	change.ID = "stale"
	call("preview", change, 409)
}
