// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func storageTestConfig(t *testing.T) Config {
	t.Helper()
	cfg := Config{Name: "backend-test", ClusterID: "cluster-test", DataDir: t.TempDir(), Storage: store.DefaultStorageConfig(), Cluster: ClusterConfig{Mode: "standalone"}}
	cfg.Storage.MinFreeSpace = "0MB"
	cfg.Storage.ProgramVersion = Version
	return cfg
}

func storageTestBackend(t *testing.T, c Config) *Backend {
	t.Helper()
	s, err := store.OpenWithConfig(c.DataDir, c.Storage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	b := &Backend{Config: c, Store: s}
	b.ha.identity, err = bindStore(c, s)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.persistBinding(); err != nil {
		t.Fatal(err)
	}
	if err = b.bindAudit(); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStorageDirectoryLockAndPreflight(t *testing.T) {
	c := storageTestConfig(t)
	lock, err := prepareDirectory(&c)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if concurrent, err := lockDirectory(c.DataDir); err == nil {
		concurrent.Close()
		t.Fatal("同一数据目录被重复打开")
	}
	b := storageTestBackend(t, c)
	if legacy, err := preflightStorage(&c); err != nil || legacy || c.Storage.AuditFault != "" {
		t.Fatal(legacy, err, c.Storage.AuditFault)
	}
	for _, field := range []string{"node", "mode", "cluster"} {
		bad := c
		switch field {
		case "node":
			bad.Name += "-other"
		case "mode":
			bad.Cluster.Mode = "pair"
		case "cluster":
			bad.ClusterID += "-other"
		}
		if _, err := preflightStorage(&bad); err == nil {
			t.Fatal("未拒绝目录身份错误", field)
		}
	}
	wrong := b.ha.identity
	wrong.Instance = "00000000000000000000000000000000"
	raw, err := json.Marshal(wrong)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Store.Audi.Exec("UPDATE node_binding SET data=? WHERE id=1", raw); err != nil {
		t.Fatal(err)
	}
	isolated := c
	if _, err = preflightStorage(&isolated); err != nil || isolated.Storage.AuditFault == "" {
		t.Fatal("未隔离来自其他实例的审计库", err)
	}
	b.Store.Close()
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	wrongDir := storageTestConfig(t)
	if err = os.WriteFile(filepath.Join(wrongDir.DataDir, "audit.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := prepareDirectory(&wrongDir); err == nil {
		f.Close()
		t.Fatal("目录丢失业务库后被当作新目录")
	}
	if retry, err := lockDirectory(wrongDir.DataDir); err != nil {
		t.Fatal("失败后目录锁未释放", err)
	} else {
		retry.Close()
	}
}

func TestStorageOfflineBackupVerifyRestore(t *testing.T) {
	c := storageTestConfig(t)
	b := storageTestBackend(t, c)
	st := *b.Store.State.Load()
	st.Records = []model.Record{{ID: "app", Name: "app.example.", Type: "A", Value: "192.0.2.10", TTL: 60}}
	cmd := store.Command{ID: "backup-source", Actor: "operator", Time: 100, State: st}
	if r := b.Store.ApplyCommand(cmd); r.Error != "" {
		t.Fatal(r)
	}
	original := b.Store.Digest(b.Store.State.Load())
	m, err := createStorageBackup(context.Background(), c, "all")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Verified || m.Bytes <= 0 || m.Revision != 1 || m.Files["business.db"] == "" || m.Files["audit.db"] == "" {
		t.Fatal("无效的节点备份", m)
	}
	source := filepath.Join(archiveBase(c.DataDir), m.ID)
	if err = offlineStorage(c, "verify", source, ""); err != nil {
		t.Fatal(err)
	}
	if err = b.Store.Drain(); err != nil {
		t.Fatal(err)
	}
	b.Store.Close()
	lock, err := lockDirectory(c.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = offlineStorage(c, "backup", "", ""); err == nil {
		t.Fatal("离线备份绕过数据目录锁")
	}
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err = offlineStorage(c, "backup", "", ""); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "new")
	wrong := c
	wrong.Name += "-other"
	if err = offlineStorage(wrong, "restore", source, target); err == nil {
		t.Fatal("错误节点身份接受了恢复")
	}
	if err = offlineStorage(c, "restore", source, target); err != nil {
		t.Fatal(err)
	}
	if err = offlineStorage(c, "restore", source, target); err == nil {
		t.Fatal("允许覆盖已存在的目标目录")
	}
	copied := c
	copied.DataDir = target
	restored := storageTestBackend(t, copied)
	if restored.Store.Digest(restored.Store.State.Load()) != original {
		t.Fatal("恢复后业务摘要不一致")
	}
	if err = restored.Store.Drain(); err != nil {
		t.Fatal(err)
	}
	if events, err := restored.Store.Events(5, 0); err != nil || len(events) != 1 || events[0].ID != cmd.ID {
		t.Fatal("备份还原后审计丢失或重复", err, events)
	}
	restored.Store.Close()
	if err = os.WriteFile(filepath.Join(source, "business.db"), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = offlineStorage(c, "verify", source, ""); err == nil {
		t.Fatal("未拒绝被篡改的备份")
	}
	newTarget := target + "-rejected"
	if err = offlineStorage(c, "restore", source, newTarget); err == nil {
		t.Fatal("损坏的备份被恢复")
	}
	if _, err = os.Stat(newTarget); !os.IsNotExist(err) {
		t.Fatal("拒绝恢复后仍创建了目标目录", err)
	}
}

func TestStoragePreMigrationArchive(t *testing.T) {
	c := storageTestConfig(t)
	old := model.Default()
	old.Records = []model.Record{{ID: "app", Name: "legacy.example.", Type: "A", Value: "192.0.2.1", TTL: 30}}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDB(filepath.Join(c.DataDir, "business.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE state(id INTEGER PRIMARY KEY,data BLOB NOT NULL);INSERT INTO state(id,data) VALUES(1,?)", raw); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	db, err = store.OpenDB(filepath.Join(c.DataDir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE events(id TEXT PRIMARY KEY,time INTEGER NOT NULL,data BLOB NOT NULL)"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if legacy, err := preflightStorage(&c); err != nil || !legacy {
		t.Fatal("未识别旧版业务库", err)
	}
	lock, err := prepareDirectory(&c)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	dirs, err := os.ReadDir(archiveBase(c.DataDir))
	if err != nil || len(dirs) != 1 {
		t.Fatal("预检未生成升级前副本", err, dirs)
	}
	source := filepath.Join(archiveBase(c.DataDir), dirs[0].Name())
	m, err := verifyStorage(context.Background(), source)
	if err != nil || m.Kind != "migration" || m.Files["business.db"] == "" || m.Files["audit.db"] == "" {
		t.Fatal("旧版备份不完整", m, err)
	}
	b := storageTestBackend(t, c)
	if got := b.Store.State.Load(); len(got.Records) != 1 || got.Records[0].Name != old.Records[0].Name {
		t.Fatal("迁移后丢失记录")
	}
	b.Store.Close()
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	if legacy, err := preflightStorage(&c); err != nil || legacy {
		t.Fatal("迁移后再次触发升级", err)
	}
	target := filepath.Join(t.TempDir(), "legacy")
	if err = offlineStorage(c, "restore", source, target); err != nil {
		t.Fatal(err)
	}
	c.DataDir = target
	if legacy, err := preflightStorage(&c); err != nil || !legacy {
		t.Fatal("还原副本并非原始旧库", err)
	}
}

func TestStorageRaftWALBackupAndRejoin(t *testing.T) {
	f := openLocalRaft(t, 3)
	leader := f.primary()
	putRaftFixture(t, leader, "archive-one", "192.0.2.1")
	i := 0
	if f.nodes[i] == leader {
		i++
	}
	peer := f.nodes[i]
	eventually(t, 6*time.Second, func() bool { return peer.Store.Applied().Revision == 1 })
	if err := peer.Raft.Snapshot().Error(); err != nil {
		t.Fatal(err)
	}
	putRaftFixture(t, leader, "archive-two", "192.0.2.2")
	eventually(t, 6*time.Second, func() bool { return peer.Engine.State().Revision == 2 && peer.Store.Applied().Revision == 2 })
	if err := peer.Store.Drain(); err != nil {
		t.Fatal(err)
	}
	c := peer.Config
	c.Storage.MinFreeSpace = "0MB"
	for _, name := range []string{"business", "audit", "raft"} {
		if storageSize(filepath.Join(c.DataDir, name+".db-wal")) <= 32 {
			t.Fatal(name, "缺少活动 WAL 页")
		}
	}
	m, err := createStorageBackup(t.Context(), c, "all")
	if err != nil {
		t.Fatal(err)
	}
	if m.Revision != 2 || m.Files["business.db"] == "" || m.Files["audit.db"] == "" || m.Files["raft.db"] == "" {
		t.Fatal("三库备份缺失", m)
	}
	source := filepath.Join(archiveBase(c.DataDir), m.ID)
	if err = offlineStorage(c, "verify", source, ""); err != nil {
		t.Fatal(err)
	}
	for n := range f.nodes {
		f.close(n)
	}
	target := filepath.Join(t.TempDir(), "restored")
	if err = offlineStorage(c, "restore", source, target); err != nil {
		t.Fatal(err)
	}
	f.configs[i].DataDir = target
	f.configs[i].Cluster.Bootstrap = false
	f.open(t, i)
	v := f.nodes[i]
	if v.Store.Applied().Revision != 2 || v.Store.State.Load().Revision != 2 || v.Engine.State().Revision != 2 || v.dnsBlock() != "" || v.writeReason() == "" {
		t.Fatal("隔离启动时未保留最新已提交状态，或错误授予写入资格", v.Store.Applied(), v.dnsBlock(), v.writeReason())
	}
	if got := v.Engine.State().Records; len(got) != 1 || got[0].Value != "192.0.2.2" {
		t.Fatal(got)
	}
	if receipt, ok, err := v.Store.OperationReceipt("archive-two", "operator"); err != nil || !ok || receipt != 2 {
		t.Fatal("缺少已提交回执", receipt, ok, err)
	}
	if event, err := v.Store.GetEvent("archive-two"); err != nil || event == nil || event.Revision != 2 {
		t.Fatal("审计未保留", event, err)
	}
	for n := range f.nodes {
		if n != i {
			f.configs[n].Cluster.Bootstrap = false
			f.open(t, n)
		}
	}
	eventually(t, 18*time.Second, func() bool { b := f.primary(); return b != nil && b.modernRaft() })
	putRaftFixture(t, f.primary(), "archive-three", "192.0.2.3")
	eventually(t, 8*time.Second, func() bool {
		for _, v := range f.nodes {
			if v.Engine.State().Revision != 3 {
				return false
			}
		}
		return true
	})
}

func TestStorageLowFreeSpaceAndAuditCorruption(t *testing.T) {
	c := baseConfig(t, "disk-test")
	c.Storage.MinFreeSpace = "0MB"
	b, err := Open(c)
	if err != nil {
		t.Fatal(err)
	}
	putRaftFixture(t, b, "offline-one", "192.0.2.1")
	b.Close()
	_, free, err := haDiskCapacity(c.DataDir)
	if err != nil {
		t.Skip(err)
	}
	c.Storage.MinFreeSpace = fmt.Sprintf("%dMB", (free>>20)+(1<<20))
	b, err = Open(c)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.dnsBlock() != "" || b.Store.ManagementFault.Load() == nil || b.Engine.State().Revision != 1 {
		t.Fatal("空间不足时应保留解析并限制写入", b.dnsBlock())
	}
	if got := b.Store.ApplyCommand(store.Command{ID: "blocked", Actor: "operator", Time: 20, Expected: 1, State: *b.Store.State.Load()}); got.Error == "" {
		t.Fatal(got)
	}
	if _, err = createStorageBackup(t.Context(), b.Config, "all"); err == nil {
		t.Fatal("备份未预留空间")
	}
	b.Close()
	c.Storage.MinFreeSpace = "0MB"
	bad := []byte("damaged audit")
	path := filepath.Join(c.DataDir, "audit.db")
	if err = os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	b, err = Open(c)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if !b.Store.AuditUnavailable() || b.dnsBlock() != "" || b.Engine.State().Revision != 1 {
		t.Fatal("审计损坏影响正常解析", b.Store.AuditOpenError(), b.dnsBlock())
	}
	if got := b.Store.ApplyCommand(store.Command{ID: "blocked", Actor: "operator", Time: 20, Expected: 1, State: *b.Store.State.Load()}); got.Error == "" {
		t.Fatal(got)
	}
	b.Close()
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != string(bad) {
		t.Fatal("损坏的原审计库被替换", err)
	}
}

func TestStorageBackupDuringAuditMove(t *testing.T) {
	c := storageTestConfig(t)
	b := storageTestBackend(t, c)
	op := store.Command{ID: "audit-move", Actor: "operator", Time: 100, State: *b.Store.State.Load()}
	if result := b.Store.ApplyCommand(op); result.Error != "" {
		t.Fatal(result)
	}
	m, tmp, err := newArchive(c, "all")
	if err != nil {
		t.Fatal(err)
	}
	m.Revision = 1
	// 精确卡在跨库转存窗口。业务快照含待转存事件，审计快照也已落下同一事件。
	pending, releaseBusiness, err := pinStorage(t.Context(), filepath.Join(c.DataDir, "business.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseBusiness()
	if err = b.Store.Drain(); err != nil {
		t.Fatal(err)
	}
	archived, releaseAudit, err := pinStorage(t.Context(), filepath.Join(c.DataDir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseAudit()
	if err = copySQLite(t.Context(), pending, filepath.Join(tmp, "business.db")); err != nil {
		t.Fatal(err)
	}
	if err = copySQLite(t.Context(), archived, filepath.Join(tmp, "audit.db")); err != nil {
		t.Fatal(err)
	}
	if err = m.commit(t.Context(), tmp); err != nil {
		t.Fatal(err)
	}
	b.Store.Close()
	source := filepath.Join(archiveBase(c.DataDir), m.ID)
	target := filepath.Join(t.TempDir(), "new")
	if err = offlineStorage(c, "restore", source, target); err != nil {
		t.Fatal(err)
	}
	c.DataDir = target
	b = storageTestBackend(t, c)
	if n, err := b.Store.Pending(); err != nil || n != 1 {
		t.Fatal("业务快照未保留待转存事件", err, n)
	}
	if events, err := b.Store.Events(5, 0); err != nil || len(events) != 1 || events[0].ID != op.ID {
		t.Fatal(err, events)
	}
	if err = b.Store.Drain(); err != nil {
		t.Fatal(err)
	}
	if n, err := b.Store.Pending(); err != nil || n != 0 {
		t.Fatal("未确认已转存事件", err, n)
	}
	if events, err := b.Store.Events(5, 0); err != nil || len(events) != 1 || events[0].ID != op.ID {
		t.Fatal("转存重复或丢失", err, events)
	}
}
