// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

// 旧节点严格拒绝未知字段。探测请求始终使用公共字段，能力以签名应答为准。
func (s pairStatus) legacy() pairStatus {
	s.pairExtra = pairExtra{}
	if s.Phase == "done" || s.Phase == "cancelled" {
		s.Task = nil
		s.Phase = ""
	}
	return s
}

func (m pairMeta) busy() bool   { return m.Task != nil && m.Phase != "done" && m.Phase != "cancelled" }
func (s pairStatus) busy() bool { return s.Task != nil && s.Phase != "done" && s.Phase != "cancelled" }
func pairSignal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (b *Backend) pairDNSReady() bool { return b.pair == nil || b.pair.dnsReady.Load() }
func (b *Backend) refreshPairDNSLocked() {
	p := b.pair
	p.dnsReady.Store(p.meta.Confirmed && !p.meta.Diverged && p.sync != "conflict" && !p.meta.busy() && !p.meta.Awaiting)
}

// 此函数在业务事务提交前调用，不能获取 SQLite 连接、存储锁或发起网络请求。
func (b *Backend) pairCommitGuardLocked() error {
	if reason := b.pairWriteReasonLocked(); reason != "" {
		return errors.New(reason)
	}
	return nil
}
func (b *Backend) pairCommittedLocked() {
	p := b.pair
	if p.pendingSince == 0 {
		p.pendingSince = time.Now().Unix()
	}
	p.sync = "syncing"
	b.pairDebtLocked()
	b.pairStatusLocked()
	pairSignal(p.probeWake)
}
func (b *Backend) pairDebtLocked() (uint64, int64, bool, bool) {
	p := b.pair
	st := b.Store.State.Load()
	if p.meta.Primary != b.Config.Name {
		return p.observed.Pending, p.observed.PendingSeconds, p.observed.Warning, p.observed.Protected
	}
	pending := st.Revision - min(st.Revision, p.meta.Checkpoint)
	var delay int64
	var age time.Duration
	if pending > 0 && p.pendingSince != 0 {
		delay = max(int64(0), time.Now().Unix()-p.pendingSince)
		age = time.Duration(delay) * time.Second
	}
	cfg := b.Config.Cluster
	if pending >= uint64(cfg.MaxPending) || age >= cfg.MaxDelay {
		p.protected = true
	}
	return pending, delay, pending >= uint64(cfg.WarningEntries) || age >= cfg.WarningTime, p.protected
}
func (b *Backend) pairExtraLocked() pairExtra {
	p := b.pair
	_, seconds, warn, held := b.pairDebtLocked()
	m := p.meta
	ext := pairExtra{
		Schema: 2, Instance: b.ha.identity.Instance, PendingSeconds: seconds, Warning: warn, Protected: held, OldestPending: p.pendingSince,
		LastReplication: m.LastReplication, ProbeError: p.err, ReplicationError: p.replicationErr, SyncMethod: p.method,
		Checkpoint: m.Checkpoint, CheckpointHash: m.CheckpointHash, ReceiptHash: b.Store.ReceiptDigest(),
		LastSnapshot: m.LastSnapshot, SnapshotBytes: m.SnapshotBytes,
		LogEntries: p.logEntries, LogBytes: p.logBytes, TransferBytes: p.transferBytes.Load(), TransferTotal: p.transferTotal.Load(),
		TaskError: m.TaskError, Diverged: m.Diverged, Unhealthy: !b.Store.Healthy.Load(),
	}
	if p.meta.Primary != b.Config.Name {
		ext.OldestPending = p.observed.OldestPending
	}
	if proof := p.evidence.Load(); proof != nil && !proof.lastOK.IsZero() {
		ext.LastProbe = proof.lastOK.Unix()
	}
	if m.Task != nil {
		ext.TaskFingerprint = model.Hash(m.Task)
		ext.CanCancel = (m.Phase == "prepared" || m.Phase == "preparing") && (b.Config.Name < p.peer.ID || p.observed.Phase == "prepared" || p.observed.Phase == "preparing")
		ext.CanResume = m.busy() && m.Phase != "aborting" || m.Awaiting
	}
	return ext
}

// 网络探测不持有或等待写锁。每次只发布一份不可变证据，角色核对和检查点落盘
// 由独立工作线程串行处理。曾越过失联阈值的事实不会被后续成功探测掩盖。
type pairEvidence struct {
	seq, epoch, interrupted   uint64
	started, received, lastOK time.Time
	peer                      pairStatus
	failure                   string
	invalid                   bool
}

