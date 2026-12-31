// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

type storageCommand struct {
	ID       string `json:"id"`
	Database string `json:"database,omitempty"`
	Action   string `json:"action,omitempty"`
	Actor    string `json:"actor"`
	EventID  string `json:"event_id,omitempty"`
	Token    string `json:"token,omitempty"`
}
type storageTicket struct {
	binding string
	expires time.Time
}

func (b *Backend) storageRoutes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/storage", wrap(func(w http.ResponseWriter, r *http.Request) {
		info := b.storage.report.Load()
		if info == nil {
			platform.Error(w, 503, errors.New("节点存储信息不可用"))
			return
		}
		platform.JSON(w, 200, *info)
	}))
	for _, action := range []string{"preview", "execute", "receipt"} {
		mux.HandleFunc("POST /api/storage/"+action, wrap(func(w http.ResponseWriter, r *http.Request) { b.storageCommand(w, r, action) }))
	}
}
func (b *Backend) commandSummary(q storageCommand) (string, []string, error) {
	main := q.Database == "business" || q.Database == "audit"
	if db, _ := b.storageDB(q.Database); db == nil && q.Database != "all" {
		return "", nil, errors.New("未启用该数据库")
	}
	if (q.Action == "retry") != (q.EventID != "") || len(q.EventID) > 256 {
		return "", nil, errors.New("审计事件标识无效")
	}
	warnings := []string{}
	switch q.Action {
	case "backup":
		if main || q.Database == "all" {
			warnings = append(warnings, "备份保存在本节点 storage-backups 目录，含审计或业务数据，请限制文件访问。")
			if main {
				warnings = append(warnings, "单库备份仅供核查，整机恢复请选择全部数据库。")
			}
			return "创建一致性数据库备份并校验文件", warnings, nil
		}
	case "reindex":
		if main {
			return "重建审计派生索引", []string{"在低峰期执行，重建时会产生写入和额外磁盘占用。"}, nil
		}
	case "inspect", "deep":
		if q.Database != "all" {
			if q.Action == "deep" {
				return "检查完整性和逻辑数据", []string{"深度检查会读取整个数据库，请避开业务高峰。"}, nil
			}
			return "快速检查数据库和节点身份", warnings, nil
		}
	case "reclaim":
		if q.Database != "all" {
			return "增量回收最多 256 个空闲页", []string{"仅增量回收模式可用，其他数据库将保留空闲页复用。"}, nil
		}
	case "retry":
		if q.Database == "audit" {
			return "重试指定的隔离审计事件", warnings, nil
		}
	case "archive":
		if q.Database == "business" {
			return "归档主备恢复冲突的原始记录", []string{"核实归档后清理其中未选用的历史副本，保留当前分支和原始操作审计。"}, nil
		}
	}
	return "", nil, errors.New("不支持该数据库与操作组合")
}
func storageResult(ev *store.Event) storageFields {
	state := "failed"
	msg := ev.Result
	switch ev.Result {
	case "success":
		state = "success"
		msg = ev.Detail
	case "requested":
		state = "unknown"
		msg = "已登记操作，结果待核实"
	}
	return storageFields{"id": ev.ID, "result": state, "message": msg}
}
func (b *Backend) storageCommand(w http.ResponseWriter, r *http.Request, verb string) {
	var q storageCommand
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if platform.Decode(w, r, &q) != nil || strings.TrimSpace(q.ID) == "" || len(q.ID) > 128 || strings.TrimSpace(q.Actor) == "" || len(q.Actor) > 256 {
		platform.Error(w, 400, errors.New("缺少操作 ID 或操作者"))
		return
	}
	runtime := &b.storage
	token := q.Token
	q.Token = ""
	fingerprint := model.Hash([]any{b.ha.identity, q})
	if verb != "preview" {
		prior, e := b.Store.GetEvent(q.ID)
		if e != nil {
			platform.Error(w, 503, errors.New("无法核对审计回执"))
			return
		}
		if prior != nil {
			if prior.Actor != q.Actor || prior.Revision != 0 || !strings.HasPrefix(prior.Action, "storage.") || verb != "receipt" && prior.Fingerprint != fingerprint {
				platform.Error(w, 409, errors.New("操作标识已用于其他请求"))
				return
			}
			platform.JSON(w, 200, storageResult(prior))
			return
		}
		if verb == "receipt" {
			platform.JSON(w, 200, storageFields{"id": q.ID, "result": "unknown", "message": "本机无可确认的操作记录"})
			return
		}
	}
	summary, warnings, err := b.commandSummary(q)
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	now := time.Now()
	binding := model.Hash([]any{fingerprint, b.controlState()})
	runtime.mu.Lock()
	for k, v := range runtime.preview {
		if !now.Before(v.expires) {
			delete(runtime.preview, k)
		}
	}
	if verb == "preview" {
		if len(runtime.preview) >= 256 {
			runtime.mu.Unlock()
			platform.Error(w, 429, errors.New("预览过多，请稍后重试"))
			return
		}
		var raw [24]byte
		if _, err = rand.Read(raw[:]); err != nil {
			runtime.mu.Unlock()
			platform.Error(w, 503, err)
			return
		}
		token = hex.EncodeToString(raw[:])
		runtime.preview[token] = storageTicket{binding, now.Add(2 * time.Minute)}
		runtime.mu.Unlock()
		platform.JSON(w, 200, storageFields{"token": token, "summary": summary, "warnings": warnings, "expires_at": now.Add(2 * time.Minute).Unix()})
		return
	}
	ticket, ok := runtime.preview[token]
	if !ok || ticket.binding != binding {
		runtime.mu.Unlock()
		platform.Error(w, 409, errors.New("请求或节点状态已变化，请重新预览"))
		return
	}
	if runtime.ctx == nil || runtime.ctx.Err() != nil || !runtime.busy.TryLock() {
		runtime.mu.Unlock()
		platform.Error(w, 409, errors.New("已有维护任务或节点正在关闭"))
		return
	}
	delete(runtime.preview, token)
	runtime.mu.Unlock()
	ev := store.Event{ID: q.ID, Actor: q.Actor, Action: "storage." + q.Action, Time: now.Unix(), Detail: q.Database + " " + q.EventID, Fingerprint: fingerprint, Result: "requested"}
	if err = b.Store.LocalEvent(ev); err != nil {
		runtime.busy.Unlock()
		platform.Error(w, 503, errors.New("维护审计登记失败，操作未执行"))
		return
	}
	done := make(chan storageFields, 1)
	// 请求断开后，已登记的操作继续完成并记录回执。关闭节点会取消任务并等它退出。
	go func() {
		defer runtime.busy.Unlock()
		ctx, cancel := context.WithTimeout(runtime.ctx, b.Config.Storage.IntegrityCheckTimeout)
		defer cancel()
		msg, err := b.performStorage(ctx, q)
		if err != nil {
			ev.Result = msg + "（" + store.ClassifyStorageError(err) + "）"
		} else {
			ev.Result = "success"
			ev.Detail = q.Database + " · " + msg
		}
		if err = b.Store.FinishEvent(ev); err != nil {
			ev.Result = "requested"
		}
		b.sampleStorage(runtime.ctx, true)
		done <- storageResult(&ev)
	}()
	select {
	case res := <-done:
		platform.JSON(w, 200, res)
	case <-time.After(1500 * time.Millisecond):
		platform.JSON(w, 202, storageFields{"id": q.ID, "result": "running", "message": "已受理，请按操作 ID 核对结果"})
	case <-r.Context().Done():
	}
}
func (b *Backend) performStorage(ctx context.Context, q storageCommand) (string, error) {
	db, _ := b.storageDB(q.Database)
	var e error
	switch q.Action {
	case "inspect", "deep":
		e = b.inspectStorage(ctx, q.Database, q.Action == "deep")
		if e == nil {
			b.measureTables(ctx, q.Database)
		}
	case "reindex":
		e = b.Store.RebuildAuditIndexes(ctx, q.Database)
	case "retry":
		e = b.Store.RetryAudit(ctx, q.EventID)
	case "reclaim":
		var mode int
		e = db.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode)
		if e == nil && mode != 2 {
			return "当前为库内复用模式，未执行整库重写", errors.New("非增量模式")
		}
		if e == nil {
			_, e = db.ExecContext(ctx, "PRAGMA incremental_vacuum(256)")
		}
	case "backup", "archive":
		var m storageArchive
		if q.Action == "backup" {
			m, e = createStorageBackup(ctx, b.Config, q.Database)
		} else {
			m, e = b.archiveConflicts(ctx)
		}
		if e != nil {
			b.storage.issues["backup"] = "最近一次数据库备份或归档失败"
			return "请核对可用空间、数据一致性与目录权限", e
		}
		delete(b.storage.issues, "backup")
		return "归档已校验 " + m.ID, nil
	default:
		return "不可执行", errors.New("未知命令")
	}
	if e != nil {
		return "维护操作失败，请核对数据库状态", e
	}
	return "操作完成", nil
}

