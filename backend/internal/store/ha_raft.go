// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"compress/flate"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
)

const (
	frameMagic   = "HDNS\x02"
	frameHeader  = len(frameMagic) + 1 + 2 + 2 + 4 + 64
	chunkPayload = (256 << 10) - frameHeader
)

type raftAssembly struct {
	hash              string
	count, next, size int
	compressed        bool
	data              []byte
}

// RaftCommands 必须在同一管理写锁中构造并依次提交。旧成员存在时仍写兼容日志。
func (s *Store) RaftCommands(c Command, modern bool) ([][]byte, error) {
	if !modern {
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		return [][]byte{raw}, nil
	}
	if c.ID == "" || len(c.ID) > 128 || c.Actor == "" {
		return nil, errors.New("缺少操作标识或操作者")
	}
	old := s.State.Load()
	if old.Revision != c.Expected {
		return nil, ErrConflict
	}
	data, err := json.Marshal(c.State)
	if err != nil {
		return nil, err
	}
	c.State = model.State{}
	if err = json.Unmarshal(data, &c.State); err != nil {
		return nil, err
	}
	if err = model.Normalize(&c.State); err != nil {
		return nil, err
	}
	v, err := s.prepareChange(old, &c, commandHash(c))
	if err != nil {
		return nil, err
	}
	v.Before, v.After = s.Digest(old), model.Hash(v.State)
	delta, err := deltaEntry(old, v)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return nil, err
	}
	return splitRaft(raw)
}
func splitRaft(raw []byte) ([][]byte, error) {
	if len(raw) == 0 || len(raw) > commandLimit {
		return nil, errors.New("Raft 变更超过 32 MB")
	}
	var compressed byte
	if len(raw) > chunkPayload {
		var buf bytes.Buffer
		w, err := flate.NewWriter(&buf, flate.BestSpeed)
		if err != nil {
			return nil, err
		}
		if _, err = w.Write(raw); err != nil {
			return nil, err
		}
		if err = w.Close(); err != nil {
			return nil, err
		}
		if buf.Len() < len(raw) {
			compressed = 1
			raw = buf.Bytes()
		}
	}
	sum := digest(raw)
	parts := (len(raw) + chunkPayload - 1) / chunkPayload
	frames := make([][]byte, 0, parts)
	for i := 0; i < parts; i++ {
		part := raw[i*chunkPayload : min(len(raw), (i+1)*chunkPayload)]
		f := make([]byte, 0, frameHeader+len(part))
		f = append(f, frameMagic...)
		f = append(f, compressed)
		f = binary.BigEndian.AppendUint16(f, uint16(i))
		f = binary.BigEndian.AppendUint16(f, uint16(parts))
		f = binary.BigEndian.AppendUint32(f, uint32(len(raw)))
		f = append(f, sum...)
		frames = append(frames, append(f, part...))
	}
	return frames, nil
}

