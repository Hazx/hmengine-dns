// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hmengine-dns/controller/internal/model"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const catalogName = "files.json"
const indexPending = "index.pending"

type backupOutcome struct {
	Time     int64  `json:"time"`
	Success  int64  `json:"success"`
	ID       string `json:"id"`
	File     string `json:"file,omitempty"`
	Error    string `json:"error,omitempty"`
	Duration int64  `json:"duration"`
}
type restoreReceipt struct {
	ID          string `json:"id"`
	Actor       string `json:"actor"`
	Target      string `json:"target"`
	Pre         string `json:"pre"`
	Source      string `json:"source"`
	Result      string `json:"result"`
	Revision    uint64 `json:"revision"`
	Fingerprint string `json:"fingerprint"`
	At          int64  `json:"at"`
}
type fileIndex struct {
	Key   string       `json:"key"`
	Files []backupFile `json:"files"`
}
type indexTransaction struct {
	Schedule backupState
	Catalog  fileIndex
	Removed  []backupFile
	Actor    string
	Hash     string
}

func bytesDigest(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }
func backupDefaults(c *Config) error {
	if runtime.GOOS == "linux" && eventDatabase == "/var/lib/hmengine-dns/events.db" {
		rel, e := filepath.Rel("/var/lib/hmengine-dns", c.BackupDir)
		if e != nil || !filepath.IsLocal(rel) || rel == "." {
			return errors.New("backup_dir 必须是控制器数据根目录内的子目录")
		}
	}
	if c.MinBackupSpace == "" {
		c.MinBackupSpace = "1GB"
	}
	raw := strings.ToUpper(strings.TrimSpace(c.MinBackupSpace))
	if !strings.HasSuffix(raw, "GB") && !strings.HasSuffix(raw, "MB") {
		return errors.New("备份预留空间请使用 MB 或 GB")
	}
	n, e := strconv.ParseUint(strings.TrimSpace(raw[:len(raw)-2]), 10, 32)
	if e != nil || n == 0 {
		return errors.New("备份预留空间须为正整数")
	}
	c.reserve = n << 20
	if strings.HasSuffix(raw, "GB") {
		c.reserve = n << 30
	}
	if c.BackupAlert == 0 {
		c.BackupAlert = 85
	}
	if c.BackupCritical == 0 {
		c.BackupCritical = 95
	}
	if c.VerifyInterval == 0 {
		c.VerifyInterval = 24 * time.Hour
	}
	if c.VerifyWorkers == 0 {
		c.VerifyWorkers = 1
	}
	if c.BackupGrace == 0 {
		c.BackupGrace = 30 * time.Minute
	}
	if c.BackupAlert < 1 || c.BackupCritical > 100 || c.BackupAlert >= c.BackupCritical || c.VerifyInterval < time.Minute || c.VerifyWorkers < 1 || c.VerifyWorkers > 8 || c.BackupGrace < time.Minute {
		return errors.New("请核对备份容量告警阈值、校验周期、并发数和逾期宽限")
	}
	return nil
}
func (j *backupJob) checkSpace(extra uint64) error {
	if err := backupDir(j.dir); err != nil {
		return err
	}
	_, avail, e := diskCapacity(j.dir)
	if e != nil {
		return e
	}
	if avail < j.reserve+extra+(1<<20) {
		return errors.New("磁盘可用空间不足，无法保留最低预留空间")
	}
	return nil
}
func describeFile(b model.Backup, data []byte) backupFile {
	f := backupFile{Size: int64(len(data)), Digest: bytesDigest(data), Revision: b.State.Revision, DNSRevision: b.State.DNSRevision, Content: model.Hash(b.State)}
	if m := b.Meta; m != nil {
		f.Backend = m.Backend
		f.BackendVersion = m.BackendVersion
		f.ControllerVersion = m.ControllerVersion
		f.Actor = m.Actor
		f.Created = m.Created
	}
	return f
}
func (f backupFile) kind() string {
	if f.Kind != "" {
		return f.Kind
	}
	if f.Auto {
		return "auto"
	}
	return "manual"
}
func (j *backupJob) reserved(name string) bool {
	for _, r := range j.state.Receipts {
		if r.Result == "unknown" && (r.Pre == name || r.Source == name) {
			return true
		}
	}
	return false
}
func indexName(name string) bool {
	return slices.Contains([]string{backupIndex, catalogName, indexPending, "schedule.prev", "files.prev"}, name)
}
func readIndex(dir, name string) ([]byte, error) {
	if !indexName(name) {
		return nil, errors.New("索引路径错误")
	}
	p := filepath.Join(dir, name)
	info, e := os.Lstat(p)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > 128<<20 {
		return nil, errors.New("索引类型或长度无效")
	}
	f, e := os.Open(p)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	actual, e := f.Stat()
	if e != nil || !os.SameFile(info, actual) {
		return nil, errors.New("索引已变化")
	}
	return io.ReadAll(io.LimitReader(f, 128<<20))
}
func checkIndex(s *backupState, key string) error {
	s.Settings.defaults()
	if s.Key != key || s.Settings.validate() != nil || s.Settings.Enabled != (s.Next > 0) {
		return errors.New("计划无效或管理对象不匹配")
	}
	seen := map[string]bool{}
	for i, f := range s.Files {
		if !validBackupName(f) || seen[f.Name] || f.Size < 1 || f.Size > backupMaxSize || !backupGroupName.MatchString(f.Digest) {
			return errors.New("备份文件登记信息无效")
		}
		if f.Kind == "" {
			s.Files[i].Kind = f.kind()
		}
		seen[f.Name] = true
	}
	return nil
}
func (j *backupJob) loadIndex(key string) (backupState, error) {
	s := j.state
	if data, e := readIndex(j.dir, indexPending); e == nil {
		var tx indexTransaction
		if json.Unmarshal(data, &tx) != nil || tx.Schedule.Key != key || tx.Catalog.Key != key || tx.Schedule.Catalog != model.Hash(tx.Catalog) {
			return s, errors.New("上次备份登记异常，请扫描并修复")
		}
		signature := tx.Hash
		tx.Hash = ""
		if signature != model.Hash(tx) {
			return s, errors.New("上次登记日志不完整")
		}
		candidate := tx.Schedule
		candidate.Files = tx.Catalog.Files
		if e = checkIndex(&candidate, key); e != nil {
			return s, e
		}
		// 中断后只补写清单。没有完成物理删除的文件会作为未登记项提示，不能自动删除。
		if e = j.installIndex(tx); e != nil {
			return s, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return s, e
	}
	raw, e := readIndex(j.dir, backupIndex)
	if errors.Is(e, os.ErrNotExist) {
		if _, err := os.Lstat(filepath.Join(j.dir, catalogName)); !errors.Is(err, os.ErrNotExist) {
			return s, errors.New("计划文件缺失")
		}
		return s, nil
	}
	if e != nil {
		return s, e
	}
	if json.Unmarshal(raw, &s) != nil {
		return s, errors.New("备份计划损坏，请核对 schedule.json")
	}
	if s.Catalog != "" {
		data, err := readIndex(j.dir, catalogName)
		var cat fileIndex
		if err != nil || json.Unmarshal(data, &cat) != nil || cat.Key != key || s.Catalog != model.Hash(cat) {
			return s, errors.New("备份清单缺失或摘要不匹配")
		}
		s.Files = cat.Files
	}
	if err := checkIndex(&s, key); err != nil {
		return s, err
	}
	if s.Last > 0 && s.Automatic.Time == 0 && s.Manual.Time == 0 {
		dst := &s.Manual
		if s.LastAuto {
			dst = &s.Automatic
		}
		dst.Time = s.Last
		dst.Error = s.LastError
		if dst.Error == "" {
			dst.Success = s.Last
		}
	}
	for _, f := range s.Files {
		if f.Auto {
			s.Automatic.Success = max(s.Automatic.Success, f.Created)
		} else if f.kind() == "manual" {
			s.Manual.Success = max(s.Manual.Success, f.Created)
		}
	}
	return s, nil
}
func rescueBackup(base, key string, problem error) (*backupJob, error) {
	if !backupGroupName.MatchString(key) || backupDir(base) != nil {
		return nil, problem
	}
	j := &backupJob{dir: filepath.Join(base, key), root: base, problem: problem.Error(), state: backupState{Key: key, Settings: defaultBackupSettings()}}
	if backupDir(j.dir) != nil {
		return nil, problem
	}
	for _, pair := range [][2]string{{backupIndex, catalogName}, {"schedule.prev", "files.prev"}} {
		var state backupState
		src, e := readIndex(j.dir, pair[0])
		if e != nil || json.Unmarshal(src, &state) != nil || state.Key != key {
			continue
		}
		if state.Catalog != "" {
			raw, err := readIndex(j.dir, pair[1])
			var cat fileIndex
			if err != nil || json.Unmarshal(raw, &cat) != nil || cat.Key != key || state.Catalog != model.Hash(cat) {
				continue
			}
			state.Files = cat.Files
		}
		if checkIndex(&state, key) == nil {
			j.state = state
			for i := range j.state.Files {
				j.state.Files[i].Protected = true
			}
			break
		}
	}
	return j, nil
}
func (j *backupJob) installIndex(tx indexTransaction) error {
	cat, _ := json.Marshal(tx.Catalog)
	sched, _ := json.Marshal(tx.Schedule)
	if err := writeBackupAtomic(j.dir, catalogName, cat); err != nil {
		return err
	}
	if err := writeBackupAtomic(j.dir, backupIndex, sched); err != nil {
		return err
	}
	for name, expected := range map[string][]byte{catalogName: cat, backupIndex: sched} {
		if data, e := readIndex(j.dir, name); e != nil || !bytes.Equal(data, expected) {
			return errors.New("清单落盘后复核失败")
		}
	}
	return os.Remove(filepath.Join(j.dir, indexPending))
}

// 检测运行中被替换或丢失的文件，避免用缓存中的旧状态覆盖外部改动。
func (j *backupJob) indexHealth() error {
	if j.problem != "" {
		return errors.New(j.problem)
	}
	if j.state.Catalog == "" {
		return nil
	}
	catalog, e := readIndex(j.dir, catalogName)
	if e != nil || bytesDigest(catalog) != j.state.Catalog {
		return errors.New("清单内容已改变，请先扫描并修复")
	}
	raw, e := readIndex(j.dir, backupIndex)
	var plan backupState
	if e != nil || json.Unmarshal(raw, &plan) != nil || plan.Key != j.state.Key || plan.Catalog != j.state.Catalog || plan.Revision != j.state.Revision || plan.Settings != j.state.Settings {
		return errors.New("备份计划已改变，请先核对索引")
	}
	return nil
}
func (j *backupJob) commit(s backupState) error { return j.commitDelete(s, nil, "") }
func (j *backupJob) commitDelete(s backupState, removed []backupFile, actor string) error {
	return j.commitFiles(s, removed, actor, nil)
}
func (j *backupJob) commitFiles(s backupState, removed []backupFile, actor string, onRemoved func(backupFile)) error {
	if j.problem != "" {
		return errors.New("索引异常，请先在存储管理核对修复")
	}
	if err := backupDir(j.dir); err != nil {
		return err
	}
	if err := j.indexHealth(); err != nil {
		j.problem = err.Error()
		return err
	}
	if err := checkIndex(&s, j.state.Key); err != nil {
		return err
	}
	cat := fileIndex{s.Key, s.Files}
	s.Catalog = model.Hash(cat)
	scratch := s
	scratch.Files = nil
	tx := indexTransaction{Schedule: scratch, Catalog: cat, Removed: removed, Actor: actor}
	tx.Hash = model.Hash(tx)
	data, e := json.Marshal(tx)
	if e != nil {
		return e
	}
	if len(data) > 128<<20 {
		return errors.New("文件清单超过安全上限，请先整理备份")
	}
	if j.state.Catalog != "" || j.state.Revision != 0 || len(j.state.Files) > 0 {
		old := j.state
		prior := fileIndex{old.Key, old.Files}
		old.Catalog = model.Hash(prior)
		old.Files = nil
		for _, v := range []struct {
			name  string
			value any
		}{{"files.prev", prior}, {"schedule.prev", old}} {
			buf, _ := json.Marshal(v.value)
			if err := writeBackupAtomic(j.dir, v.name, buf); err != nil {
				return err
			}
		}
	}
	if e = writeBackupAtomic(j.dir, indexPending, data); e != nil {
		return e
	}
	if e = j.installIndex(tx); e != nil {
		j.problem = e.Error()
		return e
	}
	j.state = s
	for _, f := range removed {
		if e = j.remove(f, actor); e != nil {
			return fmt.Errorf("清单已更新，文件删除失败，请扫描目录：%w", e)
		}
		if onRemoved != nil {
			onRemoved(f)
		}
	}
	return nil
}

func (j *backupJob) inspect(f backupFile) (backupFile, *model.Backup) {
	raw, e := j.readFile(f)
	f.Verified = time.Now().Unix()
	f.Status = "corrupt"
	if errors.Is(e, os.ErrNotExist) {
		f.Status = "missing"
	}
	if e != nil {
		return f, nil
	}
	var b model.Backup
	if json.Unmarshal(raw, &b) != nil {
		return f, nil
	}
	if b.Format != "hmengine-dns/1" && b.Format != "hmengine-dns/2" {
		f.Status = "unsupported"
		return f, nil
	}
	if b.Validate() != nil {
		return f, nil
	}
	if b.Meta != nil && (b.Meta.Group != filepath.Base(j.dir) || b.Meta.Kind != f.kind()) {
		f.Status = "foreign"
		return f, nil
	}
	f.Status = "ok"
	f.Content = model.Hash(b.State)
	f.Revision = b.State.Revision
	f.DNSRevision = b.State.DNSRevision
	return f, &b
}
func (j *backupJob) prune() error { return j.pruneKind("auto", time.Now()) }
func (j *backupJob) pruneKind(kind string, now time.Time) error {
	s := j.state
	limit, days := s.Settings.Keep, s.Settings.AutoDays
	switch kind {
	case "manual":
		limit, days = 0, s.Settings.ManualDays
		if days == 0 {
			return nil
		}
	case "pre":
		limit, days = s.Settings.PreKeep, 0
	}
	eligible := 0
	aged := false
	for _, f := range s.Files {
		if f.kind() == kind && !f.Protected && !j.reserved(f.Name) {
			eligible++
			if days > 0 && now.Unix()-f.Created > int64(days)*86400 {
				aged = true
			}
		}
	}
	if !aged && (limit == 0 || eligible <= limit) {
		return nil
	}
	kept := make([]backupFile, 0, len(s.Files))
	var removed []backupFile
	count := 0
	for _, v := range s.Files {
		if v.kind() != kind || v.Protected || j.reserved(v.Name) {
			kept = append(kept, v)
			continue
		}
		// 清理前复核每一个生效的保留名额，损坏或缺失文件均不抵扣。
		f, b := j.inspect(v)
		if v.Verified > 0 && v.Status == "ok" && f.Status == "ok" {
			f.Verified = v.Verified
		}
		if b == nil {
			s.Warning = "存在缺失或损坏的备份，已保留登记并跳过清理"
			kept = append(kept, f)
			continue
		}
		count++
		if limit > 0 && count > limit || days > 0 && now.Unix()-f.Created > int64(days)*86400 && count > 1 {
			removed = append(removed, f)
			continue
		}
		kept = append(kept, f)
	}
	s.Files = kept
	s.Pruned = now.Unix()
	return j.commitFiles(s, removed, "scheduler", j.onPrune)
}
