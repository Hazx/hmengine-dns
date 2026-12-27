// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
)

func TestAtomicMutationAuditAndRecovery(t *testing.T) {
	dir := t.TempDir()
	s, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	state := *s.State.Load()
	state.Domains = []model.Domain{{Name: "app.example.", Remark: "测试", Tags: map[string]string{"管理员": "张三"}}}
	c := Command{ID: "op-1", Actor: "admin", Time: time.Now().Unix(), State: state}
	res := s.ApplyCommand(c)
	if res.Error != "" || res.Revision != 1 {
		t.Fatal(res)
	}
	if s.State.Load().DNSRevision != 0 {
		t.Fatal("备注改变 DNS 版本")
	}
	again := s.ApplyCommand(c)
	if again != res {
		t.Fatalf("重复请求结果不一致: %+v", again)
	}
	conflict := c
	conflict.ID = "op-2"
	if s.ApplyCommand(conflict).Error == "" {
		t.Fatal("未拒绝过期版本")
	}
	var count int
	s.DB.QueryRow("SELECT count(*) FROM outbox").Scan(&count)
	if count != 1 {
		t.Fatal(count)
	}
	s.Close()
	s, e = Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Drain(); e != nil {
		t.Fatal(e)
	}
	if e = s.Drain(); e != nil {
		t.Fatal(e)
	}
	events, e := s.Events(100, 0)
	if e != nil || len(events) != 1 || events[0].Actor != "admin" {
		t.Fatalf("%v %#v", e, events)
	}
	s.DB.QueryRow("SELECT count(*) FROM outbox").Scan(&count)
	if count != 0 {
		t.Fatal("未确认已转存事件")
	}
}

func TestRecordMetadataMigrationAndHistory(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	legacy := model.Default()
	legacy.Revision, legacy.DNSRevision = 2, 1
	legacy.Records = []model.Record{
		{ID: "a", Name: "app.example.", Type: "A", Value: "192.0.2.1", TTL: 60},
		{ID: "aaaa", Name: "app.example.", Type: "AAAA", Value: "2001:db8::1", TTL: 60},
	}
	legacy.Domains = []model.Domain{
		{Name: "app.example.", Remark: "普通备注", Tags: map[string]string{"管理员": "旧值"}},
		{Name: "orphan.example.", Remark: "孤立备注", Tags: map[string]string{"管理员": "旧值"}},
	}
	legacy.TagTypes = []string{"管理员"}
	raw, _ := json.Marshal(legacy)
	if _, err = s.DB.Exec("UPDATE state SET data=? WHERE id=1", raw); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	current := s.State.Load()
	if current.Revision != 2 || current.DNSRevision != 1 || model.DNSHash(*current) != model.DNSHash(legacy) {
		t.Fatal("备注迁移改变了业务或解析版本")
	}
	if len(current.TagTypes) != 0 || len(current.Domains) != 1 || current.Domains[0].Remark != "孤立备注" || len(current.Domains[0].Tags) != 0 {
		t.Fatal("分类数据仍在，或孤立备注未保留")
	}
	for _, r := range current.Records {
		if r.Remark != "普通备注" || r.Owner != "" || r.CreatedBy != "" || r.CreatedAt != 0 {
			t.Fatalf("迁移的记录不正确：%+v", r)
		}
	}
	if err = s.DB.QueryRow("SELECT data FROM state WHERE id=1").Scan(&raw); err != nil || strings.Contains(string(raw), "旧值") {
		t.Fatalf("分类值仍在已保存的活动记录内：%s %v", raw, err)
	}
	edit := *current
	edit.Records = slices.Clone(current.Records)
	edit.Records[0].Owner = "维护组"
	edit.Records[0].CreatedBy = "伪造创建者"
	edit.Records[0].CreatedAt = 5
	result := s.ApplyCommand(Command{ID: "edit", Actor: "editor", Time: 20, Expected: 2, State: edit, TrackRecordHistory: true})
	if result.Error != "" {
		t.Fatal(result)
	}
	current = s.State.Load()
	if r := current.Records[0]; r.Owner != "维护组" || r.CreatedBy != "" || r.CreatedAt != 0 || r.UpdatedAt != 20 || current.Records[1].UpdatedAt != 0 || current.DNSRevision != 1 {
		t.Fatalf("旧记录修改留下错误的作者、时间或版本：%+v", r)
	}

	add := *current
	add.Records = append(slices.Clone(current.Records), model.Record{
		ID: "new", Name: "app.example.", Type: "TXT", Value: `"hello"`, TTL: 60, CreatedBy: "伪造",
	})
	cmd := Command{ID: "add", Actor: "author", Time: 30, Expected: 3, State: add, TrackRecordHistory: true}
	if result := s.ApplyCommand(cmd); result.Error != "" || s.ApplyCommand(cmd) != result {
		t.Fatalf("记录提交或幂等失败：%+v", result)
	}
	current = s.State.Load()
	if r := current.Records[2]; r.CreatedBy != "author" || r.CreatedAt != 30 || r.UpdatedAt != 30 {
		t.Fatalf("未保存服务端创建信息：%+v", r)
	}
	next := *current
	next.Records = slices.Clone(current.Records)
	next.Records[2].Project = "新项目"
	next.Records[2].CreatedBy, next.Records[2].CreatedAt = "修改人", 100
	result = s.ApplyCommand(Command{ID: "edit-new", Actor: "editor", Time: 40, Expected: 4, State: next, TrackRecordHistory: true})
	if r := s.State.Load().Records[2]; result.Error != "" || r.CreatedBy != "author" || r.CreatedAt != 30 || r.UpdatedAt != 40 || r.Project != "新项目" {
		t.Fatalf("修改记录未保留创建信息：%+v %+v", result, r)
	}
}
func TestSnapshotPreservesIdempotencyAndPending(t *testing.T) {
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	c := Command{ID: "snap", Actor: "admin", Time: 1, State: *s.State.Load()}
	if r := s.ApplyCommand(c); r.Error != "" {
		t.Fatal(r)
	}
	snap, e := s.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	restored, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer restored.Close()
	if e = restored.Restore(io.NopCloser(strings.NewReader(string(snap.(snapshot))))); e != nil {
		t.Fatal(e)
	}
	if r := restored.ApplyCommand(c); r.Error != "" || r.Revision != 1 {
		t.Fatal(r)
	}
	if e = restored.Drain(); e != nil {
		t.Fatal(e)
	}
	events, _ := restored.Events(100, 0)
	if len(events) != 1 {
		t.Fatal(events)
	}
	if _, e = json.Marshal(events); e != nil {
		t.Fatal(e)
	}
}

func TestAuditAdmissionCannotRejectCommittedReplication(t *testing.T) {
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	s.MaxPending = 1
	c := Command{ID: "one", Actor: "admin", Time: 1, State: *s.State.Load()}
	if result := s.ApplyCommand(c); result.Error != "" {
		t.Fatal(result)
	}
	c.ID = "two"
	c.Expected = 1
	c.State = *s.State.Load()
	admission, e := s.Admission(c)
	if e != nil || admission == nil || admission.Error == "" {
		t.Fatal("未限制新的管理写入", admission, e)
	}
	if result := s.ApplyCommand(c); result.Error != "" || result.Revision != 2 {
		t.Fatal("本地审计转存进度改变了已提交 Raft 命令的应用结果", result)
	}
}