// 片段本身已经处于持久化的 Raft 日志内。最后一片提交前既不变更业务库，也禁止使用
// 未完成的分块位置制作快照。重启后从日志重放，新的完整消息覆盖未完成的旧消息。
func (s *Store) decodeFrame(raw []byte) (*ReplicaEntry, error) {
	if len(raw) <= frameHeader || len(raw) > 256<<10 {
		return nil, errors.New("Raft 分块长度无效")
	}
	h := raw[len(frameMagic):]
	idx, count, size := int(binary.BigEndian.Uint16(h[1:])), int(binary.BigEndian.Uint16(h[3:])), int(binary.BigEndian.Uint32(h[5:]))
	hash := string(h[9:73])
	if h[0] > 1 || size <= 0 || size > commandLimit || count != (size+chunkPayload-1)/chunkPayload || idx >= count || len(raw)-frameHeader != min(chunkPayload, size-idx*chunkPayload) {
		return nil, errors.New("Raft 分块参数无效")
	}
	if idx == 0 {
		s.parts = &raftAssembly{hash: hash, count: count, size: size, compressed: h[0] == 1, data: make([]byte, 0, size)}
	}
	a := s.parts
	if a == nil || a.hash != hash || a.size != size || a.count != count || a.next != idx || a.compressed != (h[0] == 1) {
		return nil, errors.New("Raft 分块不连续")
	}
	a.data = append(a.data, raw[frameHeader:]...)
	a.next++
	if a.next < a.count {
		return nil, nil
	}
	s.parts = nil
	data := a.data
	if len(data) != size || digest(data) != hash {
		return nil, errors.New("Raft 变更摘要错误")
	}
	if a.compressed {
		z := flate.NewReader(bytes.NewReader(data))
		defer z.Close()
		var err error
		data, err = io.ReadAll(io.LimitReader(z, commandLimit+1))
		if err != nil {
			return nil, err
		}
		if len(data) > commandLimit {
			return nil, errors.New("Raft 变更解压后超过 32 MB")
		}
	}
	var v ReplicaEntry
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	if v.Patch == nil || v.Patch.Schema != 2 {
		return nil, errors.New("Raft 变更格式错误")
	}
	return &v, nil
}
func (s *Store) Apply(l *raft.Log) interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Healthy.Load() {
		return Result{Error: "本节点业务存储异常"}
	}
	a := s.Applied()
	if l.Index > 0 && l.Index <= a.Index {
		if l.Index == a.Index {
			if l.Term != a.Term || a.LogHash != "" && digest(l.Data) != a.LogHash {
				return s.failure(errors.New("已应用 Raft 日志摘要或任期不一致"))
			}
			s.replaying.Store(false)
		}
		return Result{Revision: a.Revision}
	}
	st := s.State.Load()
	pos := &AppliedState{Index: l.Index, Term: l.Term, LogHash: digest(l.Data)}
	var result Result
	if bytes.HasPrefix(l.Data, []byte(frameMagic)) {
		entry, err := s.decodeFrame(l.Data)
		if err != nil {
			return s.failure(err)
		}
		if entry == nil {
			return Result{Revision: st.Revision}
		}
		if entry.Revision() <= st.Revision {
			var revision uint64
			var fingerprint string
			err = s.DB.QueryRow("SELECT hash,revision FROM operations WHERE id=?", entry.Operation.ID).Scan(&fingerprint, &revision)
			if err == nil && fingerprint == entry.Operation.Hash && revision == entry.Revision() {
				result.Revision = revision
			} else if err != nil && err != sql.ErrNoRows {
				return s.failure(err)
			} else {
				result.Error = ErrConflict.Error()
			}
		} else {
			actor, err := expandChange(st, entry)
			if err != nil {
				return s.failure(fmt.Errorf("无法应用 Raft 变更 %d: %w", l.Index, err))
			}
			if err = s.persistChange(st, *entry, actor, nil, pos); err != nil {
				return s.failure(err)
			}
			return Result{Revision: entry.Revision()}
		}
	} else {
		s.parts = nil
		var command Command
		if err := json.Unmarshal(l.Data, &command); err != nil {
			return s.failure(err)
		}
		result = s.applyCommand(command, nil, pos)
	}
	// 升级后若旧库已有业务回执，重放该回执时补齐持久化位置。重放到更早
	// 的回执时不能将本地较新的状态标为已经配对，否则可能发布跨版本快照。
	if result.Error == "" && l.Index > s.Applied().Index && result.Revision == s.State.Load().Revision {
		pos.Revision = result.Revision
		pos.Digest = s.Digest(s.State.Load())
		pos.ReceiptHash = s.ReceiptDigest()
		tx, err := s.DB.Begin()
		if err != nil {
			return s.failure(err)
		}
		defer tx.Rollback()
		if err = putApplied(tx, *pos); err != nil {
			return s.failure(err)
		}
		if err = tx.Commit(); err != nil {
			return s.failure(err)
		}
		s.applied.Store(pos)
		s.replaying.Store(false)
	}
	return result
}

type RaftLogStats struct {
	Entries        int   `json:"entries"`
	Bytes          int64 `json:"bytes"`
	LastAt         int64 `json:"last_at"`
	LastBytes      int64 `json:"last_bytes"`
	LastDurationMS int64 `json:"last_duration_ms"`
}

func (d *RaftDB) LogStats() (RaftLogStats, error) {
	var out RaftLogStats
	if v := d.writes.Load(); v != nil {
		out = *v
	}
	err := d.DB.QueryRow("SELECT count(*),coalesce(sum(length(data)),0) FROM logs").Scan(&out.Entries, &out.Bytes)
	return out, err
}
func (d *RaftDB) logWrite(start time.Time, size int64) {
	d.writes.Store(&RaftLogStats{LastAt: time.Now().Unix(), LastBytes: size, LastDurationMS: time.Since(start).Milliseconds()})
}

// 只对协商后的分块存储原生字节，避免正文在 SQLite 中再次 Base64 编码。
// 旧命令及成员变更沿用原 JSON 格式，读取时按标识自动区分。
const nativeLogMagic = "DLOGv2\x00"

func encodeRaftLog(l *raft.Log) ([]byte, error) {
	if l.Type != raft.LogCommand || !bytes.HasPrefix(l.Data, []byte(frameMagic)) {
		return json.Marshal(l)
	}
	header := *l
	header.Data = nil
	h, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 0, len(nativeLogMagic)+4+len(h)+len(l.Data))
	raw = append(raw, nativeLogMagic...)
	raw = binary.BigEndian.AppendUint32(raw, uint32(len(h)))
	raw = append(raw, h...)
	raw = append(raw, l.Data...)
	return raw, nil
}
func readRaftLog(index uint64, raw []byte, l *raft.Log) error {
	var record raft.Log
	if bytes.HasPrefix(raw, []byte(nativeLogMagic)) {
		data := raw[len(nativeLogMagic):]
		if len(data) < 4 {
			return errors.New("Raft 日志头损坏")
		}
		size := int(binary.BigEndian.Uint32(data))
		data = data[4:]
		if size <= 0 || size >= len(data) || !bytes.HasPrefix(data[size:], []byte(frameMagic)) {
			return errors.New("Raft 日志长度或标识不匹配")
		}
		if err := json.Unmarshal(data[:size], &record); err != nil {
			return err
		}
		if record.Type != raft.LogCommand {
			return errors.New("Raft 日志类别错误")
		}
		record.Data = data[size:]
	} else if err := json.Unmarshal(raw, &record); err != nil {
		return err
	}
	if record.Index != index {
		return errors.New("Raft 日志位置不匹配")
	}
	*l = record
	return nil
}

func (d *RaftDB) LastWriteMS() int64 {
	if w := d.writes.Load(); w != nil {
		return w.LastDurationMS
	}
	return 0
}
