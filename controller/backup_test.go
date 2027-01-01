// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func backupPayload(t *testing.T) []byte {
	t.Helper()
	s := model.Default()
	body, err := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: s, SHA256: model.Hash(s)})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestGlobalBackupNamesAndCollisions(t *testing.T) {
	dir := t.TempDir()
	key := model.Hash("names")
	now := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	j, err := loadBackupJob(dir, key, now)
	if err != nil {
		t.Fatal(err)
	}
	raw := backupPayload(t)
	for _, kind := range []string{"auto", "manual"} {
		auto := kind == "auto"
		prefix := "dns-bk-all-" + kind + "-20261224-020000-"
		existing := filepath.Join(j.dir, prefix+"000001.json")
		if err := os.WriteFile(existing, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		random := bytes.NewReader([]byte{0, 0, 1, 0x0a, 0xbc, 0xde})
		f, err := j.storeFileWithRandom(raw, auto, now, random)
		if err != nil || f.Name != prefix+"0abcde.json" || !validBackupName(f) {
			t.Fatal(f, err)
		}
		if old, err := os.ReadFile(existing); err != nil || string(old) != "keep" {
			t.Fatal("同名文件未保留", err)
		}
		if err := j.finish(f, nil, false, "test", now); err != nil {
			t.Fatal(err)
		}
		legacy := f
		legacy.Name = "hmengine-dns-" + kind + "-20261224-020000-0123456789abcdef.json"
		if err := os.WriteFile(filepath.Join(j.dir, legacy.Name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		s := j.state
		s.Files = append(s.Files, legacy)
		if err := j.commit(s); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"0abcd", "0abcdef", "ABCDEF", "0123456789abcdef", "../abc"} {
			if validBackupName(backupFile{Name: prefix + suffix + ".json", Auto: auto}) {
				t.Fatal("错误后缀", suffix)
			}
		}
	}
	reloaded, err := loadBackupJob(dir, key, now)
	if err != nil || len(reloaded.state.Files) != 4 {
		t.Fatal("新旧备份索引加载失败", err)
	}
	for _, f := range reloaded.state.Files {
		if got, err := reloaded.file(f.Name, "test", false); err != nil || !bytes.Equal(got, raw) {
			t.Fatal("新旧备份读取失败", f.Name, err)
		}
	}
}

func TestBeijingSchedule(t *testing.T) {
	s := defaultBackupSettings()
	s.Enabled = true
	// 同一瞬间从不同时区传入，均在北京时间元旦 02:00 执行。
	due := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("west", -8*3600), time.FixedZone("east", 9*3600)} {
		now := due.In(zone)
		if s.first(now.Add(-time.Second)) != due.Unix() || s.first(now) != due.Add(24*time.Hour).Unix() {
			t.Fatal("北京时间跨年调度错误", zone)
		}
	}
}

func TestBackupScheduleMigration(t *testing.T) {
	utc := time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)
	local := utc.Add(-8 * time.Hour)
	late := local.Add(2 * time.Hour)
	for _, tc := range []struct {
		name, unit, at  string
		every           int
		next, now, want time.Time
		catchUp, retry  bool
	}{
		{"utc", "day", "02:00", 1, utc, local.Add(-time.Hour), local, false, false},
		{"skip", "day", "02:00", 1, utc, late, local.Add(24 * time.Hour), false, false},
		{"catchUp", "day", "02:00", 1, utc, late, local, true, false},
		{"retry", "day", "02:00", 1, utc, utc.Add(time.Minute), local, false, true},
		{"hour", "hour", "02:00", 6, utc, late, utc, false, false},
		{"aligned", "day", "02:00", 2, local, local.Add(-time.Hour), local, false, false},
		{"multiDay", "day", "02:00", 3, utc, late, local.Add(72 * time.Hour), false, false},
		{"evening", "day", "23:00", 3, utc.Add(21 * time.Hour), late, local.Add(21 * time.Hour), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, key := t.TempDir(), model.Hash(tc.name)
			j, err := loadBackupJob(base, key, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			s := j.state
			s.Settings.Enabled, s.Settings.CatchUp = true, tc.catchUp
			s.Settings.Unit, s.Settings.At, s.Settings.Every = tc.unit, tc.at, tc.every
			s.Next, s.Last, s.Revision = tc.next.Unix(), local.Add(-time.Hour).Unix(), 4
			if tc.retry {
				s.RetryAt, s.Retries = tc.now.Add(time.Minute).Unix(), 1
			}
			if err := j.commit(s); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				got, err := loadBackupJob(base, key, tc.now)
				if err != nil {
					t.Fatal(err)
				}
				b := got.state
				if b.Next != tc.want.Unix() || b.Settings != s.Settings || b.Last != s.Last || b.Revision != s.Revision ||
					b.RetryAt != s.RetryAt || b.Retries != s.Retries || got.start(true, tc.now) != tc.catchUp {
					t.Fatal("调度或历史不符", b)
				}
			}
			var disk backupState
			raw, err := os.ReadFile(filepath.Join(j.dir, backupIndex))
			if err != nil || json.Unmarshal(raw, &disk) != nil || disk.Next != tc.want.Unix() {
				t.Fatal("执行时间未持久化", err, disk.Next)
			}
		})
	}
}

