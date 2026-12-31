// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

func (b *Backend) pairSwitchLoop() {
	defer b.workers.Done()
	p := b.pair
	tick := time.NewTicker(b.Config.Cluster.ProbeInterval)
	defer tick.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-tick.C:
		case <-p.switchWake:
		}
		b.writeMu.Lock()
		m := p.meta
		b.writeMu.Unlock()
		if b.Config.Name > p.peer.ID || !m.busy() {
			continue
		}
		if m.Phase == "aborting" {
			_ = b.cancelPrepared(p.ctx, *m.Task, m.CancelBy)
		} else {
			_ = b.runPairSwitch(p.ctx, *m.Task)
		}
	}
}

func (b *Backend) forwardSwitch(w http.ResponseWriter, r *http.Request, input any) bool {
	if b.Config.Name < b.pair.peer.ID {
		return false
	}
	var reply json.RawMessage
	if err := b.pairCall(r.Context(), "POST", r.URL.Path, input, &reply); err != nil {
		platform.Error(w, 409, err)
	} else {
		platform.JSON(w, 200, reply)
	}
	return true
}
func (b *Backend) switchPair(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if b.forwardSwitch(w, r, task) {
		return
	}
	task, err := b.validateSwitch(r.Context(), task)
	if err == nil {
		err = b.runPairSwitch(r.Context(), task)
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]any{"ok": true, "id": task.ID})
}

