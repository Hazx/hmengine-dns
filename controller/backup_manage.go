// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func (c *Controller) backupLog(s session, key, action, target string, n int, e error) {
	item := newLocal(s, "backup", "backup."+action, target)
	item.Count = n
	item.Group = key
	if e != nil {
		item.Result = "failed"
		item.Note = e.Error()
	}
	c.recordLocal(item)
}

func (j *backupJob) updateFiles(ctx context.Context, q backupRequest, actor string) (any, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running || j.checking {
		return nil, errors.New("当前任务运行中，请稍后操作")
	}
	if q.Op == "scan" || q.Op == "repair" {
		if q.Op == "repair" {
			return map[string]bool{"ok": true}, j.repair(ctx, q.Token, q.Names)
		}
		scan, e := j.scan(ctx)
		if e == nil && j.problem == "" {
			state := j.state
			state.Files = slices.Clone(state.Files)
			for i, v := range state.Files {
				state.Files[i] = scan.files[v.Name]
			}
			state.Scanned = time.Now().Unix()
			state.Checked = state.Scanned
			if e = j.commit(state); e == nil {
				scan.Token = scanToken(j, scan)
			}
		}
		return scan, e
	}
	if j.problem != "" {
		return nil, errors.New("清单异常，请先扫描修复")
	}
	if q.Token != filesToken(j.state) {
		return nil, errors.New("文件清单已变化，请刷新并重新选择")
	}
	if len(q.Names) < 1 || len(q.Names) > 10000 && q.Op != "verify" || len(q.Note) > 2048 {
		return nil, errors.New("请选择 1 至 10000 个文件，备注不超过 2048 字节")
	}
	selected := map[string]bool{}
	for _, name := range q.Names {
		selected[name] = true
	}
	if len(selected) != len(q.Names) {
		return nil, errors.New("不能重复指定同一文件")
	}
	state := j.state
	state.Files = nil
	var removed []backupFile
	var space int64
	invalid := 0
	for _, f := range j.state.Files {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if !selected[f.Name] {
			state.Files = append(state.Files, f)
			continue
		}
		delete(selected, f.Name)
		switch q.Op {
		case "protect":
			f.Protected = q.Protected
		case "note":
			f.Note = strings.TrimSpace(q.Note)
		case "verify":
			f, _ = j.inspect(f)
			if f.Status != "ok" {
				invalid++
			}
		case "delete", "delete_plan":
			if f.Protected || j.reserved(f.Name) {
				return nil, errors.New("包含受保护或恢复待核对的文件，请取消选择这些文件")
			}
			if _, e := j.readFile(f); e != nil && !errors.Is(e, os.ErrNotExist) {
				return nil, errors.New("包含校验异常的文件，禁止直接删除")
			}
			removed = append(removed, f)
			space += f.Size
			continue
		default:
			return nil, errors.New("未知文件操作")
		}
		state.Files = append(state.Files, f)
	}
	if len(selected) > 0 {
		return nil, errors.New("选定的文件有变动，请刷新")
	}
	if q.Op == "delete_plan" {
		return map[string]any{"files": removed, "size": space}, nil
	}
	if q.Op == "verify" && len(q.Names) == len(j.state.Files) {
		state.Checked = time.Now().Unix()
	}
	err := j.commitDelete(state, removed, actor)
	return map[string]any{"count": len(q.Names), "invalid": invalid}, err
}
func scanToken(j *backupJob, result directoryScan) string {
	return scanKey(j.state.Key, filesToken(j.state), result.Problem, result.Items)
}
func (c *Controller) downloadZIP(w http.ResponseWriter, r *http.Request, j *backupJob, q backupRequest) error {
	if c.vault.zip.Add(1) > 2 {
		c.vault.zip.Add(-1)
		return errors.New("同时下载的任务过多")
	}
	defer c.vault.zip.Add(-1)
	if len(q.Names) == 0 || len(q.Names) > 200 {
		return errors.New("每次打包 1 至 200 份文件")
	}
	j.mu.Lock()
	if q.Token != filesToken(j.state) {
		j.mu.Unlock()
		return errors.New("清单已变化，请重新选择")
	}
	index := map[string]backupFile{}
	for _, f := range j.state.Files {
		index[f.Name] = f
	}
	j.mu.Unlock()
	var files []backupFile
	var size int64
	for _, name := range q.Names {
		f, ok := index[name]
		if !ok {
			return errors.New("文件不存在或重复")
		}
		delete(index, name)
		files = append(files, f)
		size += f.Size
	}
	if size > 256<<20 {
		return errors.New("打包前总容量不能超过 256 MB")
	}
	for _, f := range files {
		if e := r.Context().Err(); e != nil {
			return e
		}
		if _, e := j.readFile(f); e != nil {
			return e
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=dns-backups-selected-%d-%s.zip", len(files), time.Now().Format("20060102-150405")))
	z := zip.NewWriter(w)
	for _, f := range files {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
		data, e := j.readFile(f)
		if e != nil {
			return e
		}
		out, e := z.Create(backupDownloadName(f.Name))
		if e != nil {
			return e
		}
		if _, e = out.Write(data); e != nil {
			return e
		}
	}
	return z.Close()
}
func (c *Controller) backupHistory(ctx context.Context, key string, q backupRequest) (any, error) {
	db, err := c.auditReadDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	where := " FROM admin_audit WHERE json_extract(CAST(data AS TEXT),'$.scope')=? AND json_extract(CAST(data AS TEXT),'$.category')='backup'"
	args := []any{key}
	if q.Kind != "" {
		where += " AND json_extract(CAST(data AS TEXT),'$.action')=?"
		args = append(args, "backup."+q.Kind)
	}
	if q.Status != "" {
		where += " AND json_extract(CAST(data AS TEXT),'$.result')=?"
		args = append(args, q.Status)
	}
	if q.Search != "" {
		where += " AND instr(lower(CAST(data AS TEXT)),?)>0"
		args = append(args, strings.ToLower(q.Search))
	}
	var total int
	if e := tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); e != nil {
		return nil, e
	}
	a, b := rangeBackup(q.Page, q.Size, total)
	rows, e := tx.QueryContext(ctx, "SELECT data"+where+" ORDER BY at DESC,id DESC LIMIT ? OFFSET ?", append(args, b-a, a)...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := []localAudit{}
	for rows.Next() {
		var raw []byte
		var v localAudit
		if e := rows.Scan(&raw); e != nil {
			return nil, e
		}
		if e := json.Unmarshal(raw, &v); e != nil {
			return nil, e
		}
		items = append(items, v)
	}
	return map[string]any{"items": items, "total": total}, rows.Err()
}
func (c *Controller) manageBackup(w http.ResponseWriter, r *http.Request, s session, g managementGroup, j *backupJob) {
	var q backupRequest
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	if len(q.Search) > 1024 || len(q.Name) > 320 || len(q.ID) > 128 || len(q.Names) > 10000 || q.Page < 0 || q.Page > 1000000 {
		platform.Error(w, 400, errors.New("参数超出范围"))
		return
	}
	ctx := r.Context()
	if c.vault.busy.Add(1) > 8 {
		c.vault.busy.Add(-1)
		platform.Error(w, 429, errors.New("备份管理繁忙"))
		return
	}
	defer c.vault.busy.Add(-1)
	var out any
	var e error
	switch q.Op {
	case "list":
		out = c.backupList(j, q.backupListRequest)
	case "history":
		out, e = c.backupHistory(ctx, g.Key, q)
	case "times":
		settings := q.Settings
		settings.defaults()
		settings.Enabled = true
		if e = settings.validate(); e == nil {
			j.mu.Lock()
			v := j.state
			j.mu.Unlock()
			a := v.Settings
			now := time.Now()
			if !a.Enabled || a.Unit != settings.Unit || a.Every != settings.Every || a.At != settings.At || a.Weekdays != settings.Weekdays || a.MonthDay != settings.MonthDay {
				v.Next = settings.first(now)
			}
			v.Settings = settings
			times := []int64{}
			for range 5 {
				times = append(times, v.Next)
				v.advance(time.Unix(v.Next, 0))
			}
			out = times
		}
	case "upload":
		out, e = c.uploadBackup(q, s, g.Key)
	case "inspect":
		out, e = c.inspectBackup(q, j, s, g.Key)
	case "compare", "preview":
		out, e = c.previewRecovery(ctx, j, q, s, g)
	case "report":
		m, err := c.vault.lockJob(q, s, g.Key)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		defer c.vault.release(q.ID, false)
		if m.mode != "compare" && m.mode != "preview" {
			platform.Error(w, 409, errors.New("无效报告"))
			return
		}
		w.Header().Set("Content-Disposition", "attachment; filename=dns-backup-comparison-"+time.Now().Format("20060102-150405")+".json")
		c.backupLog(s, g.Key, "report", m.source, len(m.diffs.Changes), nil)
		platform.JSON(w, 200, map[string]any{"source": m.source, "time": m.created, "summary": m.diffs, "changes": m.diffs.Changes})
		return
	case "verify_all":
		j.mu.Lock()
		for _, f := range j.state.Files {
			q.Names = append(q.Names, f.Name)
		}
		j.mu.Unlock()
		q.Op = "verify"
		out, e = j.updateFiles(ctx, q, s.User)
		c.backupLog(s, g.Key, "verify", "全部备份", len(q.Names), e)
		c.backupSignals(j)
	case "diff":
		out, e = c.diffPage(q, s, g.Key)
	case "discard":
		e = c.dropBackup(ctx, s, g.Key, q.ID)
		out = true
	case "arm", "apply", "result":
		out, e = c.finishRecovery(ctx, j, g, q, s)
		if q.Op == "apply" && e != nil {
			if _, ok := j.getReceipt(q.ID); !ok {
				c.backupLog(s, g.Key, "restore", q.ID, 1, e)
			}
		}
	case "zip":
		e = c.downloadZIP(w, r, j, q)
		c.backupLog(s, g.Key, q.Op, fmt.Sprintf("备份 ZIP · %d 份", len(q.Names)), len(q.Names), e)
		if e != nil && w.Header().Get("Content-Type") != "application/zip" {
			platform.Error(w, 409, e)
		}
		return
	case "scan", "repair", "protect", "verify", "note", "delete_plan", "delete":
		if q.Op == "delete" {
			m, err := c.vault.lockJob(q, s, g.Key)
			if err != nil {
				platform.Error(w, 409, err)
				return
			}
			defer c.vault.release(q.ID, true)
			if m.mode != "delete" || time.Since(m.created) < 3*time.Second || time.Since(m.created) > 120*time.Second || m.digest != model.Hash([]any{q.Token, q.Names}) {
				platform.Error(w, 409, errors.New("删除预览失效或确认时间不足"))
				return
			}
		}
		out, e = j.updateFiles(ctx, q, s.User)
		if e == nil && q.Op == "delete_plan" {
			id := operationID()
			e = c.vault.put(id, &backupSession{mode: "delete", owner: sessionOwner(s), group: g.Key, digest: model.Hash([]any{q.Token, q.Names})})
			if e == nil {
				out.(map[string]any)["id"] = id
			}
		}
		if q.Op != "delete_plan" {
			act := q.Op
			if q.Op == "protect" && !q.Protected {
				act = "unprotect"
			}
			label := fmt.Sprintf("%d 份备份", len(q.Names))
			if len(q.Names) > 0 {
				label = strings.Join(q.Names, "、")
			}
			c.backupLog(s, g.Key, act, label, len(q.Names), e)
			c.backupSignals(j)
		}
	default:
		e = errors.New("未知备份管理操作")
	}
	if e != nil {
		platform.Error(w, 409, e)
		return
	}
	platform.JSON(w, 200, out)
}

// 后台完整性校验只更新校验时间，不能使管理员正在使用的选择失效。
func filesToken(s backupState) string {
	type entry struct {
		Name, Digest, Note string
		Protected          bool
	}
	rows := make([]entry, 0, len(s.Files))
	for _, v := range s.Files {
		rows = append(rows, entry{v.Name, v.Digest, v.Note, v.Protected})
	}
	return model.Hash([]any{s.Key, rows})
}