func TestBackupTimingAndRestart(t *testing.T) {
	dir := t.TempDir()
	key := model.Hash("scheduled")
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.FixedZone("test", 8*3600))
	j, err := loadBackupJob(dir, key, now)
	if err != nil {
		t.Fatal(err)
	}
	s := j.state.Settings
	if s.Enabled || s.At != "02:00" || s.Keep != 30 || s.Every != 1 || s.Unit != "day" || !s.CatchUp || s.RetryCount != 3 || s.RetryMinutes != 10 || j.start(true, now) {
		t.Fatal(s)
	}
	s.Enabled = true
	s.Every = 3
	if err = j.configure(s, 0, "test", now); err != nil {
		t.Fatal(err)
	}
	if j.state.Next != now.Add(time.Hour).Unix() || j.start(true, now) {
		t.Fatal(j.state)
	}
	if j.configure(s, 0, "test", now) == nil {
		t.Fatal("旧版本设置覆盖")
	}
	late := now.Add(7 * 24 * time.Hour)
	j, err = loadBackupJob(dir, key, late)
	if err != nil || !j.start(true, late) || j.start(false, late) {
		t.Fatal("重启补备份或并发保护错误", err)
	}
	if err = j.finish(backupFile{}, errors.New("offline"), true, "test", late); err == nil {
		t.Fatal("未报告错误")
	}
	for k := 1; k <= 3; k++ {
		j, err = loadBackupJob(dir, key, late)
		if err != nil {
			t.Fatal(err)
		}
		retry := late.Add(10 * time.Minute)
		if j.state.Retries != k || j.state.RetryAt != retry.Unix() || j.start(true, late) || !j.start(true, retry) {
			t.Fatal("重试次数或间隔错误", j.state)
		}
		late = retry
		j.finish(backupFile{}, errors.New("offline"), true, "test", late)
	}
	if j.state.Next != now.Add(217*time.Hour).Unix() || j.state.Retries != 0 || j.start(true, late) {
		t.Fatal("周期偏移", j.state)
	}
	s.Unit = "hour"
	s.Every = 6
	s.CatchUp = false
	if err = j.configure(s, 1, "test", now); err != nil {
		t.Fatal(err)
	}
	if j.state.Next != now.Add(6*time.Hour).Unix() {
		t.Fatal("小时调度错误")
	}
	late = now.Add(37 * time.Hour)
	j, err = loadBackupJob(dir, key, late)
	if err != nil || j.state.Next != now.Add(42*time.Hour).Unix() || j.start(true, late) {
		t.Fatal("未跳过漏执行周期", err)
	}
	s.Enabled = false
	if err = j.configure(s, 2, "test", late); err != nil || j.state.Next != 0 || j.start(true, late) {
		t.Fatal("关闭任务失败", err)
	}
	s.Keep = 0
	if j.configure(s, 3, "test", late) == nil {
		t.Fatal("无效保留数")
	}
}

