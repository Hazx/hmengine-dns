// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type replicaSource string
type pairManifest struct {
	Token string `json:"token"`
	Size  int    `json:"size"`
	Hash  string `json:"hash"`
}
type pairTransfer struct {
	pairManifest
	file     string
	created  time.Time
	complete bool
}

// 快照分块传输遵循 API 消息上限，并在传输期间保持同一快照。
type pairLimitWriter struct {
	dest io.Writer
	size int
}

func (w *pairLimitWriter) Write(p []byte) (int, error) {
	if len(p) > 256<<20-w.size {
		return 0, errors.New("快照超过 256 MB")
	}
	n, e := w.dest.Write(p)
	w.size += n
	return n, e
}
func encodePairSnapshot(w *bufio.Writer, data any) error {
	enc := json.NewEncoder(w)
	snap, ok := data.(store.SnapshotData)
	if !ok {
		return enc.Encode(data)
	}
	if _, e := w.WriteString(`{"state":`); e != nil {
		return e
	}
	if e := enc.Encode(snap.State); e != nil {
		return e
	}
	if _, e := w.WriteString(`,"operations":`); e != nil {
		return e
	}
	series := func(n int, isNil bool, item func(int) any) error {
		if isNil {
			_, e := w.WriteString("null")
			return e
		}
		if e := w.WriteByte('['); e != nil {
			return e
		}
		for i := 0; i < n; i++ {
			if i > 0 {
				if e := w.WriteByte(','); e != nil {
					return e
				}
			}
			if e := enc.Encode(item(i)); e != nil {
				return e
			}
		}
		return w.WriteByte(']')
	}
	if e := series(len(snap.Operations), snap.Operations == nil, func(i int) any { return snap.Operations[i] }); e != nil {
		return e
	}
	if _, e := w.WriteString(`,"pending":`); e != nil {
		return e
	}
	if e := series(len(snap.Pending), snap.Pending == nil, func(i int) any { return snap.Pending[i] }); e != nil {
		return e
	}
	return w.WriteByte('}')
}
func (b *Backend) createPairTransferLocked(data any) (pairManifest, error) {
	p := b.pair
	p.transferMu.Lock()
	b.prunePairTransfersLocked()
	if len(p.transfers)+p.creating >= 2 {
		p.transferMu.Unlock()
		return pairManifest{}, errors.New("已有两个快照正在传输，请稍后重试")
	}
	p.creating++
	p.transferMu.Unlock()
	defer func() { p.transferMu.Lock(); p.creating--; p.transferMu.Unlock() }()
	dir := filepath.Join(b.Config.DataDir, "transfers")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return pairManifest{}, err
	}
	f, err := os.CreateTemp(dir, "snapshot-*")
	if err != nil {
		return pairManifest{}, err
	}
	hash := sha256.New()
	bounded := &pairLimitWriter{dest: io.MultiWriter(f, hash)}
	buf := bufio.NewWriterSize(bounded, 128<<10)
	if source, ok := data.(replicaSource); ok {
		err = b.Store.WriteReplica(p.ctx, buf, string(source))
	} else {
		err = encodePairSnapshot(buf, data)
	}
	if err == nil {
		err = buf.Flush()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return pairManifest{}, err
	}
	manifest := pairManifest{Token: filepath.Base(f.Name()), Size: bounded.size, Hash: hex.EncodeToString(hash.Sum(nil))}
	p.transferMu.Lock()
	defer p.transferMu.Unlock()
	if p.ctx.Err() != nil {
		_ = os.Remove(f.Name())
		return pairManifest{}, p.ctx.Err()
	}
	p.transfers[manifest.Token] = pairTransfer{pairManifest: manifest, file: f.Name(), created: time.Now()}
	return manifest, nil
}
func (b *Backend) readPairTransfer(ctx context.Context, manifest pairManifest) (store.SnapshotData, error) {
	var data store.SnapshotData
	err := b.readTransferBlob(ctx, manifest, &data)
	return data, err
}

// 分块流经摘要校验后才交给应用逻辑。只保留当前块，避免同时持有快照的完整线格式副本。
type pairChunkReader struct {
	b      *Backend
	ctx    context.Context
	m      pairManifest
	offset int
	buffer []byte
}

