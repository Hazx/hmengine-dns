// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type haAlertConfig struct {
	LeaderTimeout  time.Duration `yaml:"leader_timeout"`
	SwitchTimeout  time.Duration `yaml:"switch_timeout"`
	ElectionWindow time.Duration `yaml:"election_window"`
	Elections      int           `yaml:"elections"`
	Lag            uint64        `yaml:"raft_lag_entries"`
}

func (a *haAlertConfig) defaults() error {
	if a.LeaderTimeout == 0 {
		a.LeaderTimeout = 15 * time.Second
	}
	if a.SwitchTimeout == 0 {
		a.SwitchTimeout = 2 * time.Minute
	}
	if a.ElectionWindow == 0 {
		a.ElectionWindow = 5 * time.Minute
	}
	if a.Elections == 0 {
		a.Elections = 3
	}
	if a.Lag == 0 {
		a.Lag = 100
	}
	if a.LeaderTimeout < time.Second || a.SwitchTimeout < time.Second || a.ElectionWindow < time.Second || a.Elections < 2 || a.Elections > 1000 {
		return errors.New("请核对集群告警持续时间及选举次数")
	}
	return nil
}

type haWatch struct {
	since     time.Time
	term      uint64
	elections []time.Time
	task      string
	streaks   map[string]*alertStreak
}