func (b *Backend) recordTaskError(task pairTask, err error) {
	if err == nil {
		return
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	if !p.matches(task) || !p.meta.busy() && !p.meta.Awaiting {
		return
	}
	m := p.meta
	if m.TaskError == err.Error() {
		return
	}
	m.TaskError = err.Error()
	if e := b.savePairMetaLocked(m); e != nil {
		p.replicationErr = e.Error()
	}
}
func (b *Backend) runPairSwitch(parent context.Context, task pairTask) (err error) {
	b.switchMu.Lock()
	defer b.switchMu.Unlock()
	if parent.Err() != nil {
		return parent.Err()
	}
	defer func() { b.recordTaskError(task, err) }()
	p := b.pair
	ctx, cancel := context.WithCancel(parent)
	b.writeMu.Lock()
	p.switchCancel = cancel
	b.writeMu.Unlock()
	defer func() { cancel(); b.writeMu.Lock(); p.switchCancel = nil; b.writeMu.Unlock() }()
	if err = b.preparePairTask(task); err != nil {
		return err
	}
	b.writeMu.Lock()
	phase := p.meta.Phase
	b.writeMu.Unlock()
	if phase == "done" {
		return b.confirmSwitch(ctx, task)
	}
	if err = b.pairCall(ctx, "POST", "/api/ha/prepare", task, nil); err != nil {
		return err
	}
	if phase == "prepared" {
		var data store.SnapshotData
		if task.Target == b.Config.Name {
			data, err = b.readPairFile(task, ".json")
		} else {
			err = b.pairCall(ctx, "GET", "/api/ha/snapshot", nil, &data)
		}
		if err != nil {
			return err
		}
		if err = validateInstall(task, data); err != nil {
			return err
		}
		if _, err = b.writePairFile(task, ".stage", pairMeta{}, data); err != nil {
			return err
		}
		manifest, e := b.createPairTransferLocked(data)
		defer b.releasePairTransfer(&manifest)
		if e != nil {
			return e
		}
		if err = b.pairCall(ctx, "POST", "/api/ha/stage", pairInstall{Task: task, Transfer: &manifest}, nil); err != nil {
			return err
		}
		// 只有两端校验并落盘相同数据后才越过可取消边界。
		b.writeMu.Lock()
		if !p.matches(task) || p.meta.Phase != "prepared" || ctx.Err() != nil {
			b.writeMu.Unlock()
			return errPairChanged
		}
		m := p.meta
		m.Phase = "installing"
		err = b.savePairMetaLocked(m)
		b.writeMu.Unlock()
		if err != nil {
			return err
		}
		phase = "installing"
	}
	if phase == "installing" {
		data, e := b.readPairFile(task, ".stage")
		if e != nil {
			return e
		}
		if err = b.installPairData(pairInstall{Task: task, Data: data}); err != nil {
			return err
		}
	}
	if err = b.pairCall(ctx, "POST", "/api/ha/install", pairInstall{Task: task, Staged: true}, nil); err != nil {
		return err
	}
	if err = b.pairCall(ctx, "POST", "/api/ha/finish", task, nil); err != nil {
		return err
	}
	if err = b.finishPairTask(task); err != nil {
		return err
	}
	return b.confirmSwitch(ctx, task)
}
func (b *Backend) confirmSwitch(parent context.Context, task pairTask) error {
	// 协调端与对端可能正好同时探测，收到上一个阶段的答复。只重读原任务的双方
	// 状态，不再次安装，超出确认时限后由原任务的回执继续核实。
	ctx, cancel := context.WithTimeout(parent, min(b.Config.Cluster.ReplicationTimeout, 3*time.Second))
	defer cancel()
	for {
		var other pairStatus
		err := b.pairCall(ctx, "POST", "/api/ha/confirm", task, &other)
		if err == nil {
			b.pairProbe()
			b.writeMu.Lock()
			local := b.pairStatusLocked()
			b.writeMu.Unlock()
			if b.bothConfirmed(local, other, task.ID) {
				return nil
			}
		}
		select {
		case <-b.pair.ctx.Done():
			return b.pair.ctx.Err()
		case <-ctx.Done():
			return errors.New("正在核对双方交接结果，请按原操作 ID 查询")
		case <-time.After(max(20*time.Millisecond, min(150*time.Millisecond, b.Config.Cluster.ProbeInterval))):
		}
	}
}
func (b *Backend) pairConfirm(w http.ResponseWriter, r *http.Request) {
	var task pairTask
	if err := platform.Decode(w, r, &task); err != nil {
		platform.Error(w, 400, err)
		return
	}
	b.writeMu.Lock()
	ok := b.pair.matches(task) && b.pair.meta.Phase == "done"
	b.writeMu.Unlock()
	if !ok {
		platform.Error(w, 409, errPairChanged)
		return
	}
	b.pairProbe()
	b.writeMu.Lock()
	status := b.pairStatusLocked()
	b.writeMu.Unlock()
	platform.JSON(w, 200, status)
}
func (b *Backend) bothConfirmed(x, y pairStatus, id string) bool {
	return b.validPeer(y) && x.Task != nil && y.Task != nil && x.Task.ID == id && y.Task.ID == id && x.TaskFingerprint == y.TaskFingerprint && x.Phase == "done" && y.Phase == "done" && x.Generation == y.Generation && x.Primary == y.Primary && x.Connected && y.Connected && x.ReadOnly != y.ReadOnly && x.Revision == y.Revision && x.Hash == y.Hash && x.ReceiptHash == y.ReceiptHash && x.Sync == "synced" && y.Sync == "synced"
}

type pairAction struct {
	ID          string `json:"id"`
	Actor       string `json:"actor,omitempty"`
	Fingerprint string `json:"task_fingerprint,omitempty"`
}

func (b *Backend) pairReceipt(w http.ResponseWriter, r *http.Request) {
	var q pairAction
	if err := platform.Decode(w, r, &q); err != nil || q.ID == "" || len(q.ID) > 128 {
		platform.Error(w, 400, errors.New("交接操作 ID 无效"))
		return
	}
	b.writeMu.Lock()
	x := b.pairStatusLocked()
	b.writeMu.Unlock()
	out := map[string]any{"id": q.ID, "found": false, "result": "unknown", "confirmed": false}
	if x.Task != nil && x.Task.ID == q.ID {
		if q.Fingerprint != "" && q.Fingerprint != x.TaskFingerprint {
			platform.Error(w, 409, errPairChanged)
			return
		}
		out["found"] = true
		out["result"] = "running"
		out["phase"] = x.Phase
		out["reason"] = x.TaskError
		out["primary"] = x.Primary
		out["generation"] = x.Generation
		out["task_fingerprint"] = x.TaskFingerprint
		if x.Phase == "cancelled" {
			out["result"] = "cancelled"
		} else if x.Phase == "done" {
			var y pairStatus
			if e := b.pairCall(r.Context(), "POST", "/api/ha/probe", x, &y); e == nil && b.bothConfirmed(x, y, q.ID) {
				out["result"] = "success"
				out["confirmed"] = true
			} else {
				out["reason"] = "请等待双方确认交接、同步状态和唯一写入资格"
			}
		}
	} else if ev, err := b.Store.GetEvent(q.ID); err == nil && ev != nil && len(ev.Action) == len("pair.switch.")+64 && ev.Action[:len("pair.switch.")] == "pair.switch." {
		if q.Fingerprint != "" && ev.Action != "pair.switch."+q.Fingerprint {
			platform.Error(w, 409, errPairChanged)
			return
		}
		out["found"] = true
		switch ev.Result {
		case "success":
			out["confirmed"] = true
			out["result"] = "success"
		case "cancelled":
			out["result"] = "cancelled"
		case "requested":
			out["result"] = "unknown"
		default:
			out["result"] = "failed"
		}
	}
	platform.JSON(w, 200, out)
}
func (b *Backend) manageSwitch(w http.ResponseWriter, r *http.Request, abort bool) {
	var q pairAction
	if err := platform.Decode(w, r, &q); err != nil || q.Actor == "" || len(q.Actor) > 256 || q.ID == "" {
		platform.Error(w, 400, errors.New("请提供交接操作 ID 和操作者"))
		return
	}
	if b.forwardSwitch(w, r, q) {
		return
	}
	b.writeMu.Lock()
	m := b.pair.meta
	if m.Task == nil || m.Task.ID != q.ID || q.Fingerprint != "" && model.Hash(m.Task) != q.Fingerprint {
		b.writeMu.Unlock()
		platform.Error(w, 409, errPairChanged)
		return
	}
	if abort && (m.Phase == "preparing" || m.Phase == "prepared") && b.pair.switchCancel != nil {
		b.pair.switchCancel()
	}
	b.writeMu.Unlock()
	var err error
	if abort {
		err = b.cancelPrepared(r.Context(), *m.Task, q.Actor)
	} else {
		err = b.runPairSwitch(r.Context(), *m.Task)
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]any{"ok": true, "id": q.ID})
}
func (b *Backend) cancelPairSwitch(w http.ResponseWriter, r *http.Request) {
	b.manageSwitch(w, r, true)
}
func (b *Backend) resumePairSwitch(w http.ResponseWriter, r *http.Request) {
	b.manageSwitch(w, r, false)
}

