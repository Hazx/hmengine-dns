// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hmengine-dns/backend/internal/store"
)

func TestStoragePreviewAndCommittedReceipt(t *testing.T) {
	c := baseConfig(t, "storage-ops")
	c.Storage = store.DefaultStorageConfig()
	c.Storage.MinFreeSpace = "0MB"
	c.Storage.CheckpointInterval = time.Second
	b, err := Open(c)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		report := *b.storage.report.Load()
		if len(report["inspections"].([]storageFields)) >= 2 && report["databases"].([]storageFields)[0]["checkpoint_at"] != nil {
			for _, item := range report["databases"].([]storageFields)[:2] {
				if item["healthy"] != true || item["journal_mode"] != "WAL" || item["foreign_keys"] != true || item["synchronous"] != "FULL" || len(item["tables"].([]storageFields)) == 0 {
					t.Fatalf("存储统计 %v", item)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("缺少检查点或巡检 %v", report)
		}
		time.Sleep(30 * time.Millisecond)
	}
	call := func(verb string, q storageCommand, code int) storageFields {
		t.Helper()
		raw, _ := json.Marshal(q)
		w := httptest.NewRecorder()
		b.storageCommand(w, httptest.NewRequest("POST", "/api/storage/"+verb, bytes.NewReader(raw)), verb)
		var result storageFields
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s %d %s", verb, w.Code, w.Body.String())
		}
		return result
	}
	q := storageCommand{ID: "test-maintenance", Actor: "admin", Action: "inspect", Database: "audit"}
	call("execute", q, 409)
	q.Token = call("preview", q, 200)["token"].(string)
	other := q
	other.Actor = "someone"
	call("execute", other, 409)
	other = q
	other.Action = "deep"
	call("execute", other, 409)
	if call("execute", q, 200)["result"] != "success" {
		t.Fatal("巡检失败")
	}
	if call("execute", q, 200)["result"] != "success" {
		t.Fatal("重复请求未返回已存回执")
	}
	call("execute", other, 409)
	if call("receipt", storageCommand{ID: q.ID, Actor: q.Actor}, 200)["result"] != "success" {
		t.Fatal("回执丢失")
	}
	q.Action = "retry"
	call("preview", q, 400)
	q.Action = "reindex"
	q.Database = "raft"
	call("preview", q, 400)
}
func TestStorageConflictArchiveKeepsSelected(t *testing.T) {
	c := storageTestConfig(t)
	b := storageTestBackend(t, c)
	for i := 0; i <= 1; i++ {
		_, e := b.Store.DB.Exec("INSERT INTO recovery_conflicts VALUES(?,1,'events','op','left','right',x'01',x'02',1000,?)", []string{"left", "right"}[i], i)
		if e != nil {
			t.Fatal(e)
		}
	}
	m, e := b.archiveConflicts(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = verifyStorage(t.Context(), filepath.Join(archiveBase(c.DataDir), m.ID)); e != nil {
		t.Fatal(e)
	}
	var id string
	if e = b.Store.DB.QueryRow("SELECT group_concat(id) FROM recovery_conflicts").Scan(&id); e != nil || id != "right" {
		t.Fatal(e, id)
	}
}
func TestStorageEmptyFileGuard(t *testing.T) {
	c := storageTestConfig(t)
	for _, name := range []string{"business.db", "audit.db"} {
		if e := os.WriteFile(filepath.Join(c.DataDir, name), nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	if lock, e := prepareDirectory(&c); e == nil {
		lock.Close()
		t.Fatal("被截断的数据目录允许继续启动")
	}
	if storageSize(filepath.Join(c.DataDir, "business.db")) != 0 {
		t.Fatal("预检改变了旧业务文件")
	}
}