func (b *Backend) contactFresh(e *pairEvidence, now time.Time) bool {
	return e != nil && e.epoch == b.pair.frozen.Load() && !e.lastOK.IsZero() && now.Sub(e.lastOK) < b.Config.Cluster.FailureTimeout
}
func (b *Backend) pairProbeLoop() {
	defer b.workers.Done()
	p := b.pair
	t := time.NewTicker(b.Config.Cluster.ProbeInterval)
	defer t.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-t.C:
		case <-p.probeWake:
		}
		b.probeTransport()
		pairSignal(p.verifyWake)
	}
}
func (b *Backend) verifyProbeLoop() {
	defer b.workers.Done()
	for {
		select {
		case <-b.pair.ctx.Done():
			return
		case <-b.pair.verifyWake:
			b.verifyProbe()
		}
	}
}
func (b *Backend) pairProbe() {
	b.probeTransport()
	b.verifyProbe()
}
func (b *Backend) probeTransport() {
	p := b.pair
	proof := pairEvidence{seq: p.probeSeq.Add(1), epoch: p.frozen.Load(), started: time.Now()}
	local := p.recent.Load()
	if local == nil {
		return
	}
	err := b.pairCall(p.ctx, "POST", "/api/ha/probe", *local, &proof.peer)
	proof.received = time.Now()
	if err != nil {
		var remote *pairHTTPError
		code := platform.ErrorCode(err)
		proof.invalid = code == "IDENTITY_MISMATCH" || code == "CLUSTER_MISMATCH" || errors.As(err, &remote) && (remote.Reason == "IDENTITY_MISMATCH" || remote.Reason == "CLUSTER_MISMATCH")
		proof.failure = err.Error()
	} else if !b.validPeer(proof.peer) {
		proof.invalid = true
		proof.failure = "主备身份不匹配"
	}
	b.recordProbe(proof, *local)
}
func (b *Backend) recordProbe(proof pairEvidence, local pairStatus) {
	p := b.pair
	for {
		old := p.evidence.Load()
		if p.ctx.Err() != nil || proof.epoch != p.frozen.Load() || old != nil && old.seq >= proof.seq {
			return
		}
		if old != nil {
			proof.interrupted = old.interrupted
			proof.lastOK = old.lastOK
		}
		if !b.contactFresh(old, proof.received) || proof.invalid {
			proof.interrupted = proof.seq
		}
		if proof.failure == "" {
			peer := proof.peer
			proof.lastOK = proof.received
			if !peer.Connected || peer.Unhealthy || peer.Diverged || peer.busy() || peer.Generation != local.Generation || peer.Primary != local.Primary {
				proof.interrupted = proof.seq
			}
			if !peer.Applying && local.Primary == local.Name && (peer.Revision > local.Revision || peer.Revision == local.Revision && (peer.Hash != local.Hash || peer.Schema >= 2 && peer.ReceiptHash != local.ReceiptHash)) {
				proof.interrupted = proof.seq
			}
		} else if old == nil || old.epoch != proof.epoch {
			proof.lastOK = time.Time{}
		}
		if p.evidence.CompareAndSwap(old, &proof) {
			return
		}
	}
}
func (b *Backend) verifyProbe() {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	evidence := p.evidence.Load()
	if evidence == nil || evidence.epoch != p.frozen.Load() || p.ctx.Err() != nil || evidence.seq <= p.verifiedSeq {
		return
	}
	defer func() { b.refreshPairDNSLocked(); b.pairStatusLocked() }()
	if evidence.interrupted > p.verifiedSeq {
		p.ready = false
	}
	p.verifiedSeq = evidence.seq
	p.err = evidence.failure
	if evidence.invalid {
		p.sync = "conflict"
		p.ready = false
		return
	}
	if p.err != "" || !b.contactFresh(evidence, time.Now()) {
		if !b.contactFresh(evidence, time.Now()) {
			p.ready = false
		}
		return
	}
	peer, received := evidence.peer, evidence.received
	if peer.Applying || evidence.started.Before(p.observedAt) {
		return
	}
	p.chunkProof.Store(peer.Instance != "")
	p.observed, p.observedAt = peer, received
	if !peer.Connected {
		p.ready = false
	}
	if p.meta.busy() || peer.busy() {
		p.ready = false
		p.sync = "switching"
		return
	}
	if p.meta.Generation != peer.Generation || p.meta.Primary != peer.Primary || peer.Diverged || p.meta.Diverged {
		p.ready = false
		p.sync = "conflict"
		return
	}
	if peer.Unhealthy {
		p.ready = false
		p.sync = "error"
		p.err = "对端业务存储异常"
		return
	}
	if p.meta.Awaiting {
		if p.meta.Task == nil || peer.Task == nil || peer.Phase != "done" || peer.TaskFingerprint != model.Hash(p.meta.Task) || peer.Revision < p.meta.Task.Revision || peer.Revision == p.meta.Task.Revision && (peer.Hash != p.meta.Task.ResultHash || peer.ReceiptHash != p.meta.Task.ReceiptHash) {
			p.ready = false
			p.sync = "switching"
			return
		}
		if err := b.completePairLocked(); err != nil {
			p.ready = false
			p.sync = "switching"
			p.replicationErr = err.Error()
			return
		}
	}
	st := b.Store.State.Load()
	digest := b.Store.Digest(st)
	if peer.Revision == st.Revision {
		if peer.Hash != digest || peer.Schema >= 2 && peer.ReceiptHash != b.Store.ReceiptDigest() {
			p.ready = false
			p.sync = "conflict"
			p.replicationErr = "相同业务版本存在不同数据或操作历史"
			return
		}
		if err := b.acknowledgeLocked(st.Revision, digest, 0); err != nil {
			p.ready = false
			p.replicationErr = err.Error()
			p.sync = "error"
			return
		}
		if e := b.rememberPeerLocked(peer.Instance); e != nil {
			p.ready = false
			p.sync = "error"
			p.replicationErr = "持久化对端实例身份失败"
			return
		}
		if !p.meta.Confirmed {
			m := p.meta
			m.Confirmed = true
			if err := b.savePairMetaLocked(m); err != nil {
				p.ready = false
				p.sync = "error"
				p.replicationErr = err.Error()
				return
			}
		}
		p.sync = "synced"
		p.ready = peer.Connected
		p.lastSync = received
		p.protected = false
		p.pendingSince = 0
		p.replicationErr = ""
		p.method = ""
		return
	}
	if p.meta.Primary != b.Config.Name {
		p.ready = false
		if peer.Sync == "conflict" {
			p.sync = "conflict"
		} else {
			p.sync = "syncing"
		}
		return
	}
	if peer.Revision > st.Revision {
		p.ready = false
	}
	if p.sync != "conflict" {
		p.sync = "syncing"
	}
	b.wakePair()
}

