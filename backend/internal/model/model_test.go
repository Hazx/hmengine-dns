// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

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

func TestLegacyBackupChecksumAndRemarkMigration(t *testing.T) {
	const legacy = `{"revision":7,"dns_revision":3,"records":[{"id":"a","name":"app.example.","type":"A","value":"192.0.2.10","ttl":60}],"domains":[{"name":"app.example.","remark":"普通备注","tags":{"管理员":"旧负责人"}}],"tag_types":["管理员"],"zones":null,"views":null,"groups":[{"name":"default","servers":["udp://223.5.5.5:53"]}],"forwards":null,"policies":null,"allowed_cidrs":null}`
	var state State
	if err := json.Unmarshal([]byte(legacy), &state); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(legacy))
	backup := Backup{Format: "hmengine-dns/1", State: state, SHA256: hex.EncodeToString(sum[:])}
	if err := backup.Validate(); err != nil {
		t.Fatal(err)
	}
	record := backup.State.Records[0]
	if record.Remark != "普通备注" || record.Owner != "" || record.CreatedBy != "" ||
		len(backup.State.Domains) != 0 || len(backup.State.TagTypes) != 0 {
		t.Fatalf("旧备份的普通备注或分类迁移有误：%+v", backup.State)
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

func TestImportConflictPositions(t *testing.T) {
	first := Record{Name: "app.example", Type: "A", Value: "192.0.2.1", TTL: 60}
	other := Record{Name: "other.example", Type: "A", Value: "192.0.2.1", TTL: 60}
	for _, last := range []Record{
		first,
		{Name: "App.EXAMPLE.", Type: "A", Value: "192.0.2.2", TTL: 120},
		{Name: "app.example", Type: "CNAME", Value: "other.example.", TTL: 60},
	} {
		f := RecordImport{Format: "hmengine-dns-records/2", Records: []Record{first, other, last}}
		if _, err := f.Preview(State{}, "example"); err == nil || !strings.Contains(err.Error(), "第 3 条与第 1 条") {
			t.Fatalf("冲突位置错误 %v", err)
		}
	}
	c := CommonImport{Format: "hmengine-dns-common-records/1", CommonRecords: []CommonRecord{{ID: "a"}, {}, {ID: "a"}}}
	if err := c.Merge(&State{}, "example"); err == nil || !strings.Contains(err.Error(), "第 3 条与第 1 条") {
		t.Fatalf("常用记录位置错误 %v", err)
	}
}