func (c *pairChunkReader) Read(dest []byte) (int, error) {
	if len(c.buffer) == 0 {
		if c.offset >= c.m.Size {
			return 0, io.EOF
		}
		var chunk struct {
			Data []byte `json:"data"`
		}
		route := "/api/ha/snapshot/chunk?token=" + url.QueryEscape(c.m.Token) + "&offset=" + strconv.Itoa(c.offset)
		if e := c.b.pairCall(c.ctx, "GET", route, nil, &chunk); e != nil {
			return 0, e
		}
		if len(chunk.Data) == 0 || len(chunk.Data) > 512<<10 || len(chunk.Data) > c.m.Size-c.offset {
			return 0, errors.New("快照分块长度无效")
		}
		c.buffer = chunk.Data
		c.offset += len(chunk.Data)
		c.b.pair.transferBytes.Store(int64(c.offset))
	}
	n := copy(dest, c.buffer)
	c.buffer = c.buffer[n:]
	return n, nil
}
func decodePairSnapshot(d *json.Decoder, out *store.SnapshotData) error {
	bad := errors.New("主备快照格式无效")
	if token, e := d.Token(); e != nil {
		return e
	} else if token != json.Delim('{') {
		return bad
	}
	fields := map[string]bool{}
	for d.More() {
		name, e := d.Token()
		if e != nil {
			return e
		}
		k, ok := name.(string)
		if !ok || fields[k] {
			return bad
		}
		fields[k] = true
		switch k {
		case "state":
			if e = d.Decode(&out.State); e != nil {
				return e
			}
		case "operations", "pending":
			token, e := d.Token()
			if e != nil {
				return e
			}
			if token == nil {
				continue
			}
			if token != json.Delim('[') {
				return bad
			}
			if k == "operations" {
				out.Operations = []store.Operation{}
			} else {
				out.Pending = []json.RawMessage{}
			}
			for d.More() {
				if k == "operations" {
					var op store.Operation
					if e = d.Decode(&op); e != nil {
						return e
					}
					out.Operations = append(out.Operations, op)
				} else {
					var event json.RawMessage
					if e = d.Decode(&event); e != nil {
						return e
					}
					out.Pending = append(out.Pending, event)
				}
			}
			if token, e = d.Token(); e != nil || token != json.Delim(']') {
				return bad
			}
		default:
			return bad
		}
	}
	if token, e := d.Token(); e != nil || token != json.Delim('}') || len(fields) != 3 {
		return bad
	}
	return nil
}
func (b *Backend) readTransferBlob(ctx context.Context, manifest pairManifest, dest any) error {
	if manifest.Size < 1 || manifest.Size > 256<<20 || len(manifest.Hash) != 64 {
		return errors.New("快照清单无效")
	}
	p := b.pair
	p.transferTotal.Store(int64(manifest.Size))
	p.transferBytes.Store(0)
	input := &pairChunkReader{b: b, ctx: ctx, m: manifest}
	digest := sha256.New()
	d := json.NewDecoder(io.TeeReader(input, digest))
	if snap, ok := dest.(*store.SnapshotData); ok {
		if err := decodePairSnapshot(d, snap); err != nil {
			return err
		}
	} else if err := d.Decode(dest); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF || input.offset != manifest.Size || hex.EncodeToString(digest.Sum(nil)) != manifest.Hash {
		return errors.New("快照传输摘要不匹配")
	}
	return nil
}
func (b *Backend) pairTransferRoutes(mux *http.ServeMux, guard func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /api/ha/snapshot/start", guard(func(w http.ResponseWriter, r *http.Request) {
		manifest, err := b.createPairTransferLocked(replicaSource(""))
		if err != nil {
			platform.Error(w, 503, err)
			return
		}
		platform.JSON(w, 200, manifest)
	}))
	mux.HandleFunc("GET /api/ha/snapshot/chunk", guard(func(w http.ResponseWriter, r *http.Request) {
		offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
		if err != nil || offset < 0 {
			platform.Error(w, 400, errors.New("快照偏移无效"))
			return
		}
		b.pair.transferMu.Lock()
		transfer, ok := b.pair.transfers[r.URL.Query().Get("token")]
		if !ok || time.Since(transfer.created) > 10*time.Minute || offset >= int64(transfer.Size) {
			b.pair.transferMu.Unlock()
			platform.Error(w, 409, errors.New("快照传输已过期，请重试"))
			return
		}
		transfer.created = time.Now()
		b.pair.transfers[transfer.Token] = transfer
		f, err := os.Open(transfer.file)
		b.pair.transferMu.Unlock()
		if err != nil {
			platform.Error(w, 503, err)
			return
		}
		defer f.Close()
		chunk := make([]byte, min(512<<10, int64(transfer.Size)-offset))
		n, err := f.ReadAt(chunk, offset)
		if err != nil && err != io.EOF {
			platform.Error(w, 503, err)
			return
		}
		platform.JSON(w, 200, map[string]any{"data": chunk[:n]})
		if offset+int64(n) == int64(transfer.Size) {
			b.pair.transferMu.Lock()
			if t, ok := b.pair.transfers[transfer.Token]; ok {
				t.complete = true
				b.pair.transfers[transfer.Token] = t
			}
			b.pair.transferMu.Unlock()
		}
	}))
}

// 传输期间按最近分块访问时间续租。新预览不会抢占尚未传完的文件。
func (b *Backend) prunePairTransfers() {
	b.pair.transferMu.Lock()
	defer b.pair.transferMu.Unlock()
	b.prunePairTransfersLocked()
}
func (b *Backend) prunePairTransfersLocked() {
	for token, t := range b.pair.transfers {
		if t.complete || time.Since(t.created) > 10*time.Minute {
			if err := os.Remove(t.file); err == nil || os.IsNotExist(err) {
				delete(b.pair.transfers, token)
			}
		}
	}
}

// 主动发送路径完成或撤销后释放本次清单，其他任务持有的文件不受影响。
func (b *Backend) releasePairTransfer(m *pairManifest) {
	if m == nil {
		return
	}
	p := b.pair
	p.transferMu.Lock()
	defer p.transferMu.Unlock()
	if t, ok := p.transfers[m.Token]; ok && t.pairManifest == *m {
		if err := os.Remove(t.file); err == nil || os.IsNotExist(err) {
			delete(p.transfers, m.Token)
		}
	}
}