func (b *Backend) savePairMetaLocked(m pairMeta) error {
	if err := b.Store.SaveReplicaMeta(m); err != nil {
		return err
	}
	b.pair.meta = m
	return nil
}

// 每次收到经核对的确认即推进最近检查点。保留少量较旧确认，以识别经短时备份恢复的节点。
func (b *Backend) acknowledgeLocked(revision uint64, hash string, snapshot int64) error {
	p := b.pair
	m := p.meta
	if revision < m.Checkpoint {
		return errors.New("复制确认版本回退")
	}
	if revision == m.Checkpoint {
		if m.CheckpointHash != hash {
			return errors.New("相同版本检查点摘要不符")
		}
		return nil
	}
	m.Checkpoints = append(append([]pairPoint{}, m.Checkpoints...), pairPoint{Revision: m.Checkpoint, Hash: m.CheckpointHash})
	if len(m.Checkpoints) > 64 {
		m.Checkpoints = m.Checkpoints[len(m.Checkpoints)-64:]
	}
	m.Checkpoint, m.CheckpointHash = revision, hash
	m.LastReplication = time.Now().Unix()
	if snapshot > 0 {
		m.LastSnapshot = m.LastReplication
		m.SnapshotBytes = snapshot
	}
	if err := b.savePairMetaLocked(m); err != nil {
		return err
	}
	if b.Store.State.Load().Revision <= revision {
		p.pendingSince = 0
		return nil
	}
	if oldest, err := b.Store.ReplicaOldest(revision); err == nil && oldest > 0 {
		p.pendingSince = oldest
	} else if err != nil {
		return err
	}
	return nil
}

func (b *Backend) pairStatisticsLoop() {
	defer b.workers.Done()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		n, size, err := b.Store.ReplicaStats()
		if err == nil {
			b.writeMu.Lock()
			b.pair.logEntries, b.pair.logBytes = n, size
			b.writeMu.Unlock()
		}
		b.prunePairTransfers()
		select {
		case <-b.pair.ctx.Done():
			return
		case <-t.C:
		}
	}
}
