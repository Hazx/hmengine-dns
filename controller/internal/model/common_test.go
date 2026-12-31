// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"encoding/json"
	"testing"
)

func TestCommonImportAndOrdinaryImport(t *testing.T) {
	s := Default()
	s.CommonRecords = []CommonRecord{{ID: "one", Type: "A", Value: "192.0.2.10", CreatedBy: "admin"}, {ID: "two", Type: "A", Value: "192.0.2.10", Project: "项目B"}}
	s.Records = []Record{{ID: "a", Name: "one.test.", Type: "A", TTL: 60, CommonRecordID: "one"}, {ID: "b", Name: "one.test.", Type: "A", TTL: 60, Value: "192.0.2.11"}}
	if err := Normalize(&s); err != nil {
		t.Fatal(err)
	}
	before := Hash(s)
	f := CommonImport{Format: "hmengine-dns-common-records/1", CommonRecords: []CommonRecord{{ID: "one", Type: "A", Value: "192.0.2.11", CreatedBy: "fake"}}}
	if _, err := f.Preview(s); err == nil || Hash(s) != before {
		t.Fatal("冲突导入应原子失败")
	}
	f.CommonRecords[0].Value = "192.0.2.12"
	f.CommonRecords = append(f.CommonRecords, CommonRecord{Type: "TXT", Value: "test"})
	p, err := f.Preview(s)
	if err != nil || p.Added != 1 || p.Overwritten != 1 || p.State.CommonRecords[0].CreatedBy != "admin" || p.State.Records[0].Value != "192.0.2.12" || p.State.Records[1].Value != "192.0.2.11" || Hash(s) != before {
		t.Fatal(p, err)
	}
	if _, err = (CommonImport{Format: f.Format, CommonRecords: append(f.CommonRecords, f.CommonRecords[0])}).Preview(s); err == nil {
		t.Fatal("重复 ID")
	}
	imp := RecordImport{Format: "hmengine-dns-records/2", Records: []Record{{ID: "a", Name: "one.test.", Type: "A", Value: "192.0.2.10", TTL: 60, CommonRecordID: "two"}, {ID: "c", Type: "A", Name: "new.test.", Value: "192.0.2.10", TTL: 60, CommonRecordID: "one"}}}
	r, err := imp.Preview(s)
	if err != nil || r.State.Records[0].CommonRecordID != "one" || r.State.Records[2].CommonRecordID != "" {
		t.Fatal(r, err)
	}
	raw, _ := json.Marshal(Backup{Format: "hmengine-dns/1", State: s, SHA256: Hash(s)})
	var restored Backup
	if json.Unmarshal(raw, &restored) != nil || restored.Validate() != nil || Hash(restored.State) != before {
		t.Fatal("备份关联信息丢失")
	}
}

func TestCommonTypesAndConflicts(t *testing.T) {
	for typ, value := range map[string]string{"A": "192.0.2.1", "AAAA": "2001:db8::1", "CNAME": "one.example.", "NS": "ns.example.", "PTR": "host.example.", "MX": "10 mail.example.", "SRV": "10 1 443 server.example.", "TXT": "\"text\"", "SOA": "ns.example. admin.example. 10 20 30 40 50"} {
		s := Default()
		s.CommonRecords = []CommonRecord{{ID: "c", Type: typ, Value: value}}
		s.Records = []Record{{ID: "r", Type: typ, Name: "owner.test.", CommonRecordID: "c", TTL: 30}}
		if err := Normalize(&s); err != nil || s.Records[0].Value != value {
			t.Fatal(typ, err)
		}
		if typ == "CNAME" {
			s.Records = append(s.Records, Record{ID: "other", Name: "owner.test.", Type: "A", Value: "192.0.2.1"})
			if Normalize(&s) == nil {
				t.Fatal("CNAME 冲突")
			}
		}
		if typ == "AAAA" {
			s.Records = append(s.Records, Record{ID: "other", Name: "owner.test.", Type: typ, TTL: 30, Value: "2001:db8:0::1"})
			if Normalize(&s) == nil {
				t.Fatal("AAAA 等价值冲突")
			}
		}
	}
	for _, v := range []string{"", "not-an-ip", "192.0.2.1\nexample.com."} {
		s := Default()
		s.CommonRecords = []CommonRecord{{ID: "id", Type: "A", Value: v}}
		if Normalize(&s) == nil {
			t.Fatal(v)
		}
	}
}
