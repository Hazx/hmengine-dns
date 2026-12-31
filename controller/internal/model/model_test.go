// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import "testing"

func TestRecordValidation(t *testing.T) {
	cases := []struct {
		name    string
		records []Record
		bad     bool
	}{{"valid", []Record{{ID: "1", Name: "App.Example", Type: "a", Value: "10.0.0.1", TTL: 300}}, false}, {"duplicate ID", []Record{{ID: "1", Name: "a.example", Type: "A", Value: "10.0.0.1"}, {ID: "1", Name: "b.example", Type: "A", Value: "10.0.0.2"}}, true}, {"cname conflict", []Record{{ID: "1", Name: "a.example", Type: "CNAME", Value: "b.example."}, {ID: "2", Name: "a.example", Type: "A", Value: "10.0.0.1"}}, true}, {"bad address", []Record{{ID: "1", Name: "a.example", Type: "A", Value: "not-an-ip"}}, true}, {"rrset TTL", []Record{{ID: "1", Name: "a.example", Type: "A", Value: "10.0.0.1", TTL: 10}, {ID: "2", Name: "a.example", Type: "A", Value: "10.0.0.2", TTL: 20}}, true}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := Default()
			s.Records = tc.records
			e := Normalize(&s)
			if (e != nil) != tc.bad {
				t.Fatalf("Normalize=%v", e)
			}
			if e == nil && s.Records[0].Name != "app.example." {
				t.Fatal(s.Records[0])
			}
		})
	}
}
func TestMetadataDoesNotChangeDNSHash(t *testing.T) {
	a := Default()
	b := Default()
	b.Domains = []Domain{{Name: "a.example.", Remark: "应用说明", Tags: map[string]string{"管理员": "张三"}}}
	if DNSHash(a) != DNSHash(b) {
		t.Fatal("备注影响解析版本")
	}
	changes := Diff(a, b)
	if len(changes) != 1 || changes[0].Kind != "domain" {
		t.Fatal(changes)
	}
}

func TestOrderedRuleDiffIncludesEarlierDuplicateScope(t *testing.T) {
	a := Default()
	a.Policies = []Policy{{Suffix: "example.", Action: "allow"}, {Suffix: "example.", Action: "refuse"}}
	b := Default()
	b.Policies = []Policy{{Suffix: "example.", Action: "nxdomain"}, {Suffix: "example.", Action: "refuse"}}
	changes := Diff(a, b)
	if len(changes) != 1 || changes[0].Kind != "policy" {
		t.Fatal("优先级靠前的同范围规则变更从审计差异中丢失", changes)
	}
}
