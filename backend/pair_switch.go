// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type pairBackup struct {
	Meta     pairMeta           `json:"meta"`
	Snapshot store.SnapshotData `json:"snapshot"`
	Task     pairTask           `json:"task"`
	Hash     string             `json:"sha256"`
}

func (b *Backend) pairFile(task pairTask, ext string) string {
	return filepath.Join(b.Config.DataDir, "recovery", model.Hash(task)+ext)
}
func (b *Backend) readPairFile(task pairTask, ext string) (store.SnapshotData, error) {
	var item pairBackup
	f, err := os.Open(b.pairFile(task, ext))
	if err != nil {
		return item.Snapshot, err
	}
	defer f.Close()
	if info, e := f.Stat(); e != nil || info.Size() > 256<<20 {
		return item.Snapshot, errors.New("恢复文件过大或无法读取")
	}
	if err = json.NewDecoder(f).Decode(&item); err != nil {
		return item.Snapshot, err
	}
	if item.Hash != model.Hash(item.Snapshot) || model.Hash(item.Task) != model.Hash(task) {
		return item.Snapshot, errors.New("恢复文件摘要或交接任务不一致")
	}
	return item.Snapshot, nil
}
func (b *Backend) writePairFile(task pairTask, ext string, meta pairMeta, data store.SnapshotData) (int64, error) {
	item := pairBackup{Meta: meta, Snapshot: data, Task: task, Hash: model.Hash(data)}
	raw, err := json.Marshal(item)
	if err != nil {
		return 0, err
	}
	if _, free, e := haDiskCapacity(b.Config.DataDir); e == nil && free < uint64(len(raw))*3 {
		return 0, errors.New("恢复目录空间不足，需预留快照、传输和安装空间")
	}
	if len(raw) > 256<<20 {
		return 0, errors.New("交接快照超过 256MB")
	}
	file := b.pairFile(task, ext)
	if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return 0, err
	}
	if err = savePairBackup(file, raw); err != nil {
		return 0, err
	}
	stored, err := b.readPairFile(task, ext)
	if err != nil {
		return 0, err
	}
	if model.Hash(stored.State) != model.Hash(data.State) || store.SnapshotReceiptDigest(stored) != store.SnapshotReceiptDigest(data) {
		return 0, errors.New("持久化恢复数据与预览不一致")
	}
	return int64(len(raw)), nil
}
func (b *Backend) freezePairLocked() {
	p := b.pair
	p.frozen.Add(1)
	if p.workCancel != nil {
		p.workCancel()
	}
	p.ready = false
	p.sync = "switching"
	b.refreshPairDNSLocked()
	b.pairStatusLocked()
}
func (b *Backend) preparePairTask(task pairTask) error {
	p := b.pair
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	b.writeMu.Lock()
	m := p.meta
	check := func() error {
		if task.ID == "" || len(task.ID) > 128 || task.Actor == "" || len(task.Actor) > 256 || (task.Target != b.Config.Name && task.Target != p.peer.ID) || len(task.Expected) != 2 || task.Token != "" {
			return errors.New("交接任务无效")
		}
		if m.Task != nil && m.Task.ID == task.ID {
			if model.Hash(m.Task) != model.Hash(task) {
				return errors.New("操作 ID 已用于不同请求")
			}
			if m.Phase == "cancelled" || m.Phase == "aborting" {
				return errors.New("交接已取消或正在取消")
			}
			return nil
		}
		if m.busy() || m.Awaiting {
			return errors.New("请先核对未完成的交接")
		}
		if !b.Store.Healthy.Load() || !b.pairConnectedLocked() {
			return errors.New("存储异常或对端未连接")
		}
		current := b.Store.State.Load()
		if task.Generation <= m.Generation || task.Expected[b.Config.Name] != b.Store.Digest(current) || task.Revision <= current.Revision || task.DNSRevision <= current.DNSRevision || len(task.ResultHash) != 64 {
			return errPairChanged
		}
		if !task.Force && (task.Expected[b.Config.Name] != task.Expected[p.peer.ID] || m.Diverged) {
			return errors.New("存在分叉，需明确确认强制恢复")
		}
		if task.Target == b.Config.Name {
			result := *current
			result.Revision = task.Revision
			result.DNSRevision = task.DNSRevision
			if task.ResultHash != model.Hash(result) || task.ReceiptHash != b.Store.ReceiptDigest() {
				return errors.New("候选主节点的数据或回执已变化")
			}
		}
		prior, err := b.Store.GetEvent(task.ID)
		if err != nil {
			return err
		}
		if prior != nil {
			return errors.New("交接 ID 已被使用")
		}
		m.Task = &task
		m.Phase = "preparing"
		m.TaskError = ""
		m.CancelBy = ""
		if err = b.savePairMetaLocked(m); err != nil {
			return err
		}
		b.freezePairLocked()
		return nil
	}
	err := check()
	b.writeMu.Unlock()
	if err != nil || m.Phase != "preparing" {
		return err
	}
	// 持久化冻结之后在管理写锁外生成恢复文件，探测和 DNS 请求不等待快照编码。
	data, err := b.Store.ExportReplica()
	if err != nil {
		return err
	}
	if model.Hash(data.State) != task.Expected[b.Config.Name] {
		return errPairChanged
	}
	size, err := b.writePairFile(task, ".json", m, data)
	if err != nil {
		return err
	}
	ev := store.Event{ID: task.ID, Actor: task.Actor, Time: time.Now().Unix(), Action: "pair.switch." + model.Hash(task), Result: "requested", Changes: []model.Change{}}
	if err = b.Store.LocalEvent(ev); err != nil {
		// 冻结写入后可能在登记交接与持久化 prepared 之间退出。仅续接同一任务的未决登记。
		previous, e := b.Store.GetEvent(task.ID)
		if e != nil || previous == nil || previous.Revision != 0 || previous.Actor != ev.Actor || previous.Action != ev.Action || previous.Result != "requested" {
			return err
		}
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if p.meta.Phase != "preparing" || !p.matches(task) {
		return errPairChanged
	}
	m = p.meta
	m.Phase = "prepared"
	m.TaskError = ""
	m.LastSnapshot = time.Now().Unix()
	m.SnapshotBytes = size
	return b.savePairMetaLocked(m)
}
func (p *pairRuntime) matches(task pairTask) bool {
	return p.meta.Task != nil && model.Hash(p.meta.Task) == model.Hash(task)
}
func (b *Backend) preparePair(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if err := b.preparePairTask(task); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}

type pairInstall struct {
	Task     pairTask           `json:"task"`
	Data     store.SnapshotData `json:"data"`
	Transfer *pairManifest      `json:"transfer,omitempty"`
	Staged   bool               `json:"staged,omitempty"`
}

func validateInstall(task pairTask, data store.SnapshotData) error {
	if hash := model.Hash(data.State); hash != task.Expected[task.Target] && hash != task.ResultHash {
		return errors.New("候选数据与选择的节点不一致")
	}
	data.State.Revision = task.Revision
	data.State.DNSRevision = task.DNSRevision
	if model.Hash(data.State) != task.ResultHash || task.ReceiptHash != store.SnapshotReceiptDigest(data) {
		return errors.New("安装结果与已确认的业务及回执摘要不符")
	}
	return nil
}
func (b *Backend) stagePair(w http.ResponseWriter, r *http.Request) {
	var in pairInstall
	if err := platform.Decode(w, r, &in); err != nil || in.Transfer == nil {
		platform.Error(w, 400, errors.New("缺少待安装数据"))
		return
	}
	p := b.pair
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	b.writeMu.Lock()
	ok := p.matches(in.Task) && p.meta.Phase == "prepared"
	b.writeMu.Unlock()
	if !ok {
		platform.Error(w, 409, errPairChanged)
		return
	}
	data, err := b.readPairTransfer(r.Context(), *in.Transfer)
	if err == nil {
		err = validateInstall(in.Task, data)
	}
	if err == nil {
		_, err = b.writePairFile(in.Task, ".stage", pairMeta{}, data)
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}
func (b *Backend) installPairData(input pairInstall) error {
	p := b.pair
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	task := input.Task
	if !p.matches(task) {
		return errors.New("没有匹配的切换任务")
	}
	if p.meta.Phase == "done" || p.meta.Phase == "installed" {
		return nil
	}
	if p.meta.Phase != "prepared" && p.meta.Phase != "installing" {
		return errPairChanged
	}
	if err := validateInstall(task, input.Data); err != nil {
		return err
	}
	if b.Store.Digest(b.Store.State.Load()) != task.Expected[b.Config.Name] {
		return errPairChanged
	}
	input.Data.State.Revision = task.Revision
	input.Data.State.DNSRevision = task.DNSRevision
	meta := p.meta
	meta.Primary = task.Target
	meta.Generation = task.Generation
	meta.Phase = "installed"
	meta.TaskError = ""
	meta.Checkpoint = task.Revision
	meta.CheckpointHash = task.ResultHash
	meta.Checkpoints = nil
	meta.Diverged = false
	meta.Confirmed = true
	meta.LastReplication = time.Now().Unix()
	event, err := b.Store.GetEvent(task.ID)
	if err != nil {
		return err
	}
	if event == nil {
		return errors.New("切换审计不存在")
	}
	event.Changes = append([]model.Change{{Kind: "pair.role", ID: b.Config.ClusterID, Before: map[string]any{"primary": p.meta.Primary, "generation": p.meta.Generation}, After: map[string]any{"primary": meta.Primary, "generation": meta.Generation}}}, model.Diff(*b.Store.State.Load(), input.Data.State)...)
	if err = b.Store.FinishEvent(*event); err != nil {
		return err
	}
	if err = b.Store.InstallReplicaWithRecovery(input.Data, meta, input.Task.Force); err != nil {
		return err
	}
	p.meta = meta
	p.pendingSince = 0
	b.freezePairLocked()
	b.publish()
	return nil
}
func (b *Backend) installPair(w http.ResponseWriter, r *http.Request) {
	var in pairInstall
	if err := platform.Decode(w, r, &in); err != nil {
		platform.Error(w, 400, err)
		return
	}
	var err error
	if in.Staged {
		in.Data, err = b.readPairFile(in.Task, ".stage")
	} else if in.Transfer != nil {
		in.Data, err = b.readPairTransfer(r.Context(), *in.Transfer)
	}
	if err == nil {
		err = b.installPairData(in)
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}
func (b *Backend) finishPairTask(task pairTask) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	if !p.matches(task) {
		return errPairChanged
	}
	if p.meta.Phase == "done" {
		return nil
	}
	if p.meta.Phase != "installed" || p.meta.Generation != task.Generation || p.meta.Primary != task.Target || b.Store.Digest(b.Store.State.Load()) != task.ResultHash || b.Store.ReceiptDigest() != task.ReceiptHash {
		return errors.New("交接数据、回执或代次未核实")
	}
	if b.Engine.LoadError() != "" || b.Engine.State().Revision != task.Revision {
		return errors.New("等待解析索引发布")
	}
	m := p.meta
	m.Phase = "done"
	m.Awaiting = true
	m.TaskError = ""
	if err := b.savePairMetaLocked(m); err != nil {
		return err
	}
	b.freezePairLocked()
	pairSignal(p.probeWake)
	return nil
}
func (b *Backend) completePairLocked() error {
	p := b.pair
	task := p.meta.Task
	ev, e := b.Store.GetEvent(task.ID)
	if e != nil {
		return e
	}
	if ev == nil {
		return errors.New("缺少交接回执")
	}
	ev.Result = "success"
	if e = b.Store.FinishEvent(*ev); e != nil {
		return e
	}
	m := p.meta
	m.Awaiting = false
	m.TaskError = ""
	if e = b.savePairMetaLocked(m); e != nil {
		return e
	}
	_ = os.Remove(b.pairFile(*task, ".stage"))
	return nil
}
func (b *Backend) finishPair(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if err := b.finishPairTask(task); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}
