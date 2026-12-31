// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sync"
	"time"

	"hmengine-dns/controller/internal/model"
)

// 为恢复请求中的操作标识、版本和操作者预留空间。
const backupMaxSize = 16 << 20
const backupIndex = "schedule.json"

var backupGroupName = regexp.MustCompile(`^[a-f0-9]{64}$`)
var backupFileName = regexp.MustCompile(`^dns-bk-all-(auto|manual|pre)-[0-9]{8}-[0-9]{6}-[a-f0-9]{6}\.json$`)
var legacyBackupFileName = regexp.MustCompile(`^hmengine-dns-(auto|manual)-[0-9]{8}-[0-9]{6}-[a-f0-9]{16}\.json$`)

type backupFile struct {
	Kind              string `json:"kind,omitempty"`
	Note              string `json:"note,omitempty"`
	Protected         bool   `json:"protected,omitempty"`
	Status            string `json:"status,omitempty"`
	Verified          int64  `json:"verified,omitempty"`
	Actor             string `json:"actor,omitempty"`
	Backend           string `json:"backend,omitempty"`
	BackendVersion    string `json:"backend_version,omitempty"`
	ControllerVersion string `json:"controller_version,omitempty"`
	Revision          uint64 `json:"revision,omitempty"`
	DNSRevision       uint64 `json:"dns_revision,omitempty"`
	Content           string `json:"content,omitempty"`
	Name              string `json:"name"`
	Created           int64  `json:"created"`
	Size              int64  `json:"size"`
	Auto              bool   `json:"auto"`
	Digest            string `json:"digest"`
}

type backupState struct {
	Catalog   string           `json:"catalog,omitempty"`
	Automatic backupOutcome    `json:"automatic"`
	Manual    backupOutcome    `json:"manual"`
	Failures  int              `json:"failures"`
	Missed    int64            `json:"missed"`
	Scanned   int64            `json:"scanned"`
	Checked   int64            `json:"checked"`
	Pruned    int64            `json:"pruned"`
	Receipts  []restoreReceipt `json:"receipts,omitempty"`
	Key       string           `json:"key"`
	Settings  backupSettings   `json:"settings"`
	Revision  uint64           `json:"revision"`
	Next      int64            `json:"next"`
	RetryAt   int64            `json:"retry_at"`
	Retries   int              `json:"retries"`
	Last      int64            `json:"last"`
	LastAuto  bool             `json:"last_auto"`
	LastError string           `json:"last_error"`
	Warning   string           `json:"warning"`
	Files     []backupFile     `json:"files"`
}

type backupJob struct {
	onPrune   func(backupFile)
	problem   string
	runningID string
	checking  bool
	lastProbe int64
	reserve   uint64
	root      string
	mu        sync.Mutex
	dir       string
	state     backupState
	running   bool
}

func backupDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("请为当前操作系统设置绝对路径 backup_dir")
	}
	for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
		if info, e := os.Lstat(p); e == nil && info.Mode()&os.ModeSymlink != 0 {
			return errors.New("备份路径不能包含符号链接")
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("备份目录必须是普通目录")
	}
	return nil
}

func loadBackupJob(base, key string, now time.Time) (*backupJob, error) {
	if !backupGroupName.MatchString(key) {
		return nil, errors.New("无效的备份管理对象")
	}
	if err := backupDir(base); err != nil {
		return nil, err
	}
	j := &backupJob{root: base, dir: filepath.Join(base, key), state: backupState{Key: key, Settings: defaultBackupSettings()}}
	if err := backupDir(j.dir); err != nil {
		return nil, err
	}
	s, err := j.loadIndex(key)
	if err != nil {
		return nil, err
	}
	j.state = s
	s.alignDailySchedule()
	// 未启用补备份时仅在启动时跳过逾期任务，正常运行中的调度延迟不算漏执行。
	if s.Settings.Enabled && !s.Settings.CatchUp && s.due() <= now.Unix() {
		s.advance(now)
	}
	if s.Next != j.state.Next || s.RetryAt != j.state.RetryAt {
		if err := j.commit(s); err != nil {
			return nil, err
		}
	}
	return j, nil
}