func (c *Controller) haObserver(node, scope string) *haWatch {
	if c.haWatch == nil {
		c.haWatch = map[string]*haWatch{}
	}
	id := scope + "/" + node
	if c.haWatch[id] == nil {
		c.haWatch[id] = &haWatch{streaks: map[string]*alertStreak{}}
	}
	return c.haWatch[id]
}
func (c *Controller) haObserve(w *haWatch, node, kind string, on bool, value any) {
	s := w.streaks[kind]
	if s == nil {
		s = &alertStreak{}
		if _, ok := c.alerts[alertKey{Node: node, Kind: kind}]; ok {
			s.active = kind
		}
		w.streaks[kind] = s
	}
	c.advance(node, pathSource{}, s, kind, on, false, value)
}
func (c *Controller) haNodeAlert(name string, s Sample) {
	st := s.Status
	watch := c.haObserver(name, "node")
	if s.Error != "" || !haModern(st) {
		for _, v := range watch.streaks {
			v.high = 0
			v.normal = 0
		}
		return
	}
	observe := func(kind string, on bool, value any) { c.haObserve(watch, name, kind, on, value) }
	a, ri := haObject(st["ha"]), haObject(st["raft_info"])
	service := haObject(st["service_health"])
	observe("ha_stale_health", service["stale"] == true, nil)
	observe("ha_publish_critical", !haPublication(st) && st["retired"] != true && (ri["recovering"] != true || ri["replaying"] == false && haNumber(st["published_revision"]) < haNumber(st["revision"])), fmt.Sprintf("业务 %d · 解析已应用 %d", haNumber(st["revision"]), haNumber(st["published_revision"])))
	snapshotFailure := haText(ri["snapshot_error"]) != "" || haText(a["snapshot_error"]) != "" || strings.Contains(haText(a["task_error"]), "快照") || strings.Contains(haText(a["replication_error"]), "快照")
	observe("ha_snapshot_critical", snapshotFailure, nil)
	observe("ha_disk_critical", st["disk_low"] == true || ri["disk_low"] == true || a["disk_low"] == true, nil)
	observe("ha_identity_critical", ri["directory_ok"] == false || haText(st["identity_error"]) != "" || haText(a["identity_error"]) != "", nil)
	observe("ha_protected_critical", a["protected"] == true, haText(a["reason"]))
	task := haText(haObject(a["task"])["id"])
	if task == "" || task != watch.task {
		watch.task = task
		watch.since = s.Time
	}
	stuck := task != "" && a["phase"] != "done" && a["phase"] != "cancelled" && s.Time.Sub(watch.since) >= c.Config.HAAlerts.SwitchTimeout
	observe("ha_switch_critical", stuck || haText(a["task_error"]) != "", nil)
}
func (c *Controller) haGroupAlert(g syncGroup, byName map[string]syncNode, t time.Time) {
	w := c.haObserver(g.ID, "cluster")
	observe := func(kind string, on bool, value any) { c.haObserve(w, g.ID, kind, on, value) }
	if !g.Modern && g.Mode == "pair" {
		modern := false
		for _, n := range g.Nodes {
			if haModern(byName[n].Status) {
				modern = true
				break
			}
		}
		if !modern {
			c.alert(g.ID, "no_master", !g.Writable, nil)
			c.alert(g.ID, "cluster_sync", g.State == "syncing", nil)
			return
		}
	}
	if g.Mode != "raft" {
		observe("no_master", !g.Writable, g.Reason)
		observe("cluster_sync", g.State == "syncing", nil)
		return
	}
	var newest uint64
	var haveLeader, modern bool
	for _, name := range g.Nodes {
		node := byName[name]
		if node.Error != "" || !haModern(node.Status) {
			continue
		}
		modern = true
		ri := haObject(node.Status["raft_info"])
		newest = max(newest, haNumber(ri["term"]))
		if node.Name == g.Master && ri["state"] == "Leader" {
			haveLeader = true
		}
	}
	if !modern {
		c.alert(g.ID, "no_master", !g.Writable, nil)
		c.alert(g.ID, "cluster_sync", g.State == "syncing", nil)
		return
	}
	cfg := c.Config.HAAlerts
	if newest > w.term {
		if w.term > 0 {
			// 单次轮询间隔跨过的任期数量可能大于 1，窗口只保留已观察到的变动。
			w.elections = append(w.elections, t)
		}
		w.term = newest
	}
	if cfg.Elections == 0 {
		_ = cfg.defaults()
	}
	for len(w.elections) > cfg.Elections || len(w.elections) > 0 && t.Sub(w.elections[0]) > cfg.ElectionWindow {
		w.elections = w.elections[1:]
	}
	observe("ha_elections", len(w.elections) >= cfg.Elections, fmt.Sprintf("最近 %s 内观察到 %d 次任期变化", cfg.ElectionWindow, len(w.elections)))
	if haveLeader {
		w.since = time.Time{}
	} else if w.since.IsZero() {
		w.since = t
	}
	leader := haObject(byName[g.Master].Status["raft_info"])
	lost := !haveLeader && t.Sub(w.since) >= cfg.LeaderTimeout
	observe("no_master", lost || haveLeader && leader["quorum"] == true && !g.Writable, g.Reason)
	voters, needed, online := haNumber(leader["voters"]), haNumber(leader["required"]), haNumber(leader["online_voters"])
	observe("ha_quorum_critical", haveLeader && leader["quorum"] == false || lost && knownQuorumLost(g, byName), nil)
	if haveLeader && leader["peers_seen"] == true && needed > 0 {
		observe("ha_tolerance", online == needed && online < voters, fmt.Sprintf("在线投票成员 %d/%d", online, voters))
	} else if !haveLeader {
		delete(w.streaks, "ha_tolerance")
	}
	leaderCommit := haNumber(leader["commit_index"])
	for _, name := range g.Nodes {
		v := byName[name]
		if !haveLeader || v.Error != "" || !haModern(v.Status) {
			continue
		}
		ri := haObject(v.Status["raft_info"])
		applied := haNumber(ri["applied_index"])
		lag := leaderCommit - min(applied, leaderCommit)
		c.haObserve(c.haObserver(name, "node"), name, "ha_raft_lag", lag >= cfg.Lag || ri["recovering"] == true || g.State == "syncing" && v.Status["revision"] != byName[g.Master].Status["revision"], fmt.Sprintf("待投递 %d 条", lag))
	}
	observe("cluster_sync", g.State == "syncing", nil)
}
func knownQuorumLost(g syncGroup, nodes map[string]syncNode) bool {
	for _, n := range g.Nodes {
		ri := haObject(nodes[n].Status["raft_info"])
		if ri["peers_seen"] == true && haNumber(ri["required"]) > haNumber(ri["online_voters"]) {
			return true
		}
	}
	return false
}
func haGroupKind(kind string) bool {
	return kind == "no_master" || kind == "cluster_sync" || kind == "ha_quorum_critical" || kind == "ha_elections" || kind == "ha_tolerance"
}
func haSeverity(kind string) string {
	if strings.HasSuffix(kind, "_critical") || kind == "no_master" || kind == "peer_offline" || kind == "replication_conflict" || kind == "replication_error" {
		return "严重"
	}
	return "提醒"
}
