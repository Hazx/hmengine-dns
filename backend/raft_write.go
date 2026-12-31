// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
	"net/http"
	"time"
)

type requestHashKey struct{}

func operationHash(r *http.Request, body []byte) string {
	h := sha256.New()
	h.Write([]byte(r.URL.Path + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
func (b *Backend) operationReceipt(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID, Actor string
		Hash      string `json:"request_hash"`
	}
	if err := platform.Decode(w, r, &q); err != nil || q.ID == "" || q.Actor == "" || q.Hash != "" && len(q.Hash) != 64 {
		platform.Error(w, 400, errors.New("操作回执参数不完整"))
		return
	}
	if b.Raft != nil {
		if err := b.verifyPrimary(r.Context()); err != nil {
			platform.Error(w, 503, err)
			return
		}
	}
	if reason := b.writeReason(); b.pair != nil && reason != "" {
		platform.Error(w, 409, errors.New(reason))
		return
	}
	rev, ok, err := b.Store.CheckReceipt(r.Context(), q.ID, q.Actor, q.Hash)
	if errors.Is(err, store.ErrReceiptEvidence) {
		platform.JSON(w, 200, map[string]any{"id": q.ID, "found": false, "result": "unknown", "message": err.Error()})
		return
	}
	if err != nil {
		code := 503
		if errors.Is(err, store.ErrReceiptConflict) {
			code = 409
		}
		platform.Error(w, code, err)
		return
	}
	state, msg := "unknown", "尚无可确认的提交回执，请保留原操作 ID 核对"
	if ok {
		state, msg = "success", "已确认业务提交"
	}
	platform.JSON(w, 200, map[string]any{"id": q.ID, "found": ok, "revision": rev, "result": state, "message": msg, "matched": q.Hash != "" && ok})
}

func (b *Backend) verifyPrimary(parent context.Context) error { return b.checkPrimary(parent, true) }
func (b *Backend) checkPrimary(parent context.Context, barrier bool) error {
	if b.Raft == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	term := b.Raft.CurrentTerm()
	if b.Raft.State() != raft.Leader || !b.Store.Healthy.Load() {
		return errors.New("节点当前不具备主节点资格")
	}
	// 限制核对任务，调用者放弃等待时不复用一个 Future。
	select {
	case b.ha.checks <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-b.stop:
		return raft.ErrRaftShutdown
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-b.ha.checks }()
		err := b.Raft.VerifyLeader().Error()
		if err == nil && barrier {
			err = b.Raft.Barrier(time.Second).Error()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-b.stop:
		return raft.ErrRaftShutdown
	}
	b.refreshConfig()
	if b.Raft.State() != raft.Leader || term != b.Raft.CurrentTerm() || !b.committedMember() || !b.Store.Healthy.Load() {
		return errors.New("领导权或成员身份已经变化")
	}
	b.ha.majority.Store(&confirmation{term, time.Now()})
	b.confirmReplica()
	return nil
}

type writeReply struct {
	status int
	data   any
}

func uncertain(id string) writeReply {
	return writeReply{http.StatusServiceUnavailable, map[string]any{"id": id, "result": "unknown", "error": "提交结果待核对，请保留原操作 ID，不能重复发起新操作"}}
}

// 等待者可超时退出。已入队的事务只由唯一后台任务继续处理，直到明确完成或失主。
func (b *Backend) submitRaft(parent context.Context, c store.Command) (int, any) {
	ctx, cancel := context.WithTimeout(parent, b.Config.Cluster.WriteTimeout)
	defer cancel()
	select {
	case b.ha.busy <- struct{}{}:
	case <-ctx.Done():
		return 503, errors.New("等待提交超时，未提交")
	case <-b.stop:
		return 503, raft.ErrRaftShutdown
	}
	ch := make(chan writeReply, 1)
	go func() {
		defer func() { <-b.ha.busy }()
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		ch <- b.raftWrite(ctx, c)
	}()
	select {
	case r := <-ch:
		return r.status, r.data
	case <-ctx.Done():
	case <-b.stop:
	}
	r := uncertain(c.ID)
	return r.status, r.data
}

func (b *Backend) raftWrite(ctx context.Context, c store.Command) writeReply {
	if b.Raft.State() != raft.Leader {
		name, api := b.leader()
		return writeReply{409, map[string]string{"error": "not_master", "master": name, "master_api": api}}
	}
	if err := b.verifyPrimary(ctx); err != nil {
		return writeReply{503, err}
	}
	if existing, err := b.Store.Admission(c); err != nil {
		return writeReply{503, err}
	} else if existing != nil {
		if existing.Error != "" {
			return writeReply{409, existing}
		}
		return writeReply{200, existing}
	}
	term := b.Raft.CurrentTerm()
	frames, err := b.Store.RaftCommands(c, b.modernRaft())
	if err != nil {
		return writeReply{409, err}
	}
	started := time.Now()
	var size int64
	var result store.Result
	for i, frame := range frames {
		until, _ := ctx.Deadline()
		budget := time.Until(until)
		if ctx.Err() != nil || budget <= 0 || b.Raft.State() != raft.Leader || term != b.Raft.CurrentTerm() {
			if i == 0 {
				return writeReply{503, errors.New("提交前时限或领导权已变化")}
			}
			return uncertain(c.ID)
		}
		size += int64(len(frame))
		future := b.Raft.Apply(frame, budget)
		if err = future.Error(); err != nil {
			if i == 0 && (errors.Is(err, raft.ErrEnqueueTimeout) || errors.Is(err, raft.ErrNotLeader)) {
				return writeReply{503, err}
			}
			return uncertain(c.ID)
		}
		var ok bool
		result, ok = future.Response().(store.Result)
		if !ok || !b.Store.Healthy.Load() {
			return uncertain(c.ID)
		}
		if result.Error != "" {
			return writeReply{409, result}
		}
	}
	b.ha.lastWriteBytes.Store(size)
	b.ha.lastWriteUS.Store(time.Since(started).Microseconds())
	if result.Revision != c.Expected+1 {
		return uncertain(c.ID)
	}
	if b.Engine.State().Revision != b.Store.State.Load().Revision {
		b.publish()
	}
	if b.Engine.LoadError() != "" {
		return writeReply{503, publicationError(c.ID, result.Revision)}
	}
	return writeReply{200, result}
}
func publicationError(id string, rev uint64) map[string]any {
	return map[string]any{"result": "partial", "committed": true, "id": id, "revision": rev, "error": "已提交，解析索引发布失败，请核对节点状态并刷新，切勿重复提交"}
}
