// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"slices"
	"strings"
	"testing"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/resolver"
)

func TestCommonSubnetReplacement(t *testing.T) {
	for _, tc := range []struct{ kind, source, target, value, want string }{
		{"A", "192.0.2.0/24", "198.51.100.0/24", "192.0.2.37", "198.51.100.37"},
		{"A", "192.0.2.128/26", "198.51.100.64/26", "192.0.2.147", "198.51.100.83"},
		{"A", "192.0.2.2/32", "203.0.113.8/32", "192.0.2.2", "203.0.113.8"},
		{"AAAA", "2001:db8:1::/64", "2001:db8:2::/64", "2001:db8:1::11", "2001:db8:2::11"},
		{"AAAA", "2001:db8::/65", "2001:db8:1:0:8000::/65", "2001:db8::face", "2001:db8:1:0:8000::face"},
	} {
		replace, err := commonReplacement(commonRequest{Type: tc.kind, From: tc.source, To: tc.target, Subnet: true})
		if err != nil {
			t.Fatal(err)
		}
		if out, ok := replace(tc.value); !ok || out != tc.want {
			t.Fatal(tc, out, ok)
		}
		if _, ok := replace(tc.want); ok {
			t.Fatal("越过原网段")
		}
	}
	fixture := commonPlanFixture(t)
	before := model.Hash(fixture)
	for _, q := range []commonRequest{
		{Type: "A", From: "192.0.2.0/24", To: "198.51.100.0/23", Subnet: true},
		{Type: "A", From: "192.0.2.0/24", To: "2001:db8::/24", Subnet: true},
		{Type: "A", From: "192.0.2.7/24", To: "198.51.100.0/24", Subnet: true},
		{Type: "AAAA", From: "192.0.2.0/24", To: "198.51.100.0/24", Subnet: true},
		{Type: "CNAME", From: "192.0.2.0/24", To: "198.51.100.0/24", Subnet: true},
		{Type: "A", From: "192.0.2.1", To: "192.0.2.10", IDs: []string{"a"}},
	} {
		q.Action = "replace"
		q.All = true
		if _, _, err := commonPlan(fixture, q, 100); err == nil || model.Hash(fixture) != before {
			t.Fatal(q, err)
		}
	}
	q := commonRequest{Action: "replace", Type: "A", From: "192.0.2.0/24", To: "198.51.100.0/24", Subnet: true, IDs: []string{"a"}}
	next, p := previewCommon(t, fixture, q)
	if !p.Hold || p.Changed != 1 || p.Immediate != 1 || p.Delayed != 2 || p.LinkedOnly != 0 || next.CommonRecords[1] != fixture.CommonRecords[1] || next.Records[1].Value != "198.51.100.1" {
		t.Fatal(p)
	}
	q.IDs = nil
	q.All = true
	next, p = previewCommon(t, fixture, q)
	if p.Changed != 3 || p.Affected != 4 || p.Immediate != 2 || p.Delayed != 2 || next.CommonRecords[2].Value != "198.51.100.3" {
		t.Fatal(p)
	}
	q = commonRequest{Action: "replace", Type: "AAAA", From: "2001:db8::1", To: "2001:db8::3", All: true}
	next, p = previewCommon(t, fixture, q)
	if p.Changed != 2 || !next.CommonRecords[4].Disabled || next.Records[5].Value != "2001:db8::3" {
		t.Fatal(p)
	}
}

func TestLibraryExpiredConflictSet(t *testing.T) {
	s := commonPlanFixture(t)
	s.Records = append(s.Records,
		model.Record{ID: "e1", Name: "one.test.", Type: "A", View: "office", Value: "192.0.2.20", TTL: 60, ExpiresAt: 90},
		model.Record{ID: "e2", Name: "four.test.", Type: "A", Value: "192.0.2.20", TTL: 120, ExpiresAt: 80},
		model.Record{ID: "e3", Name: "four.test.", Type: "A", Value: "192.0.2.21", TTL: 120, ExpiresAt: 80},
		model.Record{ID: "v", Name: "one.test.", Type: "A", Value: "192.0.2.20", TTL: 60},
	)
	a, b := s.CommonRecords[0], s.CommonRecords[1]
	a.Value = "192.0.2.20"
	b.Value = a.Value
	file := model.CommonImport{Format: "hmengine-dns-common-records/1", CommonRecords: []model.CommonRecord{a, b}}
	q := commonRequest{ID: "import", Actor: "admin", Action: "import", Import: &file}
	raw := model.Hash(s)
	candidate, p, err := commonPlan(s, q, 100)
	if err != nil || !p.Blocked || p.Token != "" || len(p.ExpiredConflicts) != 2 || len(p.Conflicts) != 0 || model.Hash(candidate) != raw {
		t.Fatal(err, p)
	}
	for _, ids := range [][]string{{"e1"}, {"e1", "e3"}, {"e1", "e2", "e1"}} {
		q.DisableExpired = ids
		if _, _, err := commonPlan(s, q, 100); err == nil || model.Hash(s) != raw {
			t.Fatal(ids)
		}
	}
	q.DisableExpired = []string{"e2", "e1"}
	next, p := previewCommon(t, s, q)
	if !next.Records[6].Disabled || !next.Records[7].Disabled || next.Records[8].Disabled || next.Records[9].Disabled || next.Records[0].Value != a.Value || len(p.DisabledExpired) != 2 || !p.Hold {
		t.Fatal(next.Records, p)
	}
	s.Records[6].ExpiresAt = 0
	candidate, p, err = commonPlan(s, q, 100)
	if err == nil || !p.Blocked || len(p.Conflicts) != 2 || len(p.ExpiredConflicts) != 1 || p.Token != "" || model.Hash(candidate) != model.Hash(s) {
		t.Fatal(err, p)
	}
}

