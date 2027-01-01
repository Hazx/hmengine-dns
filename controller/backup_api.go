// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func (c *Controller) registerBackups(mux *http.ServeMux) {
	for _, route := range []string{"POST /api/backups/manage", "GET /api/backups", "PUT /api/backups/settings", "POST /api/backups/run", "GET /api/backups/file", "DELETE /api/backups/file"} {
		mux.HandleFunc(route, c.auth("write", c.backupAPI))
	}
}

func (c *Controller) backupAPI(w http.ResponseWriter, r *http.Request, s session) {
	q := r.URL.Query()
	key := q.Get("group")
	group, _, err := c.managementTarget(r.Context(), q.Get("node"), false, key)
	// 主节点不可用时，仍允许管理员下载该管理对象的历史备份。
	if !backupGroupName.MatchString(key) || group.Key != key || group.Mode == "unknown" {
		platform.Error(w, 400, errors.New("请先选择有效的管理对象"))
		return
	}
	if err != nil && group.ReadNode != "" {
		platform.Error(w, 503, err)
		return
	}
	j, err := c.backupJob(key, time.Now())
	if err != nil {
		platform.Error(w, 503, fmt.Errorf("备份目录 %s 不可用：%w", c.Config.BackupDir, err))
		return
	}
	if r.URL.Path == "/api/backups/manage" {
		c.manageBackup(w, r, s, group, j)
		return
	}
	defer c.trackBackup(w, r, s, j)()
	switch r.URL.Path {
	case "/api/backups/settings":
		var req struct {
			Settings backupSettings `json:"settings"`
			Revision uint64         `json:"revision"`
		}
		if err := platform.Decode(w, r, &req); err != nil {
			platform.Error(w, 400, err)
			return
		}
		if err := j.configure(req.Settings, req.Revision, s.User, time.Now()); err != nil {
			platform.Error(w, 409, err)
			return
		}
		if !req.Settings.Enabled {
			c.backupAlert(key, false, false)
		}
	case "/api/backups/run":
		var req struct {
			Note      string
			Protected bool
		}
		if err := platform.Decode(w, r, &req); err != nil || len(req.Note) > 2048 {
			platform.Error(w, 400, errors.New("备注最多 2048 字节"))
			return
		}
		if !j.start(false, time.Now()) {
			platform.Error(w, 409, errors.New("该管理对象正在备份"))
			return
		}
		if err := c.makeBackup(r.Context(), j, false, s.User, req.Note, req.Protected); err != nil {
			platform.Error(w, 503, err)
			return
		}
	case "/api/backups/file":
		name := q.Get("name")
		remove := r.Method == http.MethodDelete
		if remove {
			platform.Error(w, 409, errors.New("请通过文件管理预览并确认删除"))
			return
		}
		raw, err := j.file(name, s.User, remove)
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
		if !remove {
			log.Printf("备份审计 操作=读取 用户=%q 对象=%s 文件=%q", s.User, key, name)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", backupDownloadName(name)))
			w.Write(raw)
			return
		}
	}
	if q.Get("compact") == "1" {
		platform.JSON(w, 200, c.backupList(j, backupListRequest{Size: 1}))
		return
	}
	j.mu.Lock()
	state, running := j.state, j.running
	state.Receipts = nil
	j.mu.Unlock()
	zone := time.Now().Format("MST (UTC-07:00)")
	platform.JSON(w, 200, struct {
		backupState
		Directory string `json:"directory"`
		Zone      string `json:"zone"`
		Running   bool   `json:"running"`
	}{state, j.dir, zone, running})
}

// 只调整下载名，保留历史备份在目录和索引中的原名。
func backupDownloadName(name string) string {
	if strings.HasPrefix(name, "dns-") {
		return name
	}
	return "dns-" + strings.TrimPrefix(name, "hmengine-dns-")
}