type conflictCopy struct {
	ID                                       string `json:"id"`
	Revision                                 uint64 `json:"revision"`
	Source, Operation, LocalHash, RemoteHash string
	Local, Remote                            []byte
	At                                       int64
	Selected                                 bool
}

// 归档成功后仅按原始摘要、版本、时间和选择状态精确回收，不清空整个冲突表。
func (b *Backend) archiveConflicts(ctx context.Context) (storageArchive, error) {
	m, tmp, e := newArchive(b.Config, "conflicts")
	if e != nil {
		return m, e
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "conflicts.jsonl")
	f, e := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return m, e
	}
	defer f.Close()
	rows, e := b.Store.ReadDB.QueryContext(ctx, "SELECT id,revision,source,operation_hash,local_hash,remote_hash,local_data,remote_data,at,selected FROM recovery_conflicts ORDER BY at,id")
	if e != nil {
		return m, e
	}
	defer rows.Close()
	buf := bufio.NewWriter(f)
	encoder := json.NewEncoder(buf)
	for rows.Next() {
		var x conflictCopy
		if e = rows.Scan(&x.ID, &x.Revision, &x.Source, &x.Operation, &x.LocalHash, &x.RemoteHash, &x.Local, &x.Remote, &x.At, &x.Selected); e != nil {
			return m, e
		}
		if e = encoder.Encode(x); e != nil {
			return m, e
		}
	}
	if e = errors.Join(rows.Err(), buf.Flush(), f.Sync(), f.Close()); e != nil {
		return m, e
	}
	if e = m.commit(ctx, tmp); e != nil {
		return m, e
	}
	saved := filepath.Join(archiveBase(b.Config.DataDir), m.ID, "conflicts.jsonl")
	input, e := os.Open(saved)
	if e != nil {
		return m, e
	}
	defer input.Close()
	d := json.NewDecoder(input)
	for {
		var x conflictCopy
		if e = d.Decode(&x); errors.Is(e, io.EOF) {
			break
		} else if e != nil {
			return m, e
		}
		if x.Selected {
			continue
		}
		if _, e = b.Store.DB.ExecContext(ctx, "DELETE FROM recovery_conflicts WHERE id=? AND revision=? AND operation_hash=? AND local_hash=? AND remote_hash=? AND at=? AND selected=0 AND local_data=? AND remote_data=?", x.ID, x.Revision, x.Operation, x.LocalHash, x.RemoteHash, x.At, x.Local, x.Remote); e != nil {
			return m, e
		}
	}
	return m, nil
}
