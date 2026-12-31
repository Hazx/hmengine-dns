// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type backupVault struct {
	mu        sync.Mutex
	jobs      map[string]*backupSession
	zip, busy atomic.Int32
}
type backupSession struct {
	created                                                                              time.Time
	owner, group, mode, source, other, digest, node, original, token, fingerprint, label string
	raw                                                                                  []byte
	revision                                                                             uint64
	expires                                                                              int64
	diffs                                                                                model.BackupDiff
	armed                                                                                time.Time
	running                                                                              bool
}
type backupRequest struct {
	backupListRequest
	Op, ID, Name, Other, Hash, Note, Module, Action, Confirm, Token string
	Names                                                           []string
	Offset                                                          int
	Data                                                            []byte
	Protected                                                       bool
	Settings                                                        backupSettings
	Scope                                                           model.RecoveryScope
}
type recoveryRPC struct {
	Mode, ID, Actor, Hash, Token, Fingerprint, Confirm, Pre, Original string
	Expected                                                          uint64
	Offset                                                            int
	Data                                                              []byte
}

func (c *Controller) restoreCall(ctx context.Context, node platform.Node, q recoveryRPC, reply any) error {
	raw, e := json.Marshal(q)
	if e != nil {
		return e
	}
	code, data, e := c.call(ctx, node, "POST", "/api/backup/restore?origin=web", raw, nil)
	if e != nil {
		return errors.New("恢复通信失败，需核对当前节点和操作回执")
	}
	if code != 200 {
		var response commitReply
		if code == 503 && q.Mode == "apply" && json.Unmarshal(data, &response) == nil && response.publicationPending(q.ID) {
			return publicationPending{response.Revision}
		}
		var out struct{ Error string }
		_ = json.Unmarshal(data, &out)
		if out.Error != "" {
			if code >= 400 && code < 500 {
				return refusal(out.Error)
			}
			return errors.New(out.Error)
		}
		return fmt.Errorf("恢复接口 HTTP %d，请核对节点版本", code)
	}
	if e = json.Unmarshal(data, reply); e != nil {
		return errors.New("无法确认恢复响应")
	}
	return nil
}
func sessionOwner(s session) string { return model.Hash([]string{s.User, s.DiagnosticSession}) }
func (v *backupVault) expire() {
	for k, m := range v.jobs {
		if !m.running && time.Since(m.created) > 10*time.Minute {
			delete(v.jobs, k)
		}
	}
}
func (v *backupVault) put(id string, m *backupSession) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expire()
	if v.jobs == nil {
		v.jobs = map[string]*backupSession{}
	}
	if len(v.jobs) >= 12 || v.jobs[id] != nil {
		return errors.New("临时任务已满，请关闭其他预览后重试")
	}
	m.created = time.Now()
	v.jobs[id] = m
	return nil
}
func (v *backupVault) lockJob(q backupRequest, s session, key string) (*backupSession, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expire()
	m := v.jobs[q.ID]
	if m == nil || m.owner != sessionOwner(s) || m.group != key || m.running {
		return nil, errors.New("操作正在执行或预览已失效")
	}
	m.running = true
	return m, nil
}
func (v *backupVault) release(id string, drop bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if drop {
		delete(v.jobs, id)
	} else if m := v.jobs[id]; m != nil {
		m.running = false
	}
}
func (c *Controller) uploadBackup(q backupRequest, s session, key string) (any, error) {
	if len(q.Data) < 1 || len(q.Data) > 512<<10 || q.Offset < 0 || q.Offset+len(q.Data) > backupMaxSize {
		return nil, errors.New("本地文件分块无效或文件超过 16 MB")
	}
	if q.ID == "" {
		if q.Offset != 0 {
			return nil, errors.New("上传起始位置不正确")
		}
		q.ID = operationID()
		if err := c.vault.put(q.ID, &backupSession{owner: sessionOwner(s), group: key, mode: "upload"}); err != nil {
			return nil, err
		}
	}
	m, e := c.vault.lockJob(q, s, key)
	if e != nil {
		return nil, e
	}
	defer c.vault.release(q.ID, false)
	if m.mode != "upload" || len(m.raw) != q.Offset {
		return nil, errors.New("分块位置不连续")
	}
	m.raw = append(m.raw, q.Data...)
	return map[string]any{"id": q.ID, "offset": len(m.raw)}, nil
}
func (c *Controller) readBackup(j *backupJob, s session, key, name string) (model.Backup, string, error) {
	var raw []byte
	var b model.Backup
	var e error
	if id, ok := strings.CutPrefix(name, "local:"); ok {
		m, err := c.vault.lockJob(backupRequest{ID: id}, s, key)
		if err != nil {
			return b, "", err
		}
		defer c.vault.release(id, false)
		if m.mode != "upload" {
			return b, "", errors.New("上传已失效")
		}
		raw = m.raw
	} else {
		raw, e = j.file(name, s.User, false)
		if e != nil {
			return b, "", e
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&b) != nil || dec.Decode(new(any)) != io.EOF {
		return b, "", errors.New("备份文件无效或包含不支持的字段")
	}
	var original model.Backup
	if e = b.Validate(); e != nil {
		return b, "", e
	}
	// 旧格式校验可能迁移备注。预览上传保留校验前的原始结构。
	if e = json.Unmarshal(raw, &original); e != nil {
		return b, "", e
	}
	return original, bytesDigest(raw), nil
}
func (c *Controller) inspectBackup(q backupRequest, j *backupJob, s session, key string) (any, error) {
	b, hash, e := c.readBackup(j, s, key, q.Name)
	if e != nil {
		return nil, e
	}
	if e = b.Validate(); e != nil {
		return nil, e
	}
	items := []model.BackupItem{}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	for _, x := range model.BackupItems(b.State) {
		if q.Module != "" && x.Module != q.Module || needle != "" && !strings.Contains(strings.ToLower(x.Label+" "+string(x.Data)), needle) {
			continue
		}
		items = append(items, x)
	}
	start, end := rangeBackup(q.Page, q.Size, len(items))
	return map[string]any{"format": b.Format, "meta": b.Meta, "sha256": hash, "content": b.SHA256, "counts": model.BackupCounts(b.State), "total": len(items), "items": items[start:end], "revision": b.State.Revision, "dns_revision": b.State.DNSRevision}, nil
}
func (c *Controller) previewRecovery(ctx context.Context, j *backupJob, q backupRequest, s session, g managementGroup) (any, error) {
	b, digest, e := c.readBackup(j, s, g.Key, q.Name)
	if e != nil {
		return nil, e
	}
	m := &backupSession{mode: q.Op, owner: sessionOwner(s), group: g.Key, source: q.Name, other: q.Other, digest: digest}
	id := operationID()
	registered := false
	if q.Op == "compare" {
		if e = b.Validate(); e != nil {
			return nil, e
		}
		if q.Other != "" {
			other, _, e := c.readBackup(j, s, g.Key, q.Other)
			if e != nil {
				return nil, e
			}
			if e = other.Validate(); e != nil {
				return nil, e
			}
			m.diffs = model.CompareBackups(b.State, other.State)
		} else {
			live, e := c.snapshot(ctx, g.Key, "manual", s.User)
			if e != nil {
				return nil, e
			}
			m.diffs = model.CompareBackups(b.State, live.State)
		}
	} else {
		if g.ReadOnly {
			return nil, errors.New("管理对象只读")
		}
		current, e := c.snapshot(ctx, g.Key, "pre", s.User)
		if e != nil {
			return nil, e
		}
		base := current.State
		m.original = model.Hash(base)
		m.revision = base.Revision
		checked, e := json.Marshal(current)
		if e != nil {
			return nil, e
		}
		if e = j.checkSpace(uint64(len(checked))); e != nil {
			return nil, e
		}
		input := model.RecoveryInput{Backup: b, Scope: q.Scope}
		data, e := json.Marshal(input)
		if e != nil || len(data) > 20<<20 {
			return nil, errors.New("恢复输入超过 20 MB")
		}
		next, d, e := model.RecoveryPlan(base, input, g.Key, time.Now().Unix())
		if e != nil {
			return nil, e
		}
		if len(d.Changes) == 0 {
			return map[string]any{"same": true, "counts": d.Counts}, nil
		}
		m.diffs = d
		m.node = current.Meta.Backend
		node, _ := c.node(m.node)
		if err := c.restoreReady(ctx, g, d); err != nil {
			return nil, err
		}
		hash := bytesDigest(data)
		defer func() {
			if registered {
				return
			}
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			var out any
			_ = c.restoreCall(clean, node, recoveryRPC{Mode: "discard", ID: id, Actor: s.User, Hash: hash}, &out)
		}()
		req := recoveryRPC{Actor: s.User, ID: id, Expected: m.revision, Mode: "chunk", Hash: hash, Original: m.original}
		for off := 0; off < len(data); {
			end := min(len(data), off+(512<<10))
			req.Offset = off
			req.Data = data[off:end]
			var result struct{ Offset int }
			if e = c.restoreCall(ctx, node, req, &result); e != nil {
				return nil, e
			}
			if result.Offset != end {
				return nil, errors.New("上传进度不一致")
			}
			off = end
		}
		req.Mode = "preview"
		req.Offset = 0
		req.Data = nil
		var out struct {
			Token, Fingerprint, Target, Risk, Hash string
			Expires                                int64
			Count                                  int
		}
		if e = c.restoreCall(ctx, node, req, &out); e != nil {
			return nil, e
		}
		if out.Token == "" || out.Fingerprint == "" || out.Target != g.Label || out.Hash != model.Hash(next) || out.Risk != d.Risk || out.Count != len(d.Changes) {
			return nil, errors.New("控制器与主节点的预览不一致")
		}
		m.token = out.Token
		m.fingerprint = out.Fingerprint
		m.label = out.Target
		m.expires = out.Expires
		m.other = hash
	}
	if e = c.vault.put(id, m); e != nil {
		return nil, e
	}
	registered = true
	return map[string]any{"id": id, "summary": m.diffs, "total": len(m.diffs.Changes), "node": m.node, "target": m.label, "expected": m.revision, "backup_revision": b.State.Revision, "expires": m.expires}, nil
}
func (c *Controller) restoreReady(ctx context.Context, g managementGroup, d model.BackupDiff) error {
	if g.Master == "" || g.ReadOnly {
		return errors.New("没有可写主节点")
	}
	for _, name := range g.Members {
		st, e := c.liveNode(ctx, name)
		if e != nil || !sameManagementGroup(g, syncNode{Name: name, Status: st}) || st["backup_schema"] != float64(2) {
			return errors.New("节点不可用或不支持安全恢复 · " + name)
		}
		if st["storage_healthy"] == false || st["audit_error"] != nil || st["audit_cleanup_error"] != nil {
			return errors.New("节点存储或审计异常 · " + name)
		}
	}
	if d.Stats["policies"] != nil && !c.policyReport(ctx, g, policyProbe{Sync: true}, true).Ready {
		return errors.New("无法确认关联节点支持访问策略")
	}
	return nil
}
func (c *Controller) diffPage(q backupRequest, s session, key string) (any, error) {
	m, err := c.vault.lockJob(q, s, key)
	if err != nil {
		return nil, err
	}
	defer c.vault.release(q.ID, false)
	if m.mode != "preview" && m.mode != "compare" {
		return nil, errors.New("任务类型不匹配")
	}
	rows := []model.BackupChange{}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	for _, v := range m.diffs.Changes {
		if q.Module != "" && v.Module != q.Module || q.Action != "" && v.Op != q.Action || needle != "" && !strings.Contains(strings.ToLower(v.Label+" "+string(v.After)+" "+string(v.Before)), needle) {
			continue
		}
		rows = append(rows, v)
	}
	a, b := rangeBackup(q.Page, q.Size, len(rows))
	return map[string]any{"total": len(rows), "items": rows[a:b]}, nil
}

func (c *Controller) dropBackup(ctx context.Context, s session, key, id string) error {
	m, e := c.vault.lockJob(backupRequest{ID: id}, s, key)
	if e != nil {
		return e
	}
	defer c.vault.release(id, true)
	if m.mode == "preview" {
		if node, ok := c.node(m.node); ok {
			var out any
			_ = c.restoreCall(ctx, node, recoveryRPC{Mode: "discard", ID: id, Actor: s.User, Hash: m.other}, &out)
		}
	}
	return nil
}
func (j *backupJob) saveReceipt(rec restoreReceipt, pre *backupFile) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := j.state
	out := []restoreReceipt{rec}
	for _, v := range st.Receipts {
		if v.ID != rec.ID && (len(out) < 100 || v.pending()) {
			out = append(out, v)
		}
	}
	st.Receipts = out
	if pre != nil {
		st.Files = append([]backupFile{*pre}, st.Files...)
	}
	if e := j.commit(st); e != nil {
		return e
	}
	if rec.Result == "success" {
		if err := j.pruneKind("pre", time.Now()); err != nil {
			j.state.Warning = "恢复前备份清理失败 · " + err.Error()
		}
	}
	return nil
}
func (j *backupJob) getReceipt(id string) (restoreReceipt, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, v := range j.state.Receipts {
		if v.ID == id {
			return v, true
		}
	}
	return restoreReceipt{}, false
}
func (c *Controller) finishRecovery(ctx context.Context, j *backupJob, g managementGroup, q backupRequest, s session) (any, error) {
	if q.Op == "arm" {
		m, e := c.vault.lockJob(q, s, g.Key)
		if e != nil {
			return nil, e
		}
		defer c.vault.release(q.ID, false)
		if m.mode != "preview" || m.expires <= time.Now().Unix() || m.diffs.Risk == "high" && q.Confirm != m.label {
			return nil, errors.New("请核对确认名称及预览有效期")
		}
		m.armed = time.Now()
		return map[string]bool{"ok": true}, nil
	}
	if !j.start(false, time.Now()) {
		return nil, errors.New("备份任务繁忙或索引异常")
	}
	defer func() { j.mu.Lock(); j.running = false; j.mu.Unlock(); c.backupSignals(j) }()
	if rec, ok := j.getReceipt(q.ID); ok {
		if rec.Actor != s.User {
			return nil, errors.New("仅原操作者可查询回执")
		}
		if rec.pending() {
			n, e := c.backupTarget(ctx, g.Key)
			if e != nil {
				return nil, e
			}
			var response struct {
				Committed bool
				Revision  uint64
			}
			req := recoveryRPC{ID: q.ID, Actor: s.User, Mode: "result", Fingerprint: rec.Fingerprint}
			if e = c.restoreCall(ctx, n, req, &response); e != nil {
				return nil, e
			}
			if response.Committed {
				if rec.Result == "partial" {
					state, e := c.liveNode(ctx, n.Name)
					if e != nil || !haModern(state) || !haPublication(state) || response.Revision != rec.Revision || haNumber(state["published_revision"]) < rec.Revision {
						rec.Fingerprint = ""
						return rec, nil
					}
				}
				rec.Result = "success"
				rec.Revision = response.Revision
				if e = j.saveReceipt(rec, nil); e != nil {
					return nil, e
				}
				c.restoreNotice(g.Key)
				c.syncVersion.Add(1)
			}
		}
		rec.Fingerprint = ""
		return rec, nil
	}
	if q.Op != "apply" {
		return nil, errors.New("没有该操作的本地回执，未确认提交，请核对审计")
	}
	m, e := c.vault.lockJob(q, s, g.Key)
	if e != nil {
		return nil, e
	}
	defer c.vault.release(q.ID, false)
	if m.mode != "preview" || m.expires <= time.Now().Unix() || m.armed.IsZero() || time.Since(m.armed) < 3*time.Second || time.Since(m.armed) > 30*time.Second || m.diffs.Risk == "high" && q.Confirm != m.label || m.node != g.Master || g.Label != m.label {
		return nil, errors.New("预览失效、主节点变化或长按确认未完成")
	}
	m.armed = time.Time{}
	if _, digest, e := c.readBackup(j, s, g.Key, m.source); e != nil || digest != m.digest {
		return nil, errors.New("备份源发生变化，请重新预览")
	}
	if e = c.restoreReady(ctx, g, m.diffs); e != nil {
		return nil, e
	}
	current, e := c.snapshot(ctx, g.Key, "pre", s.User)
	if e != nil {
		return nil, e
	}
	if current.Meta.Backend != m.node || current.State.Revision != m.revision || model.Hash(current.State) != m.original {
		return nil, errors.New("主节点或数据已改变，请重新预览")
	}
	raw, e := json.Marshal(current)
	if e != nil {
		return nil, e
	}
	f, e := j.publish(raw, "pre", time.Unix(current.Meta.Created, 0), rand.Reader, "恢复前自动保存 · "+q.ID, false)
	if e != nil {
		return nil, fmt.Errorf("恢复前备份失败，已阻止提交：%w", e)
	}
	rec := restoreReceipt{ID: q.ID, Actor: s.User, Target: m.node, Pre: f.Name, Source: m.source, Result: "unknown", Fingerprint: m.fingerprint, At: time.Now().Unix()}
	if e = j.saveReceipt(rec, &f); e != nil {
		return nil, fmt.Errorf("安全备份登记失败，未提交：%w", e)
	}
	if _, e = j.readFile(f); e != nil {
		rec.Result = "failed"
		failure := errors.New("恢复前备份复核失败，未提交")
		c.backupLog(s, g.Key, "pre", f.Name, 1, failure)
		c.backupLog(s, g.Key, "restore", q.ID, 1, failure)
		if err := j.saveReceipt(rec, nil); err != nil {
			return nil, fmt.Errorf("%w，回执登记失败：%v", failure, err)
		}
		return nil, failure
	}
	c.backupLog(s, g.Key, "pre", f.Name, 1, nil)
	node, _ := c.node(m.node)
	req := recoveryRPC{ID: q.ID, Actor: s.User, Mode: "apply", Hash: m.other, Original: m.original, Expected: m.revision, Token: m.token, Pre: model.Hash(current.State), Confirm: q.Confirm, Fingerprint: m.fingerprint}
	var result struct{ Revision uint64 }
	start := time.Now()
	e = c.restoreCall(ctx, node, req, &result)
	if e == nil && result.Revision == m.revision+1 {
		rec.Revision = result.Revision
		rec.Result = "success"
		c.restoreNotice(g.Key)
		c.syncVersion.Add(1)
	} else {
		var known refusal
		var committed publicationPending
		if errors.As(e, &committed) && committed.revision == m.revision+1 {
			rec.Result = "partial"
			rec.Revision = committed.revision
			c.syncVersion.Add(1)
		} else if errors.As(e, &known) {
			rec.Result = "failed"
		}
	}
	op := newLocal(s, "backup", "backup.restore", m.source)
	op.Group = g.Key
	op.Node = m.node
	op.Request = q.ID
	op.Revision = rec.Revision
	op.Result = rec.Result
	op.Note = "恢复前备份 " + rec.Pre
	if rec.Result == "partial" {
		op.Note += " · 恢复已提交，解析发布待核对"
	}
	op.Count = len(m.diffs.Changes)
	ms := time.Since(start).Milliseconds()
	op.Duration = &ms
	c.recordLocal(op)
	if err := j.saveReceipt(rec, nil); err != nil {
		return nil, errors.New("请按操作 ID 核对恢复结果，回执保存异常")
	}
	rec.Fingerprint = ""
	if rec.Result == "failed" {
		return nil, e
	}
	return rec, nil
}

type publicationPending struct{ revision uint64 }

func (publicationPending) Error() string { return "业务提交成功，解析发布待核对" }
func (r restoreReceipt) pending() bool   { return r.Result == "unknown" || r.Result == "partial" }

type refusal string

func (e refusal) Error() string { return string(e) }
func (c *Controller) restoreNotice(key string) {
	c.metricsMu.Lock()
	c.event("控制器 · "+key, "backup_restored", nil)
	c.metricsMu.Unlock()
	c.flushEvents()
}
