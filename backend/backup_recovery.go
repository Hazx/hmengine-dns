// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
	"io"
	"net/http"
	"sync"
	"time"
)

type restoreStaging struct {
	mu    sync.Mutex
	items map[string]*restorePayload
}
type restorePayload struct {
	created                         time.Time
	actor, digest                   string
	raw                             []byte
	preview                         time.Time
	baseline, epoch, token, receipt string
}
type restoreRequest struct {
	Mode, ID, Actor, Hash, Token, Fingerprint, Confirm, Pre, Original string
	Expected                                                          uint64
	Offset                                                            int
	Data                                                              []byte
}

func (b *Backend) restoreIdentity() (string, string) {
	mode := b.Config.Cluster.Mode
	if b.pair == nil && b.Raft == nil {
		return model.Hash([]string{"standalone", b.Config.Name}), b.Config.Name
	}
	label := b.Config.ClusterID
	if label == "" {
		label = b.Config.Name
	}
	if b.pair != nil {
		return model.Hash([]string{"pair", b.Config.ClusterID}), label + " · 主备"
	}
	return model.Hash([]string{mode, b.Config.ClusterID}), label + " · Raft"
}
func (b *Backend) restoreEpoch() (string, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if !b.Store.Healthy.Load() || b.Store.AuditError.Load() != nil {
		return "", errors.New("业务存储或审计转存异常")
	}
	if b.pair != nil {
		if reason := b.pairWriteReasonLocked(); reason != "" {
			return "", errors.New(reason)
		}
		if b.pair.sync != "synced" || b.pair.observed.Revision != b.Store.State.Load().Revision {
			return "", errors.New("请等待主备同步完成")
		}
		return fmt.Sprint(b.pair.meta.Generation), nil
	}
	if b.Raft != nil {
		if b.Raft.State() != raft.Leader {
			return "", errors.New("请选择当前主节点")
		}
		if err := b.verifyPrimary(context.Background()); err != nil {
			return "", err
		}
		return b.Raft.Stats()["term"], nil
	}
	return "single", nil
}
func backupDigest(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }

// 分块只进入受限的临时缓冲区。整份输入、当前快照和确认信息核对完毕后才提交。
func (b *Backend) restoreBackup(w http.ResponseWriter, r *http.Request) {
	var q restoreRequest
	fail := func(e error) { platform.Error(w, 409, e) }
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	if q.ID == "" || len(q.ID) > 128 || q.Actor == "" || len(q.Actor) > 256 {
		fail(errors.New("缺少有效的操作标识或操作者"))
		return
	}
	if q.Mode == "result" || q.Mode == "apply" {
		if len(q.Fingerprint) != 64 {
			fail(errors.New("缺少恢复凭据"))
			return
		}
		if b.recordResult(w, q.ID, q.Actor, q.Fingerprint, q.Mode == "result") {
			return
		}
	}
	t := &b.restores
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.items == nil {
		t.items = map[string]*restorePayload{}
	}
	for key, v := range t.items {
		if now.Sub(v.created) > 5*time.Minute {
			delete(t.items, key)
		}
	}
	p := t.items[q.ID]
	if q.Mode == "chunk" && q.Offset == 0 && p == nil && len(t.items) < 8 {
		p = &restorePayload{created: now, actor: q.Actor, digest: q.Hash}
		t.items[q.ID] = p
	}
	if p == nil || p.actor != q.Actor || len(q.Hash) != 64 || q.Hash != p.digest {
		fail(errors.New("恢复上传无效、繁忙或已过期，请重新预览"))
		return
	}
	if q.Mode == "discard" {
		delete(t.items, q.ID)
		platform.JSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if q.Mode == "chunk" {
		if len(q.Data) < 1 || len(q.Data) > 512<<10 || q.Offset != len(p.raw) || len(p.raw)+len(q.Data) > 20<<20 || p.token != "" {
			fail(errors.New("分块长度、位置或预览状态无效"))
			return
		}
		p.raw = append(p.raw, q.Data...)
		platform.JSON(w, 200, map[string]int{"offset": len(p.raw)})
		return
	}
	if q.Mode != "preview" && q.Mode != "apply" || backupDigest(p.raw) != p.digest {
		fail(errors.New("上传内容不完整或操作无效"))
		return
	}
	old := b.Store.State.Load()
	if old.Revision != q.Expected {
		fail(store.ErrConflict)
		return
	}
	epoch, e := b.restoreEpoch()
	if e != nil {
		fail(e)
		return
	}
	group, label := b.restoreIdentity()
	original := *old
	original.BootstrapDNS = original.EffectiveBootstrap()
	baseline := model.Hash(original)
	if baseline != q.Original {
		fail(errors.New("主节点内容变化，请重新读取目标配置"))
		return
	}
	var input model.RecoveryInput
	dec := json.NewDecoder(bytes.NewReader(p.raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
		fail(errors.New("备份输入格式无效或包含不支持的字段"))
		return
	}
	next, diff, e := model.RecoveryPlan(original, input, group, now.Unix())
	if e != nil {
		fail(e)
		return
	}
	if err := b.validateChecks(original, next); err != nil {
		fail(err)
		return
	}
	if len(diff.Changes) == 0 {
		fail(errors.New("没有需要恢复的内容"))
		return
	}
	if err := validateZoneDelta(original, next, now.Unix()); err != nil {
		fail(err)
		return
	}
	fp := model.Hash([]any{"restore/2", group, b.Config.Name, epoch, q.ID, q.Actor, q.Hash, q.Expected, baseline, model.Hash(next), diff.Warnings})
	cmd := store.Command{ID: q.ID, Actor: q.Actor, Expected: q.Expected, State: next, Restore: true, HighRisk: true, RecordFingerprint: fp, Executor: b.Config.Name, Time: now.Unix(), Origin: "web"}
	if _, err := b.Store.Admission(cmd); err != nil {
		fail(err)
		return
	}
	if err := b.Store.CheckCapacity(cmd); err != nil {
		fail(err)
		return
	}
	if q.Mode == "preview" {
		p.preview = time.Now()
		p.baseline = baseline
		p.epoch = epoch
		p.receipt = fp
		p.token = model.Hash([]any{fp, p.preview.UnixNano(), p.created.UnixNano()})
		platform.JSON(w, 200, map[string]any{"token": p.token, "fingerprint": fp, "hash": model.Hash(next), "expires": p.preview.Add(120 * time.Second).Unix(), "risk": diff.Risk, "target": label, "count": len(diff.Changes)})
		return
	}
	if p.token == "" || q.Token != p.token || p.receipt != fp || q.Fingerprint != fp || epoch != p.epoch || baseline != p.baseline || q.Pre != baseline || now.Sub(p.preview) < 3*time.Second || time.Since(p.preview) > 120*time.Second || diff.Risk == "high" && q.Confirm != label {
		fail(errors.New("预览、恢复前备份或风险确认不匹配，请重新核对"))
		return
	}
	if current, err := b.restoreEpoch(); err != nil || current != epoch {
		fail(errors.New("主节点或角色已变化"))
		return
	}
	b.commitState(w, r, cmd)
	delete(t.items, q.ID)
}
