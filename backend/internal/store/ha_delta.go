// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"hmengine-dns/backend/internal/model"
)

// StatePatch 描述规范化业务数据的连续替换范围。版本字段独立存储，避免版本
// 变化导致前段的大列表全部重传。前后摘要覆盖版本、所有业务字段以及列表顺序。
type StatePatch struct {
	Schema      int    `json:"schema"`
	Prefix      int    `json:"prefix"`
	Suffix      int    `json:"suffix"`
	Data        []byte `json:"data"`
	Size        int    `json:"size"`
	Compressed  bool   `json:"compressed,omitempty"`
	DNSRevision uint64 `json:"dns_revision"`
}

const (
	stateLimit   = 8 << 20
	commandLimit = 32 << 20
	normalLimit  = (8 << 20) - 4096
)

func digest(raw []byte) string {
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}
func stateBody(st model.State) ([]byte, error) {
	st.Revision, st.DNSRevision = 0, 0
	return json.Marshal(st)
}
func deltaEntry(old *model.State, entry ReplicaEntry) (ReplicaEntry, error) {
	from, err := stateBody(*old)
	if err != nil {
		return ReplicaEntry{}, err
	}
	to, err := stateBody(entry.State)
	if err != nil {
		return ReplicaEntry{}, err
	}
	if len(to) > stateLimit {
		return ReplicaEntry{}, errReplicaTooLarge
	}
	a, b := 0, 0
	n := min(len(from), len(to))
	for a < n && from[a] == to[a] {
		a++
	}
	for b < n-a && from[len(from)-1-b] == to[len(to)-1-b] {
		b++
	}
	data := to[a : len(to)-b]
	patch := &StatePatch{Schema: 2, Prefix: a, Suffix: b, DNSRevision: entry.State.DNSRevision, Data: data, Size: len(data)}
	if len(data) > 2048 {
		var out bytes.Buffer
		w, e := flate.NewWriter(&out, flate.BestSpeed)
		if e != nil {
			return ReplicaEntry{}, e
		}
		if _, e = w.Write(data); e != nil {
			return ReplicaEntry{}, e
		}
		if e = w.Close(); e != nil {
			return ReplicaEntry{}, e
		}
		if out.Len() < len(data) {
			patch.Compressed = true
			patch.Data = out.Bytes()
		}
	}
	entry.State = model.State{}
	entry.Patch = patch
	return entry, nil
}
func (entry ReplicaEntry) Revision() uint64 {
	if entry.Patch != nil {
		return entry.Operation.Revision
	}
	return entry.State.Revision
}
func (entry *ReplicaEntry) expand(old *model.State) error {
	p := entry.Patch
	if p == nil {
		return nil
	}
	if p.Schema != 2 || p.Size < 0 || p.Size > stateLimit || p.Prefix < 0 || p.Suffix < 0 || len(p.Data) > stateLimit {
		return errors.New("复制变更格式或长度无效")
	}
	src, err := stateBody(*old)
	if err != nil {
		return err
	}
	if p.Prefix > len(src) || p.Suffix > len(src)-p.Prefix || p.Prefix+p.Suffix+p.Size > stateLimit {
		return errors.New("复制变更范围错误")
	}
	data := p.Data
	if p.Compressed {
		z := flate.NewReader(bytes.NewReader(data))
		defer z.Close()
		if data, err = io.ReadAll(io.LimitReader(z, int64(p.Size)+1)); err != nil {
			return err
		}
	}
	if len(data) != p.Size {
		return errors.New("复制变更长度与清单不符")
	}
	body := make([]byte, 0, p.Size+p.Prefix+p.Suffix)
	body = append(body, src[:p.Prefix]...)
	body = append(body, data...)
	body = append(body, src[len(src)-p.Suffix:]...)
	var next model.State
	if err = json.Unmarshal(body, &next); err != nil {
		return err
	}
	next.Revision = entry.Operation.Revision
	next.DNSRevision = p.DNSRevision
	entry.State, entry.Patch = next, nil
	return nil
}
func replicaBytes(old *model.State, entry ReplicaEntry) ([]byte, error) {
	// 先保留旧协议的容量准入，避免滚动升级中旧节点无法接收。
	full, err := encodeReplicaEntry(entry)
	if err != nil {
		return nil, err
	}
	delta, err := deltaEntry(old, entry)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return nil, err
	}
	if len(raw) < len(full) {
		return raw, nil
	}
	return full, nil
}
func expandChange(old *model.State, entry *ReplicaEntry) (string, error) {
	if entry.Revision() != old.Revision+1 || entry.Before != model.Hash(*old) {
		return "", errors.New("复制日志不连续或前置摘要不匹配")
	}
	if err := entry.expand(old); err != nil {
		return "", err
	}
	if entry.After != model.Hash(entry.State) {
		return "", errors.New("复制结果摘要不匹配")
	}
	if err := model.Normalize(&entry.State); err != nil {
		return "", err
	}
	if entry.After != model.Hash(entry.State) {
		return "", errors.New("复制数据未规范化")
	}
	var ev struct {
		ID, Actor, Result string
		Revision          uint64
	}
	if err := json.Unmarshal(entry.Event, &ev); err != nil {
		return "", err
	}
	if ev.ID == "" || ev.ID != entry.Operation.ID || ev.Revision != entry.State.Revision || entry.Operation.Revision != entry.State.Revision || len(entry.Operation.Hash) != 64 || ev.Actor == "" || ev.Result != "success" {
		return "", fmt.Errorf("复制审计或回执与业务版本 %d 不匹配", entry.State.Revision)
	}
	return ev.Actor, nil
}
