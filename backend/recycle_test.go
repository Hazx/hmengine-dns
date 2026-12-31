// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hmengine-dns/backend/internal/model"
)

const recycleNow int64 = 1800000000

func recycleFixture(t *testing.T) model.State {
	t.Helper()
	s := model.Default()
	s.Views = []model.View{{Name: "办公", CIDRs: []string{"192.0.2.0/24"}}}
	s.CommonRecords = []model.CommonRecord{{ID: "host", Type: "A", Value: "192.0.2.11"}}
	s.Records = []model.Record{
		{ID: "app", Name: "app.test.", Type: "A", TTL: 300, View: "办公", Value: "192.0.2.11", CommonRecordID: "host", ForceResolve: true, Owner: "张三", Project: "项目A", Remark: "办公终端", CreatedBy: "alice", CreatedAt: 101, UpdatedAt: 102},
		{ID: "db", Name: "db.test.", Type: "AAAA", TTL: 60, Value: "2001:db8::20", Disabled: true},
	}
	if err := model.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// 用同一份快照分别模拟预览与提交，时间相差数秒，检查只读语义和确认令牌。
func recyclePlan(t *testing.T, s model.State, q recordRequest, now int64) (model.State, recordPreview) {
	t.Helper()
	baseline := model.Hash(s)
	_, p, err := recordPlan(s, q, now)
	if err != nil || p.Changed == 0 || p.Token == "" {
		t.Fatalf("%s 预览异常 %+v %v", q.Action, p, err)
	}
	q.Token = p.Token
	after, commit, err := recordPlan(s, q, now+5)
	if err != nil || commit.Token != p.Token || commit.Changed != p.Changed {
		t.Fatalf("%s 跨秒确认失败 %+v %v", q.Action, commit, err)
	}
	if model.Hash(s) != baseline {
		t.Fatalf("%s 修改了原始快照", q.Action)
	}
	return after, p
}

func TestRecycleRecordRoundTrip(t *testing.T) {
	s := recycleFixture(t)
	q := recordRequest{Action: "delete", ID: "del", Actor: "bob", IDs: []string{"app", "db"}}
	gone, p := recyclePlan(t, s, q, recycleNow)
	if gone.RecordRetention() != 30 || len(gone.Records) != 0 || len(gone.RecycleBin) != 2 || p.Changed != 2 {
		t.Fatal(p, gone)
	}
	for i, rec := range gone.RecycleBin {
		if rec.Record != s.Records[i] || rec.DeletedAt != recycleNow+5 || rec.DeletedBy != "bob" {
			t.Fatal(rec)
		}
	}
	q.IDs = []string{"app"}
	_, partial, err := recordPlan(s, q, recycleNow)
	if err != nil || partial.Token == p.Token {
		t.Fatal("变更范围必须绑定令牌", err)
	}
	q = recordRequest{Action: "recover", ID: "recover", Actor: "carol", IDs: []string{"app"}}
	restored, preview := recyclePlan(t, gone, q, recycleNow+10)
	if len(restored.Records) != 1 || restored.Records[0] != s.Records[0] || len(restored.RecycleBin) != 1 || restored.RecycleBin[0].Record.ID != "db" || preview.Changed != 1 {
		t.Fatal(restored, preview)
	}
	if _, _, err := recordPlan(restored, q, recycleNow+16); err == nil {
		t.Fatal("重复恢复了原条目")
	}
	q.IDs = []string{"db"}
	all, _ := recyclePlan(t, restored, q, recycleNow+20)
	if len(all.RecycleBin) != 0 || len(all.Records) != 2 || !all.Records[1].Disabled || model.DNSHash(all) != model.DNSHash(s) {
		t.Fatal(all)
	}
}

func TestRecycleRestoreViewBindingAndExpiry(t *testing.T) {
	base := recycleFixture(t)
	base.Records = base.Records[:1]
	s, _ := recyclePlan(t, base, recordRequest{Action: "delete", ID: "del", Actor: "admin", IDs: []string{"app"}}, recycleNow)
	q := recordRequest{Action: "recover", ID: "recover", Actor: "admin", IDs: []string{"app"}}
	reject := func(t *testing.T, v model.State, req recordRequest) {
		t.Helper()
		hash := model.Hash(v)
		if _, _, err := recordPlan(v, req, recycleNow+15); err == nil || model.Hash(v) != hash {
			t.Fatal("恢复冲突时应拒绝并保留原快照", err)
		}
	}
	t.Run("原视图被删除", func(t *testing.T) {
		v, req := s, q
		v.Views = nil
		reject(t, v, req)
		def := ""
		req.RestoreView = &def
		got, _ := recyclePlan(t, v, req, recycleNow+15)
		if got.Records[0].View != "" {
			t.Fatal(got)
		}
	})
	for _, problem := range []string{"停用", "删除", "改变类型"} {
		t.Run("关联常用记录"+problem, func(t *testing.T) {
			v, req := s, q
			v.CommonRecords = []model.CommonRecord{s.CommonRecords[0]}
			switch problem {
			case "停用":
				v.CommonRecords[0].Disabled = true
			case "删除":
				v.CommonRecords = nil
			case "改变类型":
				v.CommonRecords[0].Type = "AAAA"
				v.CommonRecords[0].Value = "2001:db8::1"
			}
			reject(t, v, req)
			req.Detached = true
			got, p := recyclePlan(t, v, req, recycleNow+15)
			if got.Records[0].CommonRecordID != "" || got.Records[0].Value != "192.0.2.11" || len(p.Warnings) == 0 {
				t.Fatal(got, p)
			}
		})
	}
	t.Run("常用记录改值", func(t *testing.T) {
		v := s
		v.CommonRecords = []model.CommonRecord{{ID: "host", Type: "A", Value: "192.0.2.23"}}
		got, p := recyclePlan(t, v, q, recycleNow+15)
		warning := strings.Join(p.Warnings, " ")
		if got.Records[0].Value != "192.0.2.23" || got.Records[0].CommonRecordID != "host" || !strings.Contains(warning, "192.0.2.11") || !strings.Contains(warning, "192.0.2.23") {
			t.Fatal(got, p)
		}
	})
	t.Run("原记录过期", func(t *testing.T) {
		v, req := s, q
		v.RecycleBin = []model.DeletedRecord{s.RecycleBin[0]}
		v.RecycleBin[0].Record.ExpiresAt = recycleNow + 15
		reject(t, v, req)
		for _, expiry := range []int64{0, recycleNow + 300} {
			req.Expires = &expiry
			got, _ := recyclePlan(t, v, req, recycleNow+15)
			if got.Records[0].ExpiresAt != expiry {
				t.Fatal(got)
			}
		}
	})
	t.Run("同名记录重新创建", func(t *testing.T) {
		v := s
		repl := base.Records[0]
		repl.ID = "new"
		v.Records = []model.Record{repl}
		reject(t, v, q)
		v.Records = []model.Record{{ID: "alias", Type: "CNAME", View: "办公", Name: "app.test.", Value: "new.test.", TTL: 300}}
		reject(t, v, q)
	})
}

func TestRecycleRetentionCutoff(t *testing.T) {
	s := model.Default()
	for i, days := range []int64{1, 7, 30, 31} {
		rec := model.Record{ID: string(rune('a' + i)), Name: "app.test.", Type: "A", TTL: 60, Value: "192.0.2.20"}
		s.RecycleBin = append(s.RecycleBin, model.DeletedRecord{Record: rec, DeletedBy: "admin", DeletedAt: recycleNow - days*daySeconds})
	}
	w := httptest.NewRecorder()
	if err := recyclePage(w, s, recordRequest{Search: "ADMIN"}, recycleNow); err != nil {
		t.Fatal(err)
	}
	var page struct {
		Rows  []model.DeletedRecord
		Total int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.Total != 2 || len(page.Rows) != 2 || page.Rows[0].Record.ID != "a" {
		t.Fatal(err, page)
	}
	q := recordRequest{Action: "recover", Actor: "admin", ID: "restore", IDs: []string{"c"}}
	if _, _, err := recordPlan(s, q, recycleNow); err == nil {
		t.Fatal("保留期边界上的记录仍可恢复")
	}
	q = recordRequest{Action: "retention", Actor: "admin", ID: "retention", RetentionDays: 7}
	shorter, shortPlan := recyclePlan(t, s, q, recycleNow)
	if shorter.RecordRetention() != 7 || len(shorter.RecycleBin) != 1 || !strings.Contains(strings.Join(shortPlan.Warnings, " "), "3 条") {
		t.Fatal(shorter, shortPlan)
	}
	_, before, _ := recordPlan(s, q, recycleNow-1)
	if before.Token == shortPlan.Token {
		t.Fatal("跨越清理边界必须重新确认")
	}
	q.RetentionDays = 60
	longer, longPlan := recyclePlan(t, s, q, recycleNow)
	if longer.RecordRetention() != 60 || len(longer.RecycleBin) != 2 || longPlan.Token == shortPlan.Token {
		t.Fatal(longer, longPlan)
	}
	if model.DNSHash(s) != model.DNSHash(shorter) || model.DNSHash(s) != model.DNSHash(longer) {
		t.Fatal("回收站设置误改了解析版本依据")
	}
	for _, n := range []int{0, -1, 3651, 30} {
		q.RetentionDays = n
		if _, _, err := recordPlan(s, q, recycleNow); err == nil {
			t.Fatalf("无效或未变更的天数 %d", n)
		}
	}
}

func TestExpiredConflictsRequireExactConsent(t *testing.T) {
	v4 := model.Record{ID: "original", Name: "app.test.", Type: "A", Value: "192.0.2.21", TTL: 300, ExpiresAt: recycleNow}
	alias := model.Record{ID: "alias", Name: "app.test.", Type: "CNAME", Value: "other.test.", TTL: 300}
	for _, tc := range []struct {
		label         string
		old, incoming model.Record
	}{
		{"同值", v4, model.Record{Name: "APP.TEST", Type: "a", Value: v4.Value, TTL: 300}},
		{"IPv6 等价写法", model.Record{ID: "ipv6", Name: v4.Name, Type: "AAAA", Value: "2001:db8::1", ExpiresAt: recycleNow, TTL: 300}, model.Record{Name: v4.Name, Type: "AAAA", Value: "2001:0db8::1", TTL: 300}},
		{"不同 TTL", v4, model.Record{Name: v4.Name, Type: "A", Value: "192.0.2.22", TTL: 600}},
		{"旧 CNAME", model.Record{ID: "oldAlias", Name: v4.Name, Type: "CNAME", Value: "old.test.", ExpiresAt: recycleNow, TTL: 300}, model.Record{Name: v4.Name, Type: "A", Value: v4.Value, TTL: 300}},
		{"新 CNAME", v4, alias},
	} {
		t.Run(tc.label, func(t *testing.T) {
			s := model.Default()
			s.Records = []model.Record{tc.old, {ID: "keep", Name: "other.test.", Value: "192.0.2.99", Type: "A", TTL: 300}}
			req := recordRequest{Action: "create", ID: "op", Actor: "test", Record: tc.incoming}
			req.Record.ID = "new"
			before := model.Hash(s)
			_, p, err := recordPlan(s, req, recycleNow)
			if err != nil || p.Token != "" || p.Changed != 0 || len(p.ExpiredConflicts) != 1 || p.ExpiredConflicts[0] != tc.old {
				t.Fatal(p, err)
			}
			for _, ids := range [][]string{{"keep"}, {"unknown"}, {tc.old.ID, "keep"}} {
				req.DisableExpired = ids
				if _, _, err := recordPlan(s, req, recycleNow); err == nil {
					t.Fatalf("应拒绝超出范围的 ID %v", ids)
				}
			}
			req.DisableExpired = []string{tc.old.ID}
			next, p := recyclePlan(t, s, req, recycleNow)
			if len(p.DisabledExpired) != 1 || len(p.Rows) != 1 || p.Changed != 2 || !next.Records[0].Disabled || next.Records[1].Disabled || next.Records[2].Disabled || model.Hash(s) != before {
				t.Fatal(p, next)
			}
		})
	}
	s := model.Default()
	s.Records = []model.Record{v4}
	q := recordRequest{Action: "create", ID: "other-op", Actor: "test", Record: model.Record{ID: "extra", Name: v4.Name, Type: "A", Value: "192.0.2.42", TTL: v4.TTL}}
	next, p := recyclePlan(t, s, q, recycleNow)
	if len(p.ExpiredConflicts) > 0 || next.Records[0].Disabled {
		t.Fatal("同名不同地址、相同 TTL 不应冲突", p)
	}
	sibling := v4
	sibling.ID = "second"
	sibling.Value = "192.0.2.44"
	s.Records = append(s.Records, sibling)
	q.Record = alias
	q.DisableExpired = []string{"original"}
	if _, _, err := recordPlan(s, q, recycleNow); err == nil {
		t.Fatal("只确认部分过期冲突不应放行")
	}
	q.DisableExpired = append(q.DisableExpired, "second")
	next, p = recyclePlan(t, s, q, recycleNow)
	if len(p.DisabledExpired) != 2 || p.Changed != 3 || !next.Records[0].Disabled || !next.Records[1].Disabled {
		t.Fatal(next, p)
	}
}

// HTTP 处理器直接使用本机临时库，验证失败后没有先停用、再写入失败的半笔操作。
func TestExpiredConflictAtomicApply(t *testing.T) {
	b, err := Open(baseConfig(t, "expiry"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	call := func(path string, req recordRequest, want int) recordPreview {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		b.recordsAPI(w, httptest.NewRequest(http.MethodPost, "/api/records/"+path, bytes.NewReader(raw)))
		if w.Code != want {
			t.Fatalf("%s HTTP %d %s", path, w.Code, w.Body)
		}
		var p recordPreview
		if want == 200 && path == "preview" {
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	add := func(record model.Record) {
		t.Helper()
		q := recordRequest{Action: "create", ID: "create-" + record.ID, Actor: "test", Record: record, Expected: b.Store.State.Load().Revision}
		p := call("preview", q, 200)
		q.Token = p.Token
		call("apply", q, 200)
	}
	add(model.Record{ID: "past", Name: "app.test.", Type: "A", TTL: 60, Value: "192.0.2.10", ExpiresAt: 1})
	add(model.Record{ID: "live", Name: "app.test.", Type: "AAAA", TTL: 60, Value: "2001:db8::1"})
	old := b.Store.State.Load()
	unchanged := model.Hash(*old)
	q := recordRequest{ID: "save", Actor: "test", Action: "create", Expected: old.Revision, Record: model.Record{ID: "alias", Name: "app.test.", Type: "CNAME", Value: "other.test.", TTL: 60}}
	p := call("preview", q, 200)
	if len(p.ExpiredConflicts) != 1 || p.Token != "" {
		t.Fatal(p)
	}
	call("apply", q, 409)
	q.DisableExpired = []string{"past"}
	call("apply", q, 400)
	if model.Hash(*b.Store.State.Load()) != unchanged {
		t.Fatal("存在其他启用记录的情况下提前停用了到期记录")
	}
	q.Record = model.Record{ID: "new", Name: "app.test.", Type: "A", Value: "192.0.2.10", TTL: 60}
	q.Token = call("preview", q, 200).Token
	forged := q
	forged.DisableExpired = []string{"live"}
	call("apply", forged, 400)
	if model.Hash(*b.Store.State.Load()) != unchanged {
		t.Fatal("篡改确认范围造成部分写入")
	}
	call("apply", q, 200)
	state := b.Store.State.Load()
	if state.Revision != old.Revision+1 || len(state.Records) != 3 || !state.Records[0].Disabled || state.Records[1].Disabled || state.Records[2].Name != "app.test." {
		t.Fatal(state.Records)
	}
}