type pairAbort struct {
	Task  pairTask `json:"task"`
	Actor string   `json:"actor"`
}

func (b *Backend) cancelPrepared(ctx context.Context, task pairTask, actor string) (err error) {
	b.switchMu.Lock()
	defer b.switchMu.Unlock()
	defer func() { b.recordTaskError(task, err) }()
	b.writeMu.Lock()
	p := b.pair
	if !p.matches(task) {
		b.writeMu.Unlock()
		return errPairChanged
	}
	m := p.meta
	if m.Phase == "cancelled" {
		b.writeMu.Unlock()
		return nil
	}
	if m.Phase != "preparing" && m.Phase != "prepared" && m.Phase != "aborting" {
		b.writeMu.Unlock()
		return errors.New("数据已进入安装阶段，禁止取消，请续接交接")
	}
	if m.Phase != "aborting" {
		m.Phase = "aborting"
		m.CancelBy = actor
		err = b.savePairMetaLocked(m)
	}
	b.writeMu.Unlock()
	if err != nil {
		return err
	}
	req := pairAbort{task, m.CancelBy}
	if err = b.pairCall(ctx, "POST", "/api/ha/abort", req, nil); err != nil {
		return err
	}
	return b.releasePair(req)
}
func (b *Backend) abortPair(w http.ResponseWriter, r *http.Request) {
	var req pairAbort
	if err := platform.Decode(w, r, &req); err != nil || req.Actor == "" || req.Task.ID == "" || b.Config.Name < b.pair.peer.ID {
		platform.Error(w, 400, errors.New("取消交接任务无效"))
		return
	}
	if err := b.releasePair(req); err != nil {
		platform.Error(w, 409, err)
		return
	}
	platform.JSON(w, 200, map[string]bool{"ok": true})
}
func (b *Backend) releasePair(req pairAbort) error {
	p := b.pair
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	m := p.meta
	if !p.matches(req.Task) {
		if m.busy() || m.Awaiting || req.Task.Generation <= m.Generation {
			return errPairChanged
		}
		// 取消可在对端准备请求到达前抵达。保留取消标记，防止迟到的准备再次冻结节点。
		m.Task = &req.Task
	} else if m.Phase == "cancelled" {
		return nil
	} else if m.Phase != "preparing" && m.Phase != "prepared" && m.Phase != "aborting" {
		return errPairChanged
	}
	ev, err := b.Store.GetEvent(req.Task.ID)
	if err != nil {
		return err
	}
	if ev != nil {
		if ev.Action != "pair.switch."+model.Hash(req.Task) {
			return errPairChanged
		}
		ev.Result = "cancelled"
		ev.Executor = req.Actor
		if err = b.Store.FinishEvent(*ev); err != nil {
			return err
		}
	} else if err = b.Store.LocalEvent(store.Event{ID: req.Task.ID, Actor: req.Task.Actor, Time: time.Now().Unix(), Action: "pair.switch." + model.Hash(req.Task), Executor: req.Actor, Result: "cancelled"}); err != nil {
		return err
	}
	m.Phase = "cancelled"
	m.CancelBy = req.Actor
	m.TaskError = ""
	if err = b.savePairMetaLocked(m); err != nil {
		return err
	}
	b.freezePairLocked()
	p.sync = "checking"
	_ = os.Remove(b.pairFile(req.Task, ".stage"))
	pairSignal(p.probeWake)
	return nil
}