func validBackupName(f backupFile) bool {
	match := backupFileName.FindStringSubmatch(f.Name)
	if match == nil {
		match = legacyBackupFileName.FindStringSubmatch(f.Name)
	}
	return match != nil && (match[1] == "auto") == f.Auto && (f.Kind == "" && match[1] != "pre" || match[1] == f.Kind)
}

func writeBackupAtomic(dir, name string, data []byte) error {
	if err := backupDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, name)
	if indexName(name) {
		err = os.Rename(tmp.Name(), dst)
	} else {
		// 目标是否存在由文件系统在发布时判断，避免检查与重命名之间的竞争。
		err = publishBackup(tmp.Name(), dst)
	}
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	}
	return nil
}

func (j *backupJob) readFile(f backupFile) ([]byte, error) {
	if !validBackupName(f) {
		return nil, errors.New("文件名无效")
	}
	if err := backupDir(j.dir); err != nil {
		return nil, err
	}
	path := filepath.Join(j.dir, f.Name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != f.Size {
		return nil, errors.New("备份文件类型或大小已改变")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errors.New("备份文件已改变")
	}
	raw, err := io.ReadAll(io.LimitReader(file, backupMaxSize+1))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != f.Digest {
		return nil, errors.New("备份文件 SHA-256 校验失败")
	}
	return raw, nil
}

func (j *backupJob) storeFile(raw []byte, auto bool, now time.Time) (backupFile, error) {
	return j.storeFileWithRandom(raw, auto, now, rand.Reader)
}

func (j *backupJob) storeFileWithRandom(raw []byte, auto bool, now time.Time, random io.Reader) (backupFile, error) {
	kind := "manual"
	if auto {
		kind = "auto"
	}
	return j.publish(raw, kind, now, random, "", false)
}
func (j *backupJob) publish(raw []byte, kind string, now time.Time, random io.Reader, note string, protect bool) (backupFile, error) {
	var f backupFile
	if err := j.checkSpace(uint64(len(raw))); err != nil {
		return f, err
	}
	var backup model.Backup
	if len(raw) > backupMaxSize {
		return f, errors.New("备份超出恢复接口的大小限制")
	}
	if err := json.Unmarshal(raw, &backup); err != nil {
		return f, errors.New("后端返回的备份 JSON 无效")
	}
	if err := backup.Validate(); err != nil {
		return f, err
	}
	f = describeFile(backup, raw)
	f.Created = now.Unix()
	f.Kind = kind
	f.Auto = kind == "auto"
	f.Protected = protect
	f.Note = note
	f.Verified = now.Unix()
	f.Status = "ok"
	for range 16 {
		var suffix [3]byte
		if _, err := io.ReadFull(random, suffix[:]); err != nil {
			return f, err
		}
		f.Name = fmt.Sprintf("dns-bk-all-%s-%s-%x.json", kind, now.In(time.Local).Format("20060102-150405"), suffix)
		err := writeBackupAtomic(j.dir, f.Name, raw)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return f, err
		}
		_, err = j.readFile(f)
		return f, err
	}
	return f, errors.New("备份文件名连续冲突，请重试")
}

// 只删除已登记且内容仍一致的文件。先持久化新备份，再执行留存清理。
func (j *backupJob) remove(f backupFile, actor string) error {
	if _, err := j.readFile(f); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.Remove(filepath.Join(j.dir, f.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	log.Printf("备份审计 操作=删除 用户=%q 对象=%s 文件=%q", actor, j.state.Key, f.Name)
	return nil
}

func (j *backupJob) file(name, actor string, remove bool) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	idx := slices.IndexFunc(j.state.Files, func(f backupFile) bool { return f.Name == name })
	if idx < 0 {
		return nil, errors.New("未找到该备份文件")
	}
	f := j.state.Files[idx]
	if !remove {
		return j.readFile(f)
	}
	if j.running || j.checking {
		return nil, errors.New("正在备份，请稍后重试")
	}
	if f.Protected || j.problem != "" || j.reserved(f.Name) {
		return nil, errors.New("备份受保护、恢复结果待核对或清单异常")
	}
	if _, err := j.readFile(f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	s := j.state
	s.Files = slices.Delete(slices.Clone(s.Files), idx, idx+1)
	return nil, j.commitDelete(s, []backupFile{f}, actor)
}
