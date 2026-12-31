// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func TestBackupCalendarBoundaries(t *testing.T) {
	s := defaultBackupSettings()
	s.Enabled = true
	s.Unit = "week"
	s.Weekdays = "1,4"
	start := time.Date(2026, 12, 28, 2, 0, 0, 0, time.Local)
	if s.first(start) != start.AddDate(0, 0, 3).Unix() {
		t.Fatal("周计划起点错误")
	}
	st := backupState{Settings: s, Next: s.first(start)}
	st.advance(start.AddDate(0, 0, 3))
	if st.Next != start.AddDate(0, 0, 7).Unix() {
		t.Fatal("跨年")
	}
	s.Unit = "month"
	for _, day := range []int{0, 31} {
		s.MonthDay = day
		for _, year := range []int{2027, 2028} {
			from := time.Date(year, 1, 31, 3, 0, 0, 0, time.Local)
			want := time.Date(year, 3, 0, 2, 0, 0, 0, time.Local)
			if s.first(from) != want.Unix() {
				t.Fatal("月末", year)
			}
		}
	}
	s.Unit = "week"
	s.Weekdays = "1,1"
	if s.validate() == nil {
		t.Fatal("重复星期")
	}
}
func fixtureBackup(t *testing.T, j *backupJob, kind string, now time.Time, pin bool) backupFile {
	t.Helper()
	b := model.Backup{State: model.Default()}
	b.Seal(model.BackupMeta{Group: j.state.Key, Kind: kind, Created: now.Unix(), Actor: "tester"})
	raw, _ := json.Marshal(b)
	f, e := j.publish(raw, kind, now, rand.Reader, "说明", pin)
	if e != nil {
		t.Fatal(e)
	}
	return f
}

