// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hmengine-dns/backend/internal/store"
)

// 身份保存在业务库的本机表中，不进入复制、配置备份和快照。
type nodeBinding struct {
	existing bool
	Cluster  string `json:"cluster_id"`
	Name     string `json:"node_id"`
	Mode     string `json:"mode"`
	Instance string `json:"instance"`
}

func checkDirectory(c Config) error {
	dir := c.DataDir
	present := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return !os.IsNotExist(err) }
	if !present("business.db") && (present("raft.db") || present("audit.db") || present("snapshots") || present("business.db-wal")) {
		return errors.New("数据目录缺少原业务库，请使用完整备份或在新目录重新加入")
	}
	if c.Cluster.Mode != "raft" && (present("raft.db") || present("snapshots")) {
		return errors.New("数据目录包含 Raft 状态，不允许切换为其他模式")
	}
	return nil
}

func bindStore(c Config, s *store.Store) (nodeBinding, error) {
	expected := nodeBinding{Cluster: c.ClusterID, Name: c.Name, Mode: c.Cluster.Mode}
	var empty nodeBinding
	var tables int
	if e := s.DB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='replica_meta'").Scan(&tables); e != nil {
		return empty, e
	}
	if tables != 0 && c.Cluster.Mode != "pair" {
		return empty, errors.New("已有主备数据不能自动转换为独立或 Raft 节点")
	}
	if _, e := s.DB.Exec("CREATE TABLE IF NOT EXISTS node_binding (id INTEGER PRIMARY KEY CHECK (id=1),data BLOB NOT NULL)"); e != nil {
		return empty, e
	}
	var raw []byte
	err := s.DB.QueryRow("SELECT data FROM node_binding WHERE id=1").Scan(&raw)
	if err == nil {
		var saved nodeBinding
		if json.Unmarshal(raw, &saved) != nil || saved.Cluster != c.ClusterID || saved.Mode != c.Cluster.Mode || saved.Name != c.Name || len(saved.Instance) != 32 {
			return empty, errors.New("节点名、模式或集群与持久化身份不一致，请核对原配置或使用新目录迁移")
		}
		if c.Cluster.Mode == "raft" {
			if _, err = os.Stat(filepath.Join(c.DataDir, "raft.db")); err != nil {
				return empty, errors.New("已绑定的 Raft 日志库不可用，拒绝重新引导")
			}
		}
		if c.Cluster.Mode == "pair" && tables == 0 {
			return empty, errors.New("已绑定的主备节点缺少复制历史")
		}
		saved.existing = true
		return saved, nil
	}
	if err != sql.ErrNoRows {
		return empty, err
	}
	if s.State.Load().Revision > 0 {
		if c.Cluster.Mode == "pair" && tables == 0 {
			return empty, errors.New("不能直接将有业务数据的独立库加入主备组，请通过全局备份迁移")
		}
		if c.Cluster.Mode == "raft" {
			if _, e := os.Stat(filepath.Join(c.DataDir, "raft.db")); e != nil {
				return empty, errors.New("不能用已有业务库和空 Raft 日志引导集群")
			}
		}
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return empty, err
	}
	expected.Instance = hex.EncodeToString(nonce[:])
	return expected, nil
}

func (b *Backend) persistBinding() error {
	raw, err := json.Marshal(b.ha.identity)
	if err != nil {
		return err
	}
	if _, err = b.Store.DB.Exec("INSERT INTO node_binding(id,data) VALUES(1,?) ON CONFLICT(id) DO NOTHING", raw); err != nil {
		return err
	}
	var saved []byte
	if err = b.Store.DB.QueryRow("SELECT data FROM node_binding WHERE id=1").Scan(&saved); err != nil {
		return err
	}
	if string(saved) != string(raw) {
		return errors.New("数据目录身份与配置冲突")
	}
	return nil
}

func validateHA(c *Config) error {
	cc := &c.Cluster
	if err := checkClusterSecurity(c); err != nil {
		return err
	}
	if cc.WriteTimeout == 0 {
		cc.WriteTimeout = 10 * time.Second
	}
	if cc.WriteTimeout < time.Second || cc.WriteTimeout > 2*time.Minute {
		return errors.New("集群提交时限须为 1s 到 2m")
	}
	if cc.Mode != "raft" {
		return nil
	}
	if cc.SnapshotInterval == 0 {
		cc.SnapshotInterval = 30 * time.Second
	}
	if cc.SnapshotThreshold == 0 {
		cc.SnapshotThreshold = 1024
	}
	if cc.TrailingLogs == 0 {
		cc.TrailingLogs = 512
	}
	if cc.SnapshotInterval < time.Second || cc.SnapshotInterval > 24*time.Hour || cc.SnapshotThreshold < 1 || cc.TrailingLogs < 1 {
		return errors.New("Raft 快照间隔或日志保留量无效")
	}
	ids, addrs, apis := map[string]bool{}, map[string]bool{}, map[string]bool{}
	if len(cc.Peers) > 128 {
		return errors.New("Raft 成员目录最多 128 项")
	}
	for _, p := range cc.Peers {
		id := strings.TrimSpace(p.ID)
		host, port, err := net.SplitHostPort(p.Raft)
		if id == "" || id != p.ID || len(id) > 128 || ids[id] || addrs[p.Raft] || err != nil || host == "" || net.ParseIP(host).IsUnspecified() || port == "0" {
			return fmt.Errorf("Raft 节点 ID 或通告地址重复或无效 %q", id)
		}
		if _, e := net.LookupPort("tcp", port); e != nil {
			return fmt.Errorf("无效的节点端口 %q", port)
		}
		u, e := url.Parse(p.API)
		key := strings.ToLower(strings.TrimSuffix(p.API, "/"))
		if e != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || apis[key] {
			return fmt.Errorf("节点 %q 的 API 地址无效或重复", id)
		}
		ids[id], addrs[p.Raft], apis[key] = true, true, true
		if id == c.Name {
			addr := cc.Advertise
			if addr == "" {
				addr = cc.Listen
			}
			if addr != p.Raft {
				return errors.New("本机通告地址必须与成员目录一致，使用通配监听时请填写 advertise")
			}
		}
	}
	if !ids[c.Name] {
		return errors.New("Raft 成员目录必须包含本机")
	}
	if len(cc.InitialVoters) > 0 {
		seen := map[string]bool{}
		for _, id := range cc.InitialVoters {
			if !ids[id] || seen[id] {
				return errors.New("初始投票节点重复或未登记")
			}
			seen[id] = true
		}
		if len(seen) < 3 || cc.Bootstrap && !seen[c.Name] {
			return errors.New("新建集群至少三票，执行引导的节点必须属于初始成员")
		}
	}
	return nil
}
