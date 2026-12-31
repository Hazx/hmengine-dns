// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"hmengine-dns/controller/internal/model"
)

type scanItem struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Size      int64  `json:"size"`
	Digest    string `json:"digest"`
	Duplicate string `json:"duplicate,omitempty"`
	CanAdd    bool   `json:"can_add"`
}
type directoryScan struct {
	Items   []scanItem `json:"items"`
	Total   int        `json:"total"`
	Token   string     `json:"token"`
	Problem string     `json:"problem,omitempty"`
	files   map[string]backupFile
}

func readOrphan(dir, key, name string) (backupFile, string) {
	f := backupFile{Name: name}
	match := backupFileName.FindStringSubmatch(name)
	if match == nil {
		match = legacyBackupFileName.FindStringSubmatch(name)
	}
	if match == nil {
		return f, "unknown"
	}
	f.Kind = match[1]
	f.Auto = f.Kind == "auto"
	p := filepath.Join(dir, name)
	info, e := os.Lstat(p)
	if e != nil || !info.Mode().IsRegular() || info.Size() > backupMaxSize {
		return f, "corrupt"
	}
	fd, e := os.Open(p)
	if e != nil {
		return f, "corrupt"
	}
	defer fd.Close()
	same, e := fd.Stat()
	if e != nil || !os.SameFile(info, same) {
		return f, "corrupt"
	}
	raw, e := io.ReadAll(io.LimitReader(fd, backupMaxSize+1))
	var b model.Backup
	if e != nil || len(raw) > backupMaxSize || json.Unmarshal(raw, &b) != nil {
		return f, "corrupt"
	}
	if b.Format != "hmengine-dns/1" && b.Format != "hmengine-dns/2" {
		return f, "unsupported"
	}
	if b.Validate() != nil {
		return f, "corrupt"
	}
	f.Size = int64(len(raw))
	f.Digest = bytesDigest(raw)
	f.Content = model.Hash(b.State)
	if b.Meta == nil {
		return f, "legacy"
	}
	if b.Meta.Group != key || b.Meta.Kind != f.Kind {
		return f, "foreign"
	}
	desc := describeFile(b, raw)
	desc.Name = name
	desc.Kind = f.Kind
	desc.Auto = f.Auto
	desc.Status = "ok"
	desc.Verified = time.Now().Unix()
	// 重建时无法确认原保护标记，默认加锁，管理员确认后再解除。
	desc.Protected = true
	return desc, "orphan"
}
func (j *backupJob) scan(ctx context.Context) (directoryScan, error) {
	var result directoryScan
	if e := j.indexHealth(); e != nil {
		j.problem = e.Error()
	}
	result.Problem = j.problem
	result.files = map[string]backupFile{}
	if err := backupDir(j.dir); err != nil {
		return result, err
	}
	entries, e := os.ReadDir(j.dir)
	if e != nil {
		return result, e
	}
	seen := map[string]string{}
	add := func(f backupFile, status string) {
		v := scanItem{Name: f.Name, Size: f.Size, Digest: f.Digest, Status: status, CanAdd: status == "orphan"}
		if f.Content != "" {
			v.Duplicate = seen[f.Content]
			if v.Duplicate == "" {
				seen[f.Content] = f.Name
			}
		}
		result.Items = append(result.Items, v)
		result.files[f.Name] = f
	}
	for _, f := range j.state.Files {
		if e := ctx.Err(); e != nil {
			return result, e
		}
		x, _ := j.inspect(f)
		add(x, x.Status)
	}
	for _, file := range entries {
		if e := ctx.Err(); e != nil {
			return result, e
		}
		name := file.Name()
		if _, ok := result.files[name]; ok || indexName(name) {
			continue
		}
		if strings.HasPrefix(name, ".pending-") {
			add(backupFile{Name: name}, "temporary")
			continue
		}
		if !file.Type().IsRegular() {
			add(backupFile{Name: name}, "unknown")
			continue
		}
		f, status := readOrphan(j.dir, j.state.Key, name)
		add(f, status)
	}
	result.Total = len(result.Items)
	result.Token = scanToken(j, result)
	return result, nil
}
func (j *backupJob) repair(ctx context.Context, token string, names []string) error {
	scan, err := j.scan(ctx)
	if err != nil {
		return err
	}
	if token == "" || token != scan.Token {
		return errors.New("目录内容变化，请重新扫描")
	}
	s := j.state
	s.Files = slices.Clone(s.Files)
	for i, v := range s.Files {
		s.Files[i] = scan.files[v.Name]
	}
	selected := map[string]bool{}
	for _, name := range names {
		v, ok := scan.files[name]
		if !ok || selected[name] || !slices.ContainsFunc(scan.Items, func(x scanItem) bool { return x.Name == name && x.CanAdd }) {
			return errors.New("仅可登记已验证来源且属于当前对象的未登记备份")
		}
		selected[name] = true
		s.Files = append(s.Files, v)
	}
	slices.SortStableFunc(s.Files, func(a, b backupFile) int {
		if a.Created > b.Created {
			return -1
		}
		if a.Created < b.Created {
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	s.Scanned = time.Now().Unix()
	if j.problem != "" {
		// 故障清单保留为证据，不删除或覆盖无法识别的文件。
		for _, name := range []string{backupIndex, catalogName, indexPending} {
			if data, e := readIndex(j.dir, name); e == nil {
				if e = writeBackupAtomic(j.dir, name+"-saved-"+operationID(), data); e != nil {
					return e
				}
			} else if !errors.Is(e, os.ErrNotExist) {
				return e
			}
		}
		s.Settings.Enabled = false
		s.Next = 0
		s.Retries = 0
		s.RetryAt = 0
		s.Revision++
		s.Warning = "索引已重建，请核对并重新启用定时任务"
	}
	original := j.problem
	originalCatalog := j.state.Catalog
	if original != "" {
		j.state.Catalog = ""
	}
	j.problem = ""
	if err = j.commit(s); err != nil {
		if j.problem == "" {
			j.state.Catalog = originalCatalog
			j.problem = original
		}
		return err
	}
	return nil
}

type diskInfo struct {
	Total     uint64  `json:"total"`
	Available uint64  `json:"available"`
	Reserve   uint64  `json:"reserve"`
	Percent   float64 `json:"percent"`
	Error     string  `json:"error,omitempty"`
}

func (j *backupJob) disk() diskInfo {
	total, free, err := diskCapacity(j.dir)
	v := diskInfo{Total: total, Available: free, Reserve: j.reserve}
	if err != nil || total == 0 {
		v.Error = "无法获取备份目录磁盘容量"
	} else {
		v.Percent = float64(total-free) * 100 / float64(total)
	}
	return v
}
func (c *Controller) backupSignals(j *backupJob) {
	j.mu.Lock()
	s := j.state
	problem := j.problem
	disk := j.disk()
	j.mu.Unlock()
	bad, unknown := false, false
	for _, f := range s.Files {
		bad = bad || f.Status != "" && f.Status != "ok" && f.Status != "unchecked"
	}
	for _, r := range s.Receipts {
		unknown = unknown || r.pending()
	}
	planned := s.Next
	if s.Missed != 0 {
		planned = s.Missed
	}
	late := s.Settings.Enabled && planned > 0 && time.Since(time.Unix(planned, 0)) > c.Config.BackupGrace
	critical := disk.Error == "" && (disk.Percent >= float64(c.Config.BackupCritical) || disk.Available < disk.Reserve)
	node := "控制器 · " + s.Key
	c.metricsMu.Lock()
	for kind, active := range map[string]bool{
		"backup_exhausted": s.Settings.Enabled && s.Automatic.Error != "" && s.RetryAt == 0 && s.Failures > 0,
		"backup_late":      late, "backup_damaged": bad, "backup_directory": disk.Error != "", "backup_index": problem != "",
		"backup_space": !critical && disk.Percent >= float64(c.Config.BackupAlert), "backup_full": critical,
		"backup_cleanup": s.Warning != "", "backup_uncertain": unknown,
	} {
		c.alert(node, kind, active, nil)
	}
	c.metricsMu.Unlock()
	c.flushEvents()
}
func (c *Controller) probeBackup(ctx context.Context, j *backupJob, now time.Time) {
	j.mu.Lock()
	if j.running || j.checking || j.lastProbe > now.Unix()-30 {
		j.mu.Unlock()
		return
	}
	j.lastProbe = now.Unix()
	if e := j.indexHealth(); e != nil {
		j.problem = e.Error()
	}
	check := j.problem == "" && len(j.state.Files) > 0 && now.Unix()-j.state.Checked >= int64(c.Config.VerifyInterval/time.Second)
	if !check {
		j.mu.Unlock()
		c.backupSignals(j)
		return
	}
	j.checking = true
	state := j.state
	state.Files = slices.Clone(state.Files)
	j.mu.Unlock()
	for i, f := range state.Files {
		if ctx.Err() != nil {
			break
		}
		state.Files[i], _ = j.inspect(f)
		if i%16 == 15 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	j.mu.Lock()
	if ctx.Err() == nil {
		state.Checked = now.Unix()
		if err := j.commit(state); err != nil {
			j.problem = "保存校验状态失败 · " + err.Error()
		}
	}
	j.checking = false
	problem := j.problem
	j.mu.Unlock()
	if ctx.Err() == nil {
		var issue error
		if problem != "" {
			issue = errors.New(problem)
		}
		log := newLocal(session{User: "scheduler"}, "backup", "backup.verify", "周期完整性校验")
		log.Group = state.Key
		log.Source = "auto"
		log.Risk = "normal"
		log.Count = len(state.Files)
		if issue != nil {
			log.Note = issue.Error()
			log.Result = "failed"
		} else if slices.ContainsFunc(state.Files, func(v backupFile) bool { return v.Status != "ok" }) {
			log.Note = "存在异常备份"
			log.Result = "failed"
		}
		c.recordLocal(log)
	}
	c.backupSignals(j)
}

type backupListRequest struct {
	Search, Kind, Status, Protect, Sort, Dir string
	From, To                                 int64
	Page, Size                               int
}

func rangeBackup(page, size, n int) (int, int) {
	if size < 1 || size > 200 {
		size = 25
	}
	page = max(1, min(page, max(1, (n+size-1)/size)))
	start := (page - 1) * size
	return start, min(start+size, n)
}
func (c *Controller) backupList(j *backupJob, q backupListRequest) map[string]any {
	j.mu.Lock()
	s := j.state
	dir, problem, running, checking := j.dir, j.problem, j.running, j.checking
	j.mu.Unlock()
	list := []backupFile{}
	count := map[string]int{}
	used := map[string]int64{}
	for _, f := range s.Files {
		k := f.kind()
		count[k]++
		used[k] += f.Size
		used["all"] += f.Size
		if f.Protected {
			count["protected"]++
			used["protected"] += f.Size
		}
		if f.Status == "" {
			f.Status = "unchecked"
		}
		bad := f.Status != "ok" && f.Status != "unchecked"
		if bad {
			count["bad"]++
		}
		if q.Kind != "" && k != q.Kind || q.Status != "" && q.Status != f.Status && !(q.Status == "bad" && bad) || q.Protect == "yes" && !f.Protected || q.Protect == "no" && f.Protected || q.From > 0 && f.Created < q.From || q.To > 0 && f.Created > q.To {
			continue
		}
		if q.Search != "" && !strings.Contains(strings.ToLower(fmt.Sprint(f.Name, " ", f.Note, " ", f.Actor, " ", f.Backend, " ", f.BackendVersion, " ", f.ControllerVersion, " ", f.Revision, " ", f.DNSRevision)), strings.ToLower(q.Search)) {
			continue
		}
		list = append(list, f)
	}
	sort.SliceStable(list, func(i, k int) bool {
		a, b := list[i], list[k]
		if q.Dir != "asc" {
			a, b = b, a
		}
		switch q.Sort {
		case "name":
			return a.Name < b.Name
		case "kind":
			return a.kind() < b.kind()
		case "revision":
			return a.Revision < b.Revision
		case "dns_revision":
			return a.DNSRevision < b.DNSRevision
		case "size":
			return a.Size < b.Size
		case "actor":
			return a.Actor < b.Actor
		case "backend":
			return a.Backend < b.Backend
		case "backend_version":
			return a.BackendVersion < b.BackendVersion
		case "controller_version":
			return a.ControllerVersion < b.ControllerVersion
		case "protected":
			return !a.Protected && b.Protected
		case "note":
			return a.Note < b.Note
		case "status":
			return a.Status < b.Status
		}
		return a.Created < b.Created
	})
	start, end := rangeBackup(q.Page, q.Size, len(list))
	total := len(s.Files)
	s.Catalog = filesToken(s)
	s.Files = nil
	receipts := s.Receipts
	s.Receipts = nil
	var pending []restoreReceipt
	for _, v := range receipts {
		if v.pending() {
			v.Fingerprint = ""
			pending = append(pending, v)
		}
	}
	return map[string]any{"job": s, "total": total, "count": count, "used": used, "matched": len(list), "files": list[start:end], "directory": dir, "root": c.Config.BackupDir, "disk": j.disk(), "running": running, "checking": checking, "problem": problem, "pending": pending, "grace": int64(c.Config.BackupGrace.Seconds()), "now": time.Now().Unix(), "interval": int64(c.Config.VerifyInterval.Seconds())}
}

func scanKey(key, catalog, problem string, items []scanItem) string {
	return model.Hash([]any{key, catalog, problem, items})
}

func (c *Controller) backupSummary() map[string]int {
	out := map[string]int{}
	c.backups.mu.Lock()
	var jobs []*backupJob
	for _, j := range c.backups.jobs {
		jobs = append(jobs, j)
	}
	c.backups.mu.Unlock()
	for _, j := range jobs {
		if !j.mu.TryLock() {
			out["busy"]++
			continue
		}
		st := j.state
		if st.Settings.Enabled {
			out["enabled"]++
		}
		if j.running || j.checking {
			out["busy"]++
		}
		if j.problem != "" || st.Warning != "" || st.Settings.Enabled && (st.Automatic.Error != "" || st.Missed != 0) || slices.ContainsFunc(st.Files, func(f backupFile) bool { return f.Status != "" && f.Status != "ok" && f.Status != "unchecked" }) {
			out["issues"]++
		}
		if st.Automatic.Success > 0 {
			out["last"] = max(out["last"], int(st.Automatic.Success))
		}
		j.mu.Unlock()
	}
	return out
}
