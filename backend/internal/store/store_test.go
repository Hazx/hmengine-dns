package store

import (
	"encoding/json"
	"io"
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
