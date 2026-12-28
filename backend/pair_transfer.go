// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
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

type pairManifest struct {
	Token string `json:"token"`
	Size  int    `json:"size"`
	Hash  string `json:"hash"`
}
type pairTransfer struct {
	pairManifest
	file    string
	created time.Time
}

// 快照分块传输遵循 API 消息上限，并在传输期间保持同一快照。
func (b *Backend) createPairTransferLocked(data any) (pairManifest, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return pairManifest{}, err
	}
	if len(raw) > 256<<20 {
		return pairManifest{}, errors.New("业务快照超过 256MB")
	}
	for token, transfer := range b.pair.transfers {
		if time.Since(transfer.created) > 10*time.Minute {
			_ = os.Remove(transfer.file)
			delete(b.pair.transfers, token)
		}
	}
	if len(b.pair.transfers) >= 2 {
		oldest := ""
		var at time.Time
		for token, transfer := range b.pair.transfers {
			if oldest == "" || transfer.created.Before(at) {
				oldest = token
				at = transfer.created
			}
		}
		_ = os.Remove(b.pair.transfers[oldest].file)
		delete(b.pair.transfers, oldest)
	}
	dir := filepath.Join(b.Config.DataDir, "transfers")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return pairManifest{}, err
	}
	f, err := os.CreateTemp(dir, "snapshot-*")
	if err != nil {
		return pairManifest{}, err
	}
	file := f.Name()
	if _, err = f.Write(raw); err != nil {
		f.Close()
		os.Remove(file)
		return pairManifest{}, err
	}
	if err = f.Close(); err != nil {
		os.Remove(file)
		return pairManifest{}, err
	}
	hash := sha256.Sum256(raw)
	manifest := pairManifest{Token: filepath.Base(file), Size: len(raw), Hash: hex.EncodeToString(hash[:])}
	b.pair.transfers[manifest.Token] = pairTransfer{pairManifest: manifest, file: file, created: time.Now()}
	return manifest, nil
}

func (b *Backend) readPairTransfer(ctx context.Context, manifest pairManifest) (store.SnapshotData, error) {
	var data store.SnapshotData
	err := b.readTransferBlob(ctx, manifest, &data)
	return data, err
}
func (b *Backend) readTransferBlob(ctx context.Context, manifest pairManifest, dest any) error {
	if manifest.Size < 1 || manifest.Size > 256<<20 || len(manifest.Hash) != 64 {
		return errors.New("快照清单无效")
	}
	raw := make([]byte, 0, manifest.Size)
	for len(raw) < manifest.Size {
		var chunk struct {
			Data []byte `json:"data"`
		}
		route := "/api/ha/snapshot/chunk?token=" + url.QueryEscape(manifest.Token) + "&offset=" + strconv.Itoa(len(raw))
		if err := b.pairCall(ctx, "GET", route, nil, &chunk); err != nil {
			return err
		}
		if len(chunk.Data) == 0 || len(chunk.Data) > 512<<10 || len(raw)+len(chunk.Data) > manifest.Size {
			return errors.New("快照分块长度无效")
		}
		raw = append(raw, chunk.Data...)
	}
	hash := sha256.Sum256(raw)
	if hex.EncodeToString(hash[:]) != manifest.Hash {
		return errors.New("快照传输摘要不匹配")
	}
	return json.Unmarshal(raw, dest)
}

func (b *Backend) pairTransferRoutes(mux *http.ServeMux, guard func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /api/ha/snapshot/start", guard(func(w http.ResponseWriter, r *http.Request) {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		data, err := b.Store.ExportReplica()
		if err != nil {
			platform.Error(w, 503, err)
			return
		}
		manifest, err := b.createPairTransferLocked(data)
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
		b.writeMu.Lock()
		transfer, ok := b.pair.transfers[r.URL.Query().Get("token")]
		if !ok || time.Since(transfer.created) > 10*time.Minute || offset >= int64(transfer.Size) {
			b.writeMu.Unlock()
			platform.Error(w, 409, errors.New("快照传输已过期，请重试"))
			return
		}
		f, err := os.Open(transfer.file)
		b.writeMu.Unlock()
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
	}))
}
