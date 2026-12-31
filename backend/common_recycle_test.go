// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"hmengine-dns/backend/internal/model"
	"net/http/httptest"
	"strings"
	"testing"
)

func commonBinPlan(t *testing.T, s model.State, q commonRequest, now int64) (model.State, commonPreview) {
	t.Helper()
	hash := model.Hash(s)
	q.Actor = "admin"
	_, plan, err := commonPlan(s, q, now)
	if err != nil || plan.Blocked || plan.Changed == 0 || plan.Token == "" {
		t.Fatalf("预览失败 %s %+v %v", q.Action, plan, err)
	}
	q.Token = plan.Token
	result, preview, err := commonPlan(s, q, now+1)
	if err != nil || preview.Token != plan.Token || model.Hash(s) != hash {
		t.Fatal("跨秒提交不一致或写入原快照", err)
	}
	return result, preview
}

func TestCommonBinRetentionAndIsolation(t *testing.T) {
	s := commonPlanFixture(t)
	deleted, _ := commonBinPlan(t, s, commonRequest{Action: "delete", IDs: []string{"unused"}}, recycleNow)
	if len(deleted.CommonRecycleBin) != 1 || deleted.CommonRecycleBin[0].Record != s.CommonRecords[2] ||
		deleted.CommonRetention() != 30 || model.DNSHash(s) != model.DNSHash(deleted) {
		t.Fatal("删除未保存快照或影响解析版本")
	}
	entry := deleted.CommonRecycleBin[0]
	if entry.DeletedAt != recycleNow+1 || entry.DeletedBy != "admin" || entry.Reason != "delete" || entry.Target != "" {
		t.Fatal(entry)
	}
	if _, _, err := commonPlan(deleted, commonRequest{Action: "create", Record: entry.Record}, recycleNow+2); err == nil {
		t.Fatal("回收站 ID 不可复用")
	}
	recover := commonRequest{Action: "recycle_restore", IDs: []string{"unused"}}
	restored, _ := commonBinPlan(t, deleted, recover, recycleNow+2)
	if len(restored.CommonRecycleBin) != 0 || restored.CommonRecords[len(restored.CommonRecords)-1] != entry.Record {
		t.Fatal("恢复记录内容不符")
	}
	boundary := entry.DeletedAt + 30*daySeconds
	if _, _, err := commonPlan(deleted, recover, boundary); err == nil {
		t.Fatal("到期后不可恢复")
	}
	if _, _, err := commonPlan(deleted, commonRequest{Action: "recycle_retention", RetentionDays: 3651}, recycleNow+2); err == nil {
		t.Fatal("接受无效期限")
	}
	shifted, p := commonBinPlan(t, deleted, commonRequest{Action: "recycle_retention", RetentionDays: 90}, boundary)
	if shifted.CommonRetention() != 90 || len(shifted.CommonRecycleBin) != 0 || shifted.RecordRetention() != 30 || len(p.Warnings) < 2 || model.DNSHash(shifted) != model.DNSHash(s) {
		t.Fatal(shifted, p)
	}
	shortened, _ := commonBinPlan(t, deleted, commonRequest{Action: "recycle_retention", RetentionDays: 2}, recycleNow+3*daySeconds)
	if len(shortened.CommonRecycleBin) != 0 {
		t.Fatal("缩短期限未清理")
	}
	for _, tc := range []struct {
		search string
		now    int64
		count  int
	}{{"192.0.2.3", boundary - 1, 1}, {"192.0.2.4", boundary - 1, 0}, {"", boundary, 0}} {
		out, err := queryCommonRecycle(deleted, libraryQuery{Search: tc.search}, tc.now)
		if err != nil || out["total"] != tc.count {
			t.Fatal(out, err)
		}
	}
	snapshot := deleted
	snapshot.CommonRecycleBin = []model.DeletedCommonRecord{entry}
	snapshot.CommonRecycleBin[0].Record.Remark = "changed"
	if len(model.Diff(snapshot, deleted)) != 1 {
		t.Fatal("回收站备注变化未进入恢复预览")
	}
}

