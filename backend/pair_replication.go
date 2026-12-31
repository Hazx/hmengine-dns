// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

var errPairHistory = errors.New("无法证明共同历史，需要人工恢复")
var errPairChanged = errors.New("复制身份、角色或基础数据已变化")

func (b *Backend) pairReplicaLoop() {
	defer b.workers.Done()
	p := b.pair
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-p.wake:
		}
		b.pairReplicate()
	}
}
func (b *Backend) pairReplicate() {
	b.writeMu.Lock()
	p := b.pair
	if !b.pairConnectedLocked() || p.meta.busy() || p.meta.Awaiting || p.observed.busy() || p.meta.Diverged || p.observed.Diverged || p.meta.Primary != b.Config.Name || p.observed.Primary != p.meta.Primary || p.observed.Generation != p.meta.Generation || !b.validPeer(p.observed) || !b.Store.Healthy.Load() || p.observed.Unhealthy {
		b.writeMu.Unlock()
		return
	}
	local, peer, epoch := b.pairStatusLocked(), p.observed, p.frozen.Load()
	if local.Revision == peer.Revision {
		b.writeMu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, b.Config.Cluster.TransferTimeout)
	p.workCancel = cancel
	b.writeMu.Unlock()
	defer cancel()

	var ack pairStatus
	var request pairSync
	var err error
	reverse := peer.Revision > local.Revision
	if reverse {
		out := local
		if peer.Instance == "" {
			out.Instance = ""
		}
		if peer.Schema < 2 {
			out = local.legacy()
		}
		err = b.pairCall(ctx, "POST", "/api/ha/catchup", out, &request)
		if err == nil {
			err = b.receiveTransfer(ctx, &request)
		}
		if err == nil {
			err = b.applySync(request, true, epoch)
			ack = request.Sender
		}
	} else {
		request, err = b.buildSync(local, peer)
		defer b.releasePairTransfer(request.Transfer)
		defer b.releasePairTransfer(request.Large)
		if err == nil {
			b.writeMu.Lock()
			p.method = request.method()
			b.writeMu.Unlock()
			err = b.pairCall(ctx, "POST", "/api/ha/sync", request, &ack)
		}
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p.workCancel = nil
	if p.frozen.Load() != epoch || p.meta.busy() || p.meta.Generation != local.Generation {
		return
	}
	defer b.refreshPairDNSLocked()
	if err != nil {
		p.replicationErr = err.Error()
		var remote *pairHTTPError
		if errors.Is(err, errPairHistory) || errors.As(err, &remote) && remote.Code == 409 && remote.Reason == "HISTORY_CONFLICT" {
			// 探测已向前推进时，过时请求的分叉结论不能覆盖后续探测。
			if p.observed.Revision == peer.Revision && p.observed.Hash == peer.Hash {
				p.ready = false
				p.sync = "conflict"
			}
		}
		return
	}
	if !b.validPeer(ack) || ack.Generation != local.Generation || ack.Primary != local.Primary || ack.busy() {
		p.ready = false
		p.replicationErr = errPairChanged.Error()
		return
	}
	if !reverse {
		revision, digest := request.last()
		if ack.Revision != revision || ack.Hash != digest {
			p.ready = false
			p.replicationErr = "对端确认位置与已发送数据不符"
			return
		}
		if err = b.acknowledgeLocked(revision, digest, request.snapshotSize()); err != nil {
			p.ready = false
			p.replicationErr = err.Error()
			return
		}
	}
	p.observed, p.observedAt = ack, time.Now()
	p.replicationErr = ""
	if ack.Revision != b.Store.State.Load().Revision {
		b.wakePair()
	} else {
		pairSignal(p.probeWake)
	}
}

func (v pairSync) method() string {
	if v.Transfer != nil || v.Snapshot != nil {
		return "snapshot"
	}
	if v.Large != nil {
		return "chunked"
	}
	return "log"
}
func (v pairSync) snapshotSize() int64 {
	if v.Transfer != nil {
		return int64(v.Transfer.Size)
	}
	return 0
}
func (v pairSync) last() (uint64, string) {
	if len(v.Batch) > 0 {
		r := v.Batch[len(v.Batch)-1]
		return r.Revision(), r.After
	}
	if v.Entry != nil {
		return v.Entry.Revision(), v.Entry.After
	}
	return v.Sender.Revision, v.Sender.Hash
}

// 同修订的不同摘要绝不走自动安装。历史确认只证明较早位置可以前进。
func (b *Backend) pairProof(peer pairStatus) (bool, error) {
	if h, e := b.Store.ReplicaHash(peer.Revision); e != nil {
		return false, e
	} else if h != "" {
		return h == peer.Hash, nil
	}
	b.writeMu.Lock()
	m := b.pair.meta
	b.writeMu.Unlock()
	if m.Checkpoint == peer.Revision {
		return m.CheckpointHash == peer.Hash, nil
	}
	for _, v := range m.Checkpoints {
		if v.Revision == peer.Revision {
			return v.Hash == peer.Hash, nil
		}
	}
	return false, nil
}
func (b *Backend) buildSync(local, peer pairStatus) (pairSync, error) {
	v := pairSync{Sender: local, Before: peer.Hash}
	if local.Revision <= peer.Revision {
		return v, errPairChanged
	}
	if peer.Instance == "" {
		v.Sender.Instance = ""
	}
	next := b.Store.ReplicaNextV2
	if peer.Schema < 2 {
		v.Sender = local.legacy()
		next = b.Store.ReplicaNext
	}
	entry, err := next(peer.Revision, peer.Hash)
	if err != nil {
		return v, err
	}
	if entry == nil {
		ok, e := b.pairProof(peer)
		if e != nil {
			return v, e
		}
		if !ok {
			return v, errPairHistory
		}
		manifest, e := b.createPairTransferLocked(replicaSource(local.Hash))
		v.Transfer = &manifest
		return v, e
	}
	v.Entry = entry
	if entry.Chunked {
		err = b.packRestoreLocked(&v)
		return v, err
	}
	if peer.Schema >= 2 && entry.Revision() < local.Revision {
		// 多条小日志共用一次请求，各条仍按提交顺序持久化。大日志单独分块。
		raw, e := json.Marshal(entry)
		if e != nil {
			return v, e
		}
		used := len(raw)
		batch := []store.ReplicaEntry{*entry}
		for len(batch) < 16 && used < 4<<20 {
			last := batch[len(batch)-1]
			if last.Revision() >= local.Revision {
				break
			}
			item, e := next(last.Revision(), last.After)
			if e != nil {
				return v, e
			}
			if item == nil || item.Chunked {
				break
			}
			encoded, e := json.Marshal(item)
			if e != nil {
				return v, e
			}
			used += len(encoded)
			if used > 4<<20 {
				break
			}
			batch = append(batch, *item)
		}
		if len(batch) > 1 {
			v.Batch = batch
			v.Entry = nil
		}
	}
	return v, nil
}
func (b *Backend) serveCatchup(w http.ResponseWriter, r *http.Request) {
	var peer pairStatus
	if e := platform.Decode(w, r, &peer); e != nil {
		platform.Error(w, 400, e)
		return
	}
	b.writeMu.Lock()
	local := b.pairStatusLocked()
	b.writeMu.Unlock()
	if !b.validPeer(peer) || peer.Primary != local.Primary || peer.Generation != local.Generation || peer.Name != local.Primary || local.busy() || peer.busy() || local.Diverged || local.Unhealthy {
		pairReplyError(w, errPairChanged)
		return
	}
	v, e := b.buildSync(local, peer)
	if e != nil {
		pairReplyError(w, e)
		return
	}
	platform.JSON(w, 200, v)
}
func (b *Backend) receiveTransfer(ctx context.Context, v *pairSync) error {
	if !b.validPeer(v.Sender) || v.Sender.busy() {
		return errPairChanged
	}
	if len(v.Batch) > 16 || len(v.Batch) > 0 && (v.Entry != nil || v.Transfer != nil || v.Large != nil || v.Snapshot != nil) {
		return errors.New("复制批次无效")
	}
	if e := b.readRestoreEntry(ctx, v); e != nil {
		return e
	}
	if v.Transfer != nil {
		if v.Snapshot != nil || v.Entry != nil {
			return errors.New("快照传输字段冲突")
		}
		d, e := b.readPairTransfer(ctx, *v.Transfer)
		if e != nil {
			return e
		}
		v.Snapshot = &d
	}
	return nil
}

func (b *Backend) receivePairSync(w http.ResponseWriter, r *http.Request) {
	var v pairSync
	if err := platform.Decode(w, r, &v); err != nil {
		platform.Error(w, 400, err)
		return
	}
	b.writeMu.Lock()
	epoch := b.pair.frozen.Load()
	b.pair.method = v.method()
	b.writeMu.Unlock()
	if err := b.receiveTransfer(r.Context(), &v); err != nil {
		pairReplyError(w, err)
		return
	}
	if err := b.applySync(v, false, epoch); err != nil {
		pairReplyError(w, err)
		return
	}
	b.writeMu.Lock()
	ack := b.pairStatusLocked()
	b.writeMu.Unlock()
	platform.JSON(w, 200, ack)
}

func (b *Backend) applySync(v pairSync, reverse bool, epoch uint64) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	p := b.pair
	st := b.Store.State.Load()
	primary := v.Sender.Name
	if reverse {
		primary = b.Config.Name
	}
	if p.frozen.Load() != epoch || !b.validPeer(v.Sender) || p.meta.busy() || p.meta.Awaiting || p.meta.Diverged || v.Sender.busy() || v.Sender.Primary != primary || p.meta.Primary != primary || p.meta.Generation != v.Sender.Generation || v.Before != b.Store.Digest(st) || v.Sender.Revision <= st.Revision || !b.Store.Healthy.Load() {
		return errPairChanged
	}
	p.method = v.method()
	changed := false
	defer func() {
		if changed {
			b.publish()
			pairSignal(p.probeWake)
		}
	}()
	if v.Snapshot != nil {
		data := v.Snapshot
		if len(v.Batch) > 0 || v.Entry != nil || data.State.Revision != v.Sender.Revision || model.Hash(data.State) != v.Sender.Hash {
			return errPairChanged
		}
		if v.Sender.Schema >= 2 && store.SnapshotReceiptDigest(*data) != v.Sender.ReceiptHash {
			return errors.New("主备快照与对端回执摘要不符")
		}
		if err := b.Store.CheckPrefix(*data, st.Revision); err != nil {
			return err
		}
		if err := b.Store.InstallReplica(*data, nil); err != nil {
			return err
		}
		changed = true
		return b.acknowledgeLocked(data.State.Revision, v.Sender.Hash, v.snapshotSize())
	}
	entries := v.Batch
	if v.Entry != nil {
		entries = []store.ReplicaEntry{*v.Entry}
	}
	if len(entries) == 0 {
		return errors.New("复制请求缺少日志或快照")
	}
	for _, entry := range entries {
		if entry.Revision() > v.Sender.Revision || entry.Revision() == v.Sender.Revision && entry.After != v.Sender.Hash {
			return errPairChanged
		}
		if err := b.Store.ApplyReplica(entry); err != nil {
			return err
		}
		changed = true
		if err := b.acknowledgeLocked(entry.Revision(), entry.After, 0); err != nil {
			return err
		}
	}
	return nil
}
