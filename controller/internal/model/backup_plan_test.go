// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"testing"
	"time"
)

func TestBackupSelectionAndCompatibility(t *testing.T) {
	old := Default()
	old.Revision = 6
	old.Records = []Record{{ID: "a", Type: "A", Name: "one.test.", TTL: 60, Value: "192.0.2.1"}, {ID: "b", Type: "A", Name: "two.test.", TTL: 60, Value: "192.0.2.2"}}
	if e := Normalize(&old); e != nil {
		t.Fatal(e)
	}
	next := Default()
	next.Records = []Record{{ID: "a", Type: "A", Name: "renamed.test.", TTL: 60, Value: "192.0.2.9"}, {ID: "c", Type: "A", Name: "third.test.", TTL: 60, Value: "192.0.2.3"}}
	if e := Normalize(&next); e != nil {
		t.Fatal(e)
	}
	b := Backup{State: next}
	b.Seal(BackupMeta{Group: "x", Kind: "manual", Created: 1})
	input := RecoveryInput{Backup: b, Scope: RecoveryScope{Mode: "merge", Keys: []string{"records/a"}}}
	now := time.Now().Unix()
	v, d, e := RecoveryPlan(old, input, "x", now)
	if e != nil || len(v.Records) != 2 || v.Records[1] != old.Records[1] || v.Records[0].Name != "renamed.test." || len(d.Changes) != 1 || d.Counts["edit"] != 1 {
		t.Fatal(v, d, e)
	}
	if _, _, e = RecoveryPlan(old, input, "other", now); e == nil {
		t.Fatal("跨组标识冲突被忽略")
	}
	input.Scope = RecoveryScope{Mode: "replace", Modules: []string{"records"}}
	v, d, e = RecoveryPlan(old, input, "x", now)
	if e != nil || len(v.Records) != 2 || d.Counts["delete"] != 1 || d.Counts["create"] != 1 || d.Counts["edit"] != 1 {
		t.Fatal(v, d, e)
	}
	input.Scope = RecoveryScope{Mode: "full"}
	input.Backup = Backup{Format: "hmengine-dns/1", State: next, SHA256: Hash(next)}
	_, d, e = RecoveryPlan(old, input, "x", now)
	if e != nil || !d.Cross || d.Risk != "high" {
		t.Fatal(d, e)
	}
	b.Meta.Group = "forged"
	if b.Validate() == nil {
		t.Fatal("来源信息未经校验")
	}
	identical := old
	identical.Revision++
	identical.DNSRevision++
	if len(CompareBackups(old, identical).Changes) != 0 {
		t.Fatal("仅版本变化")
	}
}
func TestBackupDependenciesAndOrder(t *testing.T) {
	old := Default()
	old.Records = []Record{{ID: "r", Name: "app.test.", Type: "A", Value: "192.0.2.1", TTL: 60, CommonRecordID: "c"}}
	old.CommonRecords = []CommonRecord{{ID: "c", Type: "A", Value: "192.0.2.1"}}
	src := Default()
	src.Records = []Record{{ID: "r", Name: "app.test.", Type: "A", Value: "192.0.2.2", TTL: 60, CommonRecordID: "c"}}
	src.CommonRecords = []CommonRecord{{ID: "c", Type: "A", Value: "192.0.2.2"}}
	b := Backup{State: src}
	b.Seal(BackupMeta{Group: "x", Created: 1, Kind: "auto"})
	input := RecoveryInput{Backup: b, Scope: RecoveryScope{Mode: "merge", Modules: []string{"common"}}}
	if _, _, e := RecoveryPlan(old, input, "x", 1); e == nil {
		t.Fatal("隐式修改了未选中的域名")
	}
	input.Scope.Modules = []string{"records"}
	if _, _, e := RecoveryPlan(old, input, "x", 1); e == nil {
		t.Fatal("隐式选择了不同的关联值")
	}
	input.Scope.Modules = []string{"records", "common"}
	v, _, e := RecoveryPlan(old, input, "x", 1)
	if e != nil || v.Records[0].Value != "192.0.2.2" {
		t.Fatal(v, e)
	}
	views := []View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}, {Name: "vpn", CIDRs: []string{"192.0.2.0/28"}}}
	old.Views = views
	v = old
	v.Views = []View{views[1], views[0]}
	if d := CompareBackups(old, v); len(d.Changes) != 2 || !d.DNS {
		t.Fatal(d)
	}
}