func TestCommonAndDomainRecoveryChoices(t *testing.T) {
	st := recycleFixture(t)
	st.Records = st.Records[:1]
	s, _ := recyclePlan(t, st, recordRequest{Action: "delete", ID: "del", Actor: "d", IDs: []string{"app"}}, recycleNow)
	q := recordRequest{Action: "recover", IDs: []string{"app"}, Actor: "user", ID: "bring-back"}
	disabled, _ := commonBinPlan(t, s, commonRequest{Action: "disable", IDs: []string{"host"}}, recycleNow+10)
	q.CommonAction = "enable"
	enabled, _ := recyclePlan(t, disabled, q, recycleNow+20)
	if enabled.CommonRecords[0].Disabled || enabled.Records[0] != st.Records[0] || !disabled.CommonRecords[0].Disabled {
		t.Fatal("重新启用并恢复失败")
	}
	gone, p := commonBinPlan(t, s, commonRequest{Action: "delete", IDs: []string{"host"}}, recycleNow+10)
	if !strings.Contains(strings.Join(p.Warnings, " "), "回收站中有 1 条") {
		t.Fatal(p)
	}
	q.CommonAction = "restore"
	restored, p2 := recyclePlan(t, gone, q, recycleNow+20)
	if len(restored.RecycleBin)+len(restored.CommonRecycleBin) != 0 || len(p2.Warnings) == 0 || restored.Records[0] != st.Records[0] || restored.CommonRecords[0] != st.CommonRecords[0] {
		t.Fatal("双回收站恢复失败")
	}
	q.CommonAction = "target"
	if _, _, err := recordPlan(gone, q, recycleNow+20); err == nil {
		t.Fatal("非合并条目不存在迁移目标")
	}
	s.CommonRecords = append(s.CommonRecords, model.CommonRecord{ID: "x", Type: "A", Value: st.CommonRecords[0].Value}, model.CommonRecord{ID: "y", Type: "A", Value: st.CommonRecords[0].Value})
	merged, _ := commonBinPlan(t, s, commonRequest{Action: "merge", IDs: []string{"host", "x"}, Target: "x"}, recycleNow+10)
	merged, _ = commonBinPlan(t, merged, commonRequest{Action: "merge", IDs: []string{"x", "y"}, Target: "y"}, recycleNow+20)
	if merged.RecycleBin[0].Record != st.Records[0] {
		t.Fatal("原删除快照被改写")
	}
	merged.CommonRecords[0].Value = "192.0.2.33"
	w := httptest.NewRecorder()
	if err := recyclePage(w, merged, recordRequest{}, recycleNow+25); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Rows []struct{ Common recoverableCommon }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Rows) != 1 || result.Rows[0].Common.Status != "merged" || result.Rows[0].Common.Target == nil || result.Rows[0].Common.Target.ID != "y" {
		t.Fatal(w.Body.String(), err)
	}
	moved, preview := recyclePlan(t, merged, q, recycleNow+30)
	if moved.Records[0].CommonRecordID != "y" || moved.Records[0].Value != "192.0.2.33" || len(preview.Warnings) < 2 || len(moved.CommonRecycleBin) != 2 {
		t.Fatal(moved, preview)
	}
	merged.CommonRecords[0].Disabled = true
	if _, _, err := recordPlan(merged, q, recycleNow+30); err == nil {
		t.Fatal("停用的目标不可新增关联")
	}
	q.Detached = true
	if _, _, err := recordPlan(merged, q, recycleNow+30); err == nil {
		t.Fatal("禁止同时发出互斥关联请求")
	}
	q.CommonAction = ""
	detached, _ := recyclePlan(t, merged, q, recycleNow+30)
	if detached.Records[0].CommonRecordID != "" || detached.Records[0].Value != st.Records[0].Value {
		t.Fatal("未按快照原值恢复")
	}
}
