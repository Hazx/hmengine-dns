// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"slices"
	"strings"
	"testing"

	"hmengine-dns/backend/internal/model"
)

func insightFixture() model.State {
	s := model.Default()
	s.Views = []model.View{{Name: "访客", CIDRs: []string{"192.0.2.0/24"}}, {Name: "办公", CIDRs: []string{"198.51.100.0/24"}}}
	s.CommonRecords = []model.CommonRecord{{ID: "app", Name: "应用主机", Type: "A", Value: "192.0.2.11"}}
	s.Records = []model.Record{
		{ID: "app", Name: "service.example.", Type: "A", CommonRecordID: "app", Value: "192.0.2.11", ForceResolve: true},
		{ID: "other", Name: "service.example.", Type: "A", View: "访客", Value: "192.0.2.12"},
		{ID: "wild", Name: "*.example.", Type: "A", Value: "192.0.2.10"},
		{ID: "api", Name: "api.example.", Type: "CNAME", Value: "service.example."},
		{ID: "www", Name: "www.example.", Type: "CNAME", Value: "api.example."},
		{ID: "mx", Name: "mail.example.", Type: "MX", Value: "10 SERVICE.example."},
		{ID: "srv", Name: "_db._tcp.example.", Type: "SRV", Value: "10 10 443 service.example.", View: "办公"},
		{ID: "guest", Name: "guest.example.", Type: "CNAME", Value: "service.example.", View: "访客"},
		{ID: "off", Name: "off.example.", Type: "MX", Value: "10 service.example.", Disabled: true},
		{ID: "past", Name: "old.example.", Type: "CNAME", Value: "service.example.", ExpiresAt: 100},
	}
	return s
}

func TestRecordRelationsInViews(t *testing.T) {
	s := insightFixture()
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	original := model.Hash(s)
	res := RecordRelations(s, s.Records[0], 100)
	if res.Common != "应用主机" || !res.Force || len(res.SameName) != 1 ||
		!strings.Contains(res.Wildcard, "*.example.") || res.SameName[0].View != "访客" {
		t.Fatal(res)
	}
	var references []string
	for _, ref := range res.References {
		references = append(references, ref.Name)
	}
	slices.Sort(references)
	if !slices.Equal(references, []string{"_db._tcp.example.", "api.example.", "mail.example.", "www.example."}) {
		t.Fatal(res.References)
	}
	chain := RecordRelations(s, s.Records[4], 100)
	if len(chain.Chain) != 2 || chain.Chain[0].Name != "api.example." || chain.Chain[1].Value != "192.0.2.11" {
		t.Fatal(chain)
	}
	public := RecordRelations(s, s.Records[7], 100)
	if len(public.Chain) != 1 || public.Chain[0].Value != "192.0.2.12" {
		t.Fatal(public)
	}
	if model.Hash(s) != original {
		t.Fatal("关系查询修改了内存业务快照")
	}
	s.Blocks = []model.Block{{ID: "b", Name: "service.example."}}
	restricted := RecordRelations(s, s.Records[4], 100)
	if len(restricted.Chain) != 1 || !strings.Contains(restricted.Result, "屏蔽规则 service.example.") {
		t.Fatal(restricted)
	}
}

func TestRecordImpacts(t *testing.T) {
	s := insightFixture()
	without := func(i int) model.State {
		next := s
		next.Records = slices.Delete(slices.Clone(s.Records), i, i+1)
		return next
	}
	warn := func(i int) string { return strings.Join(RecordImpacts(s, without(i), 100), " ") }
	for _, word := range []string{"通配记录 *.example.", "强制解析", "api.example. CNAME", "mail.example. MX", "_db._tcp.example. SRV"} {
		if !strings.Contains(warn(0), word) {
			t.Fatal(word, warn(0))
		}
	}
	if !strings.Contains(warn(1), "默认视图") {
		t.Fatal(warn(1))
	}
	if warn(8) != "" || warn(9) != "" {
		t.Fatal("停用和已到期记录不应引发删除警告")
	}
	s.Records = slices.Delete(s.Records, 2, 3)
	if !strings.Contains(warn(0), "上游 DNS") {
		t.Fatal(warn(0))
	}
	s.Zones = []model.Zone{{Name: "example."}}
	if !strings.Contains(warn(0), "权威区域") || strings.Contains(warn(0), "上游") {
		t.Fatal(warn(0))
	}
	s.Zones = nil
	s.Records = append(s.Records, model.Record{ID: "extra", Name: s.Records[0].Name, Type: "A", Value: "192.0.2.250"})
	if !strings.Contains(warn(0), "强制解析") || strings.Contains(warn(0), "最后一条") {
		t.Fatal(warn(0))
	}
	s.Records[0].ForceResolve = false
	if warn(0) != "" {
		t.Fatal("仍有同类型地址", warn(0))
	}
	s.Records = s.Records[:1]
	s.Blocks = []model.Block{{Name: "service.example."}}
	if warn(0) != "" {
		t.Fatal("被屏蔽记录不应触发上游回退提示", warn(0))
	}
}

func TestWildcardImpactUsesNearestParent(t *testing.T) {
	s := insightFixture()
	s.Records = append(s.Records,
		model.Record{ID: "use", Name: "live.example.", Type: "CNAME", Value: "new.example."},
		model.Record{ID: "not", Name: "other.example.", Type: "CNAME", Value: "db.api.example."})
	wildcard := RecordRelations(s, s.Records[2], 100)
	if len(wildcard.References) != 1 || wildcard.References[0].Name != "live.example." {
		t.Fatal(wildcard)
	}
	next := s
	next.Records = slices.Clone(s.Records)
	next.Records[2].Disabled = true
	warn := strings.Join(RecordImpacts(s, next, 100), " ")
	if !strings.Contains(warn, "live.example.") || strings.Contains(warn, "other.example.") {
		t.Fatal(warn)
	}
}

func TestRecordRelationInheritanceAndRestrictions(t *testing.T) {
	s := insightFixture()
	s.Records = append(s.Records, model.Record{ID: "front", Name: "front.test.", Type: "CNAME", View: "访客", Value: "api.example."})
	defaultView := RecordRelations(s, s.Records[0], 100)
	guestView := RecordRelations(s, s.Records[1], 100)
	has := func(rows []RelationRow, name string) bool {
		return slices.ContainsFunc(rows, func(row RelationRow) bool { return row.Name == name })
	}
	if has(defaultView.References, "front.test.") || !has(guestView.References, "front.test.") || has(guestView.References, "_db._tcp.example.") {
		t.Fatal(defaultView.References, guestView.References)
	}
	// 来宾视图的策略仅限制直接查询，默认视图仍能使用本地地址。
	s.Policies = []model.Policy{{View: "访客", Suffix: "front.test.", Action: "refuse"}}
	r := RecordRelations(s, s.Records[len(s.Records)-1], 100)
	if len(r.Chain) > 0 || !strings.Contains(r.Rule, "拒绝") {
		t.Fatal(r)
	}
	s.Policies = nil
	s.Forwards = []model.Forward{{Suffix: "example.", Group: "corp"}}
	s.Records = []model.Record{s.Records[3]}
	if !strings.Contains(RecordRelations(s, s.Records[0], 100).Result, "corp") {
		t.Fatal("应展示条件转发目标")
	}
}
