package model

import (
	"strings"
	"testing"
)

func TestRecordImportMergesByCanonicalRecord(t *testing.T) {
	current := Default()
	current.Revision = 23
	current.Views = []View{{Name: "office", CIDRs: []string{"10.0.0.0/8"}}}
	current.Records = []Record{
		{ID: "address", Name: "app.example.", Type: "A", Value: "192.0.2.1", TTL: 60},
		{ID: "second", Name: "app.example.", Type: "A", Value: "192.0.2.2", TTL: 60},
		{ID: "ipv6", Name: "app.example.", Type: "AAAA", Value: "2001:db8::1", TTL: 60},
		{ID: "office", Name: "app.example.", Type: "A", Value: "192.0.2.1", TTL: 40, View: "office"},
		{ID: "old-address", Name: "switch.example.", Type: "A", Value: "192.0.2.2", TTL: 30},
		{ID: "switch-office", Name: "switch.example.", Type: "A", Value: "192.0.2.3", TTL: 30, View: "office"},
		{ID: "text", Name: "text.example.", Type: "TXT", Value: `"Case"`, TTL: 60},
	}
	current.Domains = []Domain{{Name: "app.example.", Remark: "旧备注", Tags: map[string]string{"管理员": "甲", "所属应用": "办公"}}}
	prior := Hash(current)
	remark := "新备注"
	file := RecordImport{
		Format: "hmengine-dns-records/1",
		Records: []Record{
			{ID: "from-export", Name: "APP.example", Type: "a", Value: "192.0.2.1", TTL: 180, ForceResolve: true},
			{ID: "office", Name: "app.example.", Type: "A", Value: "192.0.2.3", TTL: 180},
			{ID: "another-v6", Name: "APP.example.", Type: "AAAA", Value: "2001:0DB8:0:0:0:0:0:1", TTL: 240},
			{ID: "alias", Name: "switch.example.", Type: "CNAME", Value: "app.example.", TTL: 30},
			{ID: "new-text", Name: "text.example.", Type: "TXT", Value: `"case"`, TTL: 60},
		},
		Domains:  []ImportDomain{{Name: "APP.example", Remark: &remark, Tags: map[string]string{"管理员": "乙", "维护组": "基础设施"}}},
		TagTypes: []string{"维护组"},
	}
	preview, err := file.Preview(current)
	if err != nil {
		t.Fatal(err)
	}
	if !preview.Changed || preview.Added != 3 || preview.Overwritten != 2 || preview.Disabled != 1 || len(preview.TTLChanges) != 2 {
		t.Fatalf("导入预览不符合预期：%+v", preview)
	}
	if preview.State.Revision != current.Revision || len(preview.State.Records) != len(current.Records)+3 || Hash(current) != prior {
		t.Fatal("记录存在丢失，或预览修改了原配置")
	}
	r := preview.State.Records
	if r[0].ID != "address" || !r[0].ForceResolve || r[1].TTL != 180 || r[2].ID != "ipv6" || r[2].TTL != 240 {
		t.Fatalf("相同记录的覆盖或 TTL 合并错误：%+v", r)
	}
	if r[3].TTL != 40 || r[3].Disabled || !r[4].Disabled || r[5].Disabled || r[7].ID == "office" {
		t.Fatalf("跨视图、CNAME 或 ID 冲突处理错误：%+v", r)
	}
	domain := preview.State.Domains[0]
	if domain.Remark != remark || domain.Tags["管理员"] != "乙" || domain.Tags["所属应用"] != "办公" || domain.Tags["维护组"] != "基础设施" {
		t.Fatalf("备注分类未按键合并：%+v", domain)
	}
	again, err := file.Preview(preview.State)
	if err != nil || again.Changed || again.Added != 0 || again.Overwritten != 0 || again.Disabled != 0 {
		t.Fatalf("重复导入发生了额外变化：%+v %v", again, err)
	}
}

func TestRecordImportKeepsConflictingAliasesAndRejectsConflictingFile(t *testing.T) {
	current := Default()
	current.Records = []Record{
		{ID: "old", Name: "alias.example.", Type: "CNAME", Value: "old.example.", TTL: 60},
		{ID: "old-2", Name: "switch.example.", Type: "CNAME", Value: "old.example.", TTL: 60},
	}
	alias := Record{ID: "new", Name: "alias.example.", Type: "CNAME", Value: "New.Example.", TTL: 60}
	address := Record{ID: "address", Name: "switch.example.", Type: "A", Value: "192.0.2.10", TTL: 60}
	file := RecordImport{Format: "hmengine-dns-records/1", Records: []Record{alias, address}}
	preview, err := file.Preview(current)
	if err != nil || preview.Disabled != 2 || preview.Added != 2 || !preview.State.Records[0].Disabled || !preview.State.Records[1].Disabled {
		t.Fatalf("导入互斥记录未保留旧记录：%+v %v", preview, err)
	}
	alias.Name, alias.Value, alias.ID = "ALIAS.EXAMPLE", "new.example.", "other"
	file.Records = []Record{alias}
	again, err := file.Preview(preview.State)
	if err != nil || again.Changed {
		t.Fatalf("等价的 CNAME 目标未匹配：%+v %v", again, err)
	}
	for _, tc := range []struct {
		left, right Record
		want        string
	}{
		{alias, Record{ID: "x", Name: alias.Name, Type: "A", Value: "192.0.2.1"}, "CNAME 冲突"},
		{alias, Record{ID: "x", Name: alias.Name, Type: "CNAME", Value: "another.example."}, "CNAME 冲突"},
		{address, Record{ID: "x", Name: address.Name, Type: "A", Value: "192.0.2.3", TTL: 90}, "TTL 不一致"},
		{address, Record{ID: "x", Name: address.Name, Type: "A", Value: address.Value, TTL: 60}, "重复的启用记录"},
	} {
		file.Records = []Record{tc.left, tc.right}
		if _, err := file.Preview(current); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("应拒绝文件内冲突 %q，实际错误为 %v", tc.want, err)
		}
	}
}