func TestLibraryRelationshipsAndScope(t *testing.T) {
	s := commonPlanFixture(t)
	s.Records = append(s.Records,
		model.Record{ID: "alias", Name: "alias.test.", Type: "CNAME", Value: "one.test.", View: "office", TTL: 60, Project: "应用"},
		model.Record{ID: "mx", Name: "mx.test.", Type: "MX", Value: "1 alias.test.", View: "office", TTL: 60},
		model.Record{ID: "srv", Name: "_db._tcp.test.", Type: "SRV", Value: "1 1 443 one.test.", View: "office", TTL: 60},
		model.Record{ID: "hidden", Name: "other.test.", Type: "CNAME", Value: "one.test.", TTL: 60},
		model.Record{ID: "shadow", Name: "other.test.", Type: "A", View: "office", Value: "192.0.2.33", TTL: 60},
		model.Record{ID: "old", Name: "old.test.", Type: "CNAME", Value: "one.test.", View: "office", TTL: 60, ExpiresAt: 80},
		model.Record{ID: "masked", Name: "blocked.test.", Type: "CNAME", Value: "one.test.", View: "office", TTL: 60},
	)
	s.Blocks = []model.Block{{ID: "d", Name: "blocked.test."}}
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	g := resolver.CommonRelations(s, "a", 100)
	if len(g.Direct) != 3 || len(g.Indirect) != 3 || !g.Direct[0].Force || g.Direct[2].State != "已到期" {
		t.Fatal(g)
	}
	if !slices.ContainsFunc(g.Indirect, func(i resolver.LibraryDependency) bool { return i.ID == "mx" && i.Depth == 2 }) {
		t.Fatal(g)
	}
	edit := s.CommonRecords[0]
	edit.Value = "192.0.2.12"
	_, p := previewCommon(t, s, commonRequest{Action: "edit", Record: edit})
	if p.Immediate != 1 || p.Delayed != 2 || len(p.Indirect) != 3 || p.Rows[0].ID != "r1" {
		t.Fatal(p)
	}
	next, p := previewCommon(t, s, commonRequest{Action: "relink", Source: "other", Target: "v6", IDs: []string{"r6"}})
	if p.LinkedOnly != 1 || p.Immediate != 0 || len(p.Indirect) != 0 || model.DNSChanged(s, next, true) {
		t.Fatal(p)
	}
	_, p = previewCommon(t, s, commonRequest{Action: "unlink", Source: "a", IDs: []string{"r1"}})
	if p.LinkedOnly != 1 || p.Immediate != 0 || len(p.Indirect) != 0 {
		t.Fatal(p)
	}
}

func TestLibraryImportIncludesUnchangedAndMetadata(t *testing.T) {
	s := commonPlanFixture(t)
	items := slices.Clone(s.CommonRecords[:2])
	file := model.CommonImport{Format: "hmengine-dns-common-records/1", CommonRecords: items}
	q := commonRequest{Action: "import", ID: "import", Import: &file}
	_, p, err := commonPlan(s, q, 100)
	if err != nil || p.Changed != 0 || p.Token != "" || len(p.Items) != 2 {
		t.Fatal(p, err)
	}
	items[1].Remark = "设备迁移"
	_, p = previewCommon(t, s, q)
	if p.Changed != 1 || p.Affected != 0 || len(p.Items) != 2 || !strings.Contains(p.Items[1].After.Remark, "设备") {
		t.Fatal(p)
	}
}

func TestCommonMultipleAliasLoops(t *testing.T) {
	s := model.Default()
	s.CommonRecords = []model.CommonRecord{
		{ID: "a", Type: "CNAME", Value: "target.test."},
		{ID: "b", Type: "CNAME", Value: "target.test."},
	}
	s.Records = []model.Record{
		{ID: "a1", Name: "aa.test.", Type: "CNAME", CommonRecordID: "a"},
		{ID: "b1", Name: "bb.test.", Type: "CNAME", CommonRecordID: "b"},
		{ID: "a2", Name: "outer.test.", Type: "CNAME", Value: "aa.test."},
	}
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	rows := slices.Clone(s.CommonRecords)
	rows[0].Value = "aa.test."
	rows[1].Value = "bb.test."
	q := commonRequest{Action: "import", ID: "loops", Import: &model.CommonImport{Format: "hmengine-dns-common-records/1", CommonRecords: rows}}
	next, p, err := commonPlan(s, q, 100)
	if err == nil || !p.Blocked || len(p.Conflicts) != 2 || p.Token != "" || p.Changed != 0 || model.Hash(s) != model.Hash(next) {
		t.Fatal(err, p)
	}
}

func TestLibraryAliasTargetTrace(t *testing.T) {
	s := model.Default()
	s.CommonRecords = []model.CommonRecord{{ID: "link", Type: "CNAME", Value: "next.test."}}
	s.Records = []model.Record{
		{ID: "1", Name: "a.test.", Type: "CNAME", CommonRecordID: "link", TTL: 300},
		{ID: "2", Name: "b.test.", Type: "CNAME", CommonRecordID: "link", TTL: 300},
		{ID: "3", Name: "next.test.", Type: "CNAME", Value: "end.test.", TTL: 300},
		{ID: "4", Name: "end.test.", Type: "AAAA", Value: "2001:db8::80", TTL: 300},
	}
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	g := resolver.CommonRelations(s, "link", 100)
	if len(g.Direct) != 2 || g.Direct[0].Result != g.Direct[1].Result || !strings.Contains(g.Direct[0].Result, "next.test. → end.test.") {
		t.Fatal(g)
	}
}