func TestBackupRetentionAndIsolation(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	key := model.Hash("a")
	j, err := loadBackupJob(dir, key, now)
	if err != nil {
		t.Fatal(err)
	}
	s := defaultBackupSettings()
	s.Enabled = true
	s.Keep = 2
	s.Unit = "hour"
	if err = j.configure(s, 0, "test", now); err != nil {
		t.Fatal(err)
	}
	raw := backupPayload(t)
	store := func(auto bool) backupFile {
		t.Helper()
		now = now.Add(time.Hour)
		if !j.start(auto, now) {
			t.Fatal("未启动")
		}
		f, e := j.storeFile(raw, auto, now)
		if e != nil {
			t.Fatal(e)
		}
		if err := j.finish(f, nil, auto, "test", now); err != nil {
			t.Fatal(err)
		}
		return f
	}
	manual := store(false)
	first := store(true)
	second := store(true)
	foreign := "hmengine-dns-auto-20000101-000000-0000000000000000.json"
	if err = os.WriteFile(filepath.Join(j.dir, foreign), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{foreign, backupIndex, "../" + first.Name, filepath.Join(dir, first.Name)} {
		if _, err = j.file(name, "test", true); err == nil {
			t.Fatal("删除非登记文件", name)
		}
	}
	other, err := loadBackupJob(dir, model.Hash("b"), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.file(manual.Name, "test", false); err == nil {
		t.Fatal("跨组读取")
	}
	now = now.Add(time.Hour)
	if !j.start(true, now) {
		t.Fatal("未启动")
	}
	_, err = j.storeFile([]byte(`{"format":"hmengine-dns/1","sha256":"bad"}`), true, now)
	if err == nil {
		t.Fatal("校验被跳过")
	}
	j.finish(backupFile{}, err, true, "test", now)
	if len(j.state.Files) != 3 || j.state.RetryAt == 0 {
		t.Fatal("失败后未重试或提前清理")
	}
	third := store(true)
	if _, err = os.Stat(filepath.Join(j.dir, first.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("没有淘汰最早的自动备份")
	}
	j, err = loadBackupJob(dir, key, now)
	if err != nil || len(j.state.Files) != 3 || j.state.Files[0] != third || j.state.RetryAt != 0 {
		t.Fatal("重启后索引错误", err)
	}
	for _, name := range []string{foreign, manual.Name, second.Name, third.Name} {
		if _, err = os.Stat(filepath.Join(j.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(j.dir, second.Name), []byte("replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	store(true)
	if j.state.Warning == "" {
		t.Fatal("文件被替换后未报告")
	}
	if _, err = j.file(second.Name, "test", false); err == nil {
		t.Fatal("读取被替换的文件")
	}
	if _, err = os.Stat(filepath.Join(j.dir, second.Name)); err != nil {
		t.Fatal("清理了外部替换的文件")
	}
	if _, err = j.file(manual.Name, "test", true); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(j.dir, manual.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("手动删除失败")
	}
	if _, err = loadBackupJob(dir, "../../other", now); err == nil {
		t.Fatal("非法分组")
	}
	if err = os.WriteFile(filepath.Join(j.dir, backupIndex), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadBackupJob(dir, key, now); err == nil {
		t.Fatal("损坏索引被忽略")
	}
}

func TestBackupUnwritable(t *testing.T) {
	dir := t.TempDir()
	j, err := loadBackupJob(dir, model.Hash("disk"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := defaultBackupSettings()
	s.Enabled = true
	s.Unit = "hour"
	now := time.Now()
	if err = j.configure(s, 0, "test", now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err = os.Mkdir(filepath.Join(dir, "blocked"), 0700); err != nil {
		t.Fatal(err)
	}
	j.dir = filepath.Join(dir, "blocked", "file")
	if err = os.WriteFile(j.dir, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if !j.start(true, now) {
		t.Fatal("启动失败")
	}
	if _, err = j.storeFile(backupPayload(t), true, now); err == nil {
		t.Fatal("不可用目录被忽略")
	}
	if j.finish(backupFile{}, err, true, "test", now) == nil || j.state.LastError == "" || j.state.RetryAt <= now.Unix() {
		t.Fatal("失败后没有退避")
	}
}

func TestBackupAPIAndScheduler(t *testing.T) {
	var unavailable atomic.Bool
	var executed atomic.Int32
	payload := backupPayload(t)
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			platform.JSON(w, 200, map[string]any{"name": "backend-1", "mode": "standalone", "storage_healthy": !unavailable.Load()})
		case "/api/backup":
			executed.Add(1)
			w.Write(payload)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	c := controller(t, "admin", server.URL)
	if c.Config.BackupDir != "/var/lib/hmengine-dns/backup" {
		t.Fatal(c.Config.BackupDir)
	}
	c.Config.BackupDir = filepath.Join(t.TempDir(), "backup")
	key := model.Hash([]string{"standalone", "backend-1"})
	h := c.Handler()
	request := func(method, path, body string) int {
		r := httptest.NewRequest(method, "/api/backups"+path+"?node=backend-1&group="+key, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	admin := c.sessions["test"]
	for _, role := range []string{"readonly", "operator"} {
		user := admin
		user.Role = role
		c.sessions["test"] = user
		if request("GET", "", "") != 403 || request("POST", "/run", "{}") != 403 || request("PUT", "/settings", "{}") != 403 || request("GET", "/file", "") != 403 || request("DELETE", "/file", "") != 403 {
			t.Fatal("越权", role)
		}
	}
	c.sessions["test"] = admin
	if request("GET", "", "") != 200 || request("POST", "/run", "{}") != 200 || executed.Load() != 1 {
		t.Fatal("手动备份失败")
	}
	if request("PUT", "/settings", `{"backup_dir":"other"}`) != 400 {
		t.Fatal("越权设置目录")
	}
	saved := key
	key = url.QueryEscape("../bad")
	if request("GET", "", "") == 200 {
		t.Fatal("无效管理对象")
	}
	key = saved
	j, err := c.backupJob(key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := defaultBackupSettings()
	s.Enabled = true
	s.Unit = "hour"
	if err = j.configure(s, 0, "test", time.Now().Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	c2 := controller(t, "admin", server.URL)
	c2.Config.BackupDir = c.Config.BackupDir
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c2.runBackups(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		c2.backups.mu.Lock()
		loaded := c2.backups.jobs[key]
		c2.backups.mu.Unlock()
		if loaded != nil {
			loaded.mu.Lock()
			ok := !loaded.running && len(loaded.state.Files) == 2 && loaded.state.Files[0].Auto && loaded.state.Next > time.Now().Unix()
			loaded.mu.Unlock()
			if ok {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("启动补备份失败")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h = c2.Handler()
	unavailable.Store(true)
	if request("POST", "/run", "{}") != 503 || executed.Load() != 2 {
		t.Fatal("主节点不可用时仍导出或重复补备份")
	}
}

func TestBackupDownloadName(t *testing.T) {
	for _, name := range []string{"dns-bk-all-auto-20270101-020000-abc123.json", "dns-bk-all-manual-20270101-093000-abc123.json"} {
		if backupDownloadName(name) != name {
			t.Fatal("备份名不应变化")
		}
	}
	if got := backupDownloadName("hmengine-dns-auto-20261224-020000-0123456789abcdef.json"); got != "dns-auto-20261224-020000-0123456789abcdef.json" {
		t.Fatalf("历史备份下载名错误 %s", got)
	}
}
