// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/resolver"
	"hmengine-dns/backend/internal/store"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type maintenance struct {
	ID     string `json:"id"`
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
	Since  int64  `json:"since"`
	Until  int64  `json:"until"`
	Auto   bool   `json:"auto"`
}
type nodeCommand struct {
	ID       string `json:"id"`
	Actor    string `json:"actor"`
	Action   string `json:"action"`
	Reason   string `json:"reason,omitempty"`
	Until    int64  `json:"until,omitempty"`
	Auto     bool   `json:"auto,omitempty"`
	Expected string `json:"expected,omitempty"`
}

func (b *Backend) maintenanceFile() string {
	return filepath.Join(b.Config.DataDir, "maintenance.json")
}
func (b *Backend) readMaintenance() error {
	raw, err := os.ReadFile(b.maintenanceFile())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var m maintenance
	if json.Unmarshal(raw, &m) != nil || m.ID == "" || m.Actor == "" || m.Reason == "" || m.Auto && m.Until <= 0 {
		return errors.New("维护状态文件无效")
	}
	b.maintenance.Store(&m)
	b.paused.Store(true)
	b.checkMaintenance()
	return nil
}
func (b *Backend) setMaintenance(m *maintenance) error {
	if m != nil {
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(b.Config.DataDir, ".maintenance-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if _, err = f.Write(raw); err == nil {
			err = f.Sync()
		}
		ce := f.Close()
		if err != nil {
			return err
		}
		if ce != nil {
			return ce
		}
		if err = os.Rename(f.Name(), b.maintenanceFile()); err != nil {
			return err
		}
	} else if b.maintenance.Load() != nil {
		if err := os.Remove(b.maintenanceFile()); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	b.maintenance.Store(m)
	b.paused.Store(m != nil)
	return nil
}
func (b *Backend) checkMaintenance() {
	if m := b.maintenance.Load(); m == nil || !m.Auto || m.Until > time.Now().Unix() {
		return
	}
	b.controlMu.Lock()
	defer b.controlMu.Unlock()
	m := b.maintenance.Load()
	if m == nil || !m.Auto || m.Until > time.Now().Unix() {
		return
	}
	ev := store.Event{ID: "auto-" + model.Hash(m.ID), Time: time.Now().Unix(), Actor: m.Actor, Action: "maintenance.resume", Fingerprint: model.Hash(m), Result: "requested", Detail: "定时恢复 · " + m.Reason}
	if err := b.Store.LocalEvent(ev); err != nil {
		prior, e := b.Store.GetEvent(ev.ID)
		if e != nil || prior == nil || prior.Revision != 0 || prior.Action != ev.Action || prior.Actor != ev.Actor || prior.Fingerprint != ev.Fingerprint || prior.Result != "requested" {
			b.maintenanceError.Store(err.Error())
			return
		}
		// 自动恢复可能在登记后中断，按相同维护任务继续幂等清除。
		ev = *prior
	}
	if err := b.setMaintenance(nil); err != nil {
		b.maintenanceError.Store(err.Error())
		return
	}
	ev.Result = "success"
	if err := b.Store.FinishEvent(ev); err != nil {
		b.maintenanceError.Store(err.Error())
		return
	}
	b.maintenanceError.Store("")
}

func (b *Backend) controlState() string {
	return model.Hash([]any{b.Config.Name, b.paused.Load(), b.maintenance.Load(), b.Store.Healthy.Load(), b.Store.State.Load().Revision, b.nodeStarted})
}
func (b *Backend) runControl(c nodeCommand) error {
	if c.Expected != "" && b.controlState() != c.Expected {
		return errors.New("节点状态已改变，请重新预览")
	}
	switch c.Action {
	case "maintenance":
		if strings.TrimSpace(c.Reason) == "" || len(c.Reason) > 1024 || c.Until < 0 || (c.Auto || c.Until != 0) && c.Until <= time.Now().Unix() {
			return errors.New("请输入维护原因及有效的预计恢复时间")
		}
		return b.setMaintenance(&maintenance{c.ID, c.Actor, strings.TrimSpace(c.Reason), time.Now().Unix(), c.Until, c.Auto})
	case "pause":
		if b.maintenance.Load() != nil {
			return errors.New("节点处于维护模式，请先恢复")
		}
		b.paused.Store(true)
	case "resume":
		if err := b.setMaintenance(nil); err != nil {
			return err
		}
		b.maintenanceError.Store("")
	case "refresh":
		if err := b.Store.ReloadValidated(func(candidate model.State) error {
			test := resolver.New()
			defer test.Close()
			test.Set(candidate)
			if msg := test.LoadError(); msg != "" {
				return errors.New(msg)
			}
			return nil
		}); err != nil {
			b.loadError.Store(err.Error())
			return err
		}
		b.publish()
		if msg := b.Engine.LoadError(); msg != "" {
			b.loadError.Store(msg)
			return errors.New(msg)
		}
		b.loadError.Store("")
	}
	return nil
}

// 先进入发布队列，再读取当前存储快照，避免较早的重载覆盖并发写入。
func (b *Backend) publish() {
	b.publishMu.Lock()
	defer b.publishMu.Unlock()
	for {
		current := b.Store.State.Load()
		b.Engine.Set(*current)
		if b.Raft != nil && b.Engine.LoadError() == "" {
			pos := b.Store.Applied()
			if pos.Revision == current.Revision && b.Store.State.Load() == current {
				b.ha.liveIndex.Store(pos.Index)
				b.ha.publishedAt.Store(time.Now().Unix())
			}
		}
		if b.Store.State.Load() == current {
			return
		}
	}
}

func nodeCounts(s model.State) map[string]int {
	return map[string]int{"records": len(s.Records), "common": len(s.CommonRecords), "blocks": len(s.Blocks), "sources": len(s.Sources()), "policies": len(s.Policies), "views": len(s.Views), "zones": len(s.Zones), "groups": len(s.Groups), "forwards": len(s.Forwards)}
}
func (b *Backend) nodeFields(out map[string]any) {
	out["node_schema"] = 1
	out["build_id"] = platform.ProgramDigest()
	out["node_started"] = b.nodeStarted
	out["control_state"] = b.controlState()
	out["maintenance"] = b.maintenance.Load()
	out["maintenance_error"] = b.maintenanceError.Load()
	out["load_error"] = b.loadError.Load()
	out["resolution"] = b.Engine.NodeSnapshot()
	if msg := b.Engine.LoadError(); msg != "" {
		out["load_error"] = msg
	}
}
func (b *Backend) controlReceipt(w http.ResponseWriter, r *http.Request) {
	ev, e := b.Store.GetEvent(r.URL.Query().Get("id"))
	if e != nil {
		platform.Error(w, 503, e)
		return
	}
	if ev == nil {
		platform.JSON(w, 200, map[string]bool{"found": false})
		return
	}
	platform.JSON(w, 200, map[string]any{"found": true, "actor": ev.Actor, "action": ev.Action, "result": ev.Result, "time": ev.Time})
}
func commandDetails(c nodeCommand) string {
	if c.Action == "maintenance" {
		return fmt.Sprintf("%s · 预计恢复 %d · 自动恢复 %t", strings.TrimSpace(c.Reason), c.Until, c.Auto)
	}
	return ""
}
