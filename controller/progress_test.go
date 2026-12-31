// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

func TestProgressVisibilityAndPublication(t *testing.T) {
	c := controller(t, "operator", "http://127.0.0.1:18053")
	if err := c.openJournal(filepath.Join(t.TempDir(), "events.db")); err != nil {
		t.Fatal(err)
	}
	defer c.journal.db.Close()
	me := c.sessions["test"]
	before := c.consolePulse(me)["task_version"]
	if err := c.nodeLog(nodeOutcome{Name: "node-1", ID: "mine", Actor: me.User, Time: 1, Action: "pause", Result: "unknown"}); err != nil {
		t.Fatal(err)
	}
	tx, e := c.journal.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	for i := 0; i < 501; i++ {
		row := nodeOutcome{ID: fmt.Sprintf("other-%d", i), Name: "other", Actor: "someone", Time: int64(1000 + i), Action: "refresh", Result: "success"}
		raw, _ := json.Marshal(row)
		if _, e = tx.Exec("INSERT INTO node_log(id,node,at,data) VALUES(?,?,?,?)", row.ID, row.Name, row.Time, raw); e != nil {
			t.Fatal(e)
		}
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	if c.consolePulse(me)["task_version"] == before {
		t.Fatal("进度没有刷新")
	}
	read := func(s session) []consoleTask {
		t.Helper()
		data, err := c.consoleTasks(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		return data.(map[string]any)["items"].([]consoleTask)
	}
	mine := read(me)
	if len(mine) != 1 || mine[0].ID != "mine" || mine[0].Check != "node" || mine[0].Source != "node" {
		t.Fatalf("本人未决记录受其他用户影响 %+v", mine)
	}
	adm := session{User: "admin", Role: "admin"}
	row := newLocal(adm, "record", "record.edit", "/api/records/apply")
	row.Revision = 15
	row.Group = "one"
	row.Result = "partial"
	row.Request = "original"
	row.RequestHash = "fingerprint"
	if err := c.recordLocal(row); err != nil {
		t.Fatal(err)
	}
	items := read(adm)
	if len(items) != 500 || !items[0].PendingPublication || items[0].Revision != 15 || items[0].Group != "one" || items[0].Check != "business" {
		t.Fatal("发布状态丢失", items[0])
	}
	if len(read(me)) != 1 {
		t.Fatal("运维可见范围扩大")
	}
}
func TestBackupFailureListScope(t *testing.T) {
	j := &backupJob{dir: t.TempDir()}
	for i, status := range []string{"ok", "missing", "", "damaged", "unchecked", "invalid"} {
		j.state.Files = append(j.state.Files, backupFile{Name: fmt.Sprintf("bk-%d", i), Status: status})
	}
	c := &Controller{}
	for _, s := range []struct {
		state    string
		expected int
	}{{"bad", 3}, {"ok", 1}, {"unchecked", 2}, {"missing", 1}} {
		info := c.backupList(j, backupListRequest{Status: s.state, Size: 1})
		if info["matched"] != s.expected || info["count"].(map[string]int)["bad"] != 3 || len(info["files"].([]backupFile)) != 1 {
			t.Fatal("备份异常筛选与状态卡片不一致", s.state, info)
		}
	}
}
