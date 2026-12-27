// Copyright (c) 2026 Hazx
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
const backupMaxSize = (8 << 20) - 1024
const backupIndex = "schedule.json"

var backupGroupName = regexp.MustCompile(`^[a-f0-9]{64}$`)
var backupFileName = regexp.MustCompile(`^dns-bk-all-(auto|manual)-[0-9]{8}-[0-9]{6}-[a-f0-9]{6}\.json$`)
var legacyBackupFileName = regexp.MustCompile(`^hmengine-dns-(auto|manual)-[0-9]{8}-[0-9]{6}-[a-f0-9]{16}\.json$`)

type backupFile struct {
	Name    string `json:"name"`
	Created int64  `json:"created"`
	Size    int64  `json:"size"`
	Auto    bool   `json:"auto"`
	Digest  string `json:"digest"`
}

type backupState struct {
	Key       string         `json:"key"`
	Settings  backupSettings `json:"settings"`
	Revision  uint64         `json:"revision"`
	Next      int64          `json:"next"`
	RetryAt   int64          `json:"retry_at"`
	Retries   int            `json:"retries"`
	Last      int64          `json:"last"`
	LastAuto  bool           `json:"last_auto"`
	LastError string         `json:"last_error"`
	Warning   string         `json:"warning"`
	Files     []backupFile   `json:"files"`
}

type backupJob struct {
	mu      sync.Mutex
	dir     string
	state   backupState
	running bool
}

func backupDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("请为当前操作系统设置绝对路径 backup_dir")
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
	j := &backupJob{dir: filepath.Join(base, key), state: backupState{Key: key, Settings: defaultBackupSettings()}}
	if err := backupDir(j.dir); err != nil {
		return nil, err
	}
	path := filepath.Join(j.dir, backupIndex)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("备份索引不是普通文件")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s backupState
	if json.Unmarshal(raw, &s) != nil || s.Key != key || s.Settings.validate() != nil || s.Settings.Enabled != (s.Next > 0) {
		return nil, errors.New("备份索引损坏或不属于该管理对象，请检查 schedule.json")
	}
	seen := map[string]bool{}
	for _, f := range s.Files {
		if !validBackupName(f) || seen[f.Name] || f.Size <= 0 || f.Size > backupMaxSize || !backupGroupName.MatchString(f.Digest) {
			return nil, errors.New("备份文件登记信息无效")
		}
		seen[f.Name] = true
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
	return match != nil && (match[1] == "auto") == f.Auto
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
	if name == backupIndex {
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

func (j *backupJob) commit(s backupState) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err = writeBackupAtomic(j.dir, backupIndex, raw); err != nil {
		return err
	}
	j.state = s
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
	var f backupFile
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
	kind := "manual"
	if auto {
		kind = "auto"
	}
	f = backupFile{
		Created: now.Unix(), Size: int64(len(raw)), Auto: auto, Digest: fmt.Sprintf("%x", sha256.Sum256(raw)),
	}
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
	if _, err := j.readFile(f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(filepath.Join(j.dir, f.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	log.Printf("备份审计 操作=删除 用户=%q 对象=%s 文件=%q", actor, j.state.Key, f.Name)
	return nil
}

func (j *backupJob) prune() error {
	s := j.state
	keep := make([]backupFile, 0, len(s.Files))
	var failure error
	count := 0
	for _, f := range s.Files {
		if f.Auto {
			count++
			if count > s.Settings.Keep {
				err := j.remove(f, "scheduler")
				if err == nil {
					continue
				}
				failure = err
			}
		}
		keep = append(keep, f)
	}
	if failure != nil {
		s.Warning = "历史备份清理失败：" + failure.Error()
	}
	if len(keep) != len(s.Files) || failure != nil {
		s.Files = keep
		if err := j.commit(s); err != nil {
			return err
		}
	}
	return failure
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
	if j.running {
		return nil, errors.New("正在备份，请稍后重试")
	}
	if err := j.remove(f, actor); err != nil {
		return nil, err
	}
	s := j.state
	s.Files = slices.Delete(slices.Clone(s.Files), idx, idx+1)
	return nil, j.commit(s)
}