func TestBackupProtectionHealingAndRetention(t *testing.T) {
	base, key := t.TempDir(), model.Hash("backup")
	now := time.Now()
	j, e := loadBackupJob(base, key, now)
	if e != nil {
		t.Fatal(e)
	}
	j.state.Settings.Keep = 2
	var files []backupFile
	for i := range 5 {
		f := fixtureBackup(t, j, "auto", now.Add(-time.Duration(i)*time.Hour), i == 2)
		files = append(files, f)
	}
	state := j.state
	state.Files = files
	if e = j.commit(state); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(j.dir, files[1].Name), []byte("broken"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = j.prune(); e != nil {
		t.Fatal(e)
	}
	if len(j.state.Files) != 4 || j.state.Files[1].Status != "corrupt" || j.state.Files[3].Name != files[3].Name {
		t.Fatal("损坏或保护项错误抵扣保留名额")
	}
	if _, e = j.file(files[2].Name, "admin", true); e == nil {
		t.Fatal("删除了保护项")
	}
	if _, e = os.Stat(filepath.Join(j.dir, files[4].Name)); !os.IsNotExist(e) {
		t.Fatal("未清理历史文件")
	}
	orphan := fixtureBackup(t, j, "manual", now, false)
	unknown := filepath.Join(j.dir, "external.json")
	if e = os.WriteFile(unknown, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	scan, e := j.scan(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if e = j.repair(context.Background(), scan.Token, []string{"external.json"}); e == nil {
		t.Fatal("登记未知文件")
	}
	if e = j.repair(context.Background(), scan.Token, []string{orphan.Name}); e != nil {
		t.Fatal(e)
	}
	if _, e = j.file(orphan.Name, "admin", true); e == nil {
		t.Fatal("新登记文件默认应保护")
	}
	if e = os.WriteFile(filepath.Join(j.dir, catalogName), []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = loadBackupJob(base, key, now); e == nil {
		t.Fatal("损坏清单未检测")
	}
	recovered, e := rescueBackup(base, key, e)
	if e != nil || recovered.problem == "" || recovered.start(true, now) {
		t.Fatal("损坏时不应触发定时任务")
	}
	scan, e = recovered.scan(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if e = recovered.repair(context.Background(), scan.Token, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = loadBackupJob(base, key, now); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(unknown); e != nil {
		t.Fatal("错误删除外部文件")
	}
}
func TestBackupTransactionAndSpace(t *testing.T) {
	base, key := t.TempDir(), model.Hash("group")
	j, e := loadBackupJob(base, key, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	f := fixtureBackup(t, j, "manual", time.Now(), true)
	cat := fileIndex{key, []backupFile{f}}
	tx := indexTransaction{Schedule: j.state, Catalog: cat}
	tx.Schedule.Catalog = model.Hash(cat)
	tx.Hash = model.Hash(tx)
	buf, _ := json.Marshal(tx)
	if e = writeBackupAtomic(j.dir, indexPending, buf); e != nil {
		t.Fatal(e)
	}
	fresh, e := loadBackupJob(base, key, time.Now())
	if e != nil || len(fresh.state.Files) != 1 || !fresh.state.Files[0].Protected {
		t.Fatal(e)
	}
	fresh.reserve = 1 << 62
	if _, e = fresh.storeFile(backupPayload(t), false, time.Now()); e == nil {
		t.Fatal("磁盘不足仍继续写入")
	}
	if _, e = fresh.file(f.Name, "test", false); e != nil {
		t.Fatal(e)
	}
}

func TestBackupPreconditionStopsSubmission(t *testing.T) {
	var sent atomic.Int32
	source := backupPayload(t)
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "storage_healthy": true, "backup_schema": 2})
		case "/api/backup":
			w.Write(source)
		case "/api/backup/restore":
			sent.Add(1)
			http.Error(w, "unexpected submission", 500)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	c.Config.BackupDir = t.TempDir()
	ctx := context.Background()
	u := c.sessions["test"]
	g, _, err := c.managementTarget(ctx, "backend-1", true, model.Hash([]string{"standalone", "backend-1"}))
	if err != nil {
		t.Fatal(err)
	}
	j, e := c.backupJob(g.Key, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	f := fixtureBackup(t, j, "manual", time.Now(), false)
	state := j.state
	state.Files = []backupFile{f}
	if e = j.commit(state); e != nil {
		t.Fatal(e)
	}
	snap, err := c.snapshot(ctx, g.Key, "pre", u.User)
	if err != nil {
		t.Fatal(err)
	}
	m := &backupSession{owner: sessionOwner(u), node: g.Master, mode: "preview", label: g.Label, digest: f.Digest, source: f.Name, original: model.Hash(snap.State), group: g.Key, expires: time.Now().Unix() + 60}
	id := operationID()
	if err = c.vault.put(id, m); err != nil {
		t.Fatal(err)
	}
	command := backupRequest{Op: "apply", ID: id}
	if _, e = c.finishRecovery(ctx, j, g, command, u); e == nil {
		t.Fatal("缺少长按校验")
	}
	m.armed = time.Now().Add(-5 * time.Second)
	j.reserve = 1 << 62
	if _, e = c.finishRecovery(ctx, j, g, command, u); e == nil {
		t.Fatal("预留空间不足")
	}
	if sent.Load() != 0 || len(j.state.Files) != 1 || len(j.state.Receipts) != 0 {
		t.Fatal("安全备份失败后下发了恢复指令")
	}
	j.reserve = 0
	m.original = "changed"
	m.armed = time.Now().Add(-4 * time.Second)
	if _, e = c.finishRecovery(ctx, j, g, command, u); e == nil || sent.Load() != 0 {
		t.Fatal("基线变化仍然提交")
	}
}

func TestPruneAuditAndDeletePreview(t *testing.T) {
	now := time.Now()
	j, err := loadBackupJob(t.TempDir(), model.Hash("prune"), now)
	if err != nil {
		t.Fatal(err)
	}
	a := fixtureBackup(t, j, "manual", now, false)
	b := fixtureBackup(t, j, "manual", now.Add(-48*time.Hour), false)
	c := fixtureBackup(t, j, "pre", now, false)
	d := fixtureBackup(t, j, "pre", now.Add(-48*time.Hour), false)
	st := j.state
	st.Settings.ManualDays = 1
	st.Settings.PreKeep = 1
	st.Files = []backupFile{a, c, b, d}
	if err = j.commit(st); err != nil {
		t.Fatal(err)
	}
	var deleted []string
	j.onPrune = func(f backupFile) { deleted = append(deleted, f.Name) }
	for _, k := range []string{"manual", "pre"} {
		if err = j.pruneKind(k, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(deleted) != 2 || deleted[0] != b.Name || deleted[1] != d.Name {
		t.Fatal("留存清理记录", deleted)
	}
	q := backupRequest{Op: "delete_plan", Names: []string{a.Name, c.Name}, Token: filesToken(j.state)}
	run := func(q backupRequest) error { _, err := j.updateFiles(context.Background(), q, "scheduler"); return err }
	if err = run(q); err != nil {
		t.Fatal(err)
	}
	p := q
	p.Names = []string{a.Name}
	p.Op = "protect"
	p.Protected = true
	if err = run(p); err != nil {
		t.Fatal(err)
	}
	q.Op = "delete"
	if run(q) == nil {
		t.Fatal("确认期间清单变化应失效")
	}
	q.Token = filesToken(j.state)
	if run(q) == nil || len(j.state.Files) != 2 {
		t.Fatal("不能部分删除")
	}
	p.Token = q.Token
	p.Protected = false
	if err = run(p); err != nil {
		t.Fatal(err)
	}
	q.Token = filesToken(j.state)
	if err = run(q); err != nil || len(j.state.Files) != 0 || len(deleted) != 2 {
		t.Fatal("人工删除误计为清理", err)
	}
}
