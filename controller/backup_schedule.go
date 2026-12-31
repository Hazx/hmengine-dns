// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type backupSettings struct {
	Weekdays     string `json:"weekdays"`
	MonthDay     int    `json:"month_day"`
	PreKeep      int    `json:"pre_keep"`
	ManualDays   int    `json:"manual_days"`
	AutoDays     int    `json:"auto_days"`
	Enabled      bool   `json:"enabled"`
	Every        int    `json:"every"`
	Unit         string `json:"unit"`
	At           string `json:"at"`
	Keep         int    `json:"keep"`
	RetryCount   int    `json:"retry_count"`
	RetryMinutes int    `json:"retry_minutes"`
	CatchUp      bool   `json:"catch_up"`
}

func defaultBackupSettings() backupSettings {
	return backupSettings{Weekdays: "1", MonthDay: 1, PreKeep: 10, Every: 1, Unit: "day", At: "02:00", Keep: 30, RetryCount: 3, RetryMinutes: 10, CatchUp: true}
}

func (s *backupSettings) defaults() {
	if s.PreKeep == 0 {
		s.PreKeep = 10
	}
	if s.Weekdays == "" && s.Unit != "week" {
		s.Weekdays = "1"
	}
}
func (s backupSettings) validate() error {
	if s.PreKeep < 1 || s.PreKeep > 10000 || s.AutoDays < 0 || s.AutoDays > 3650 || s.ManualDays < 0 || s.ManualDays > 3650 {
		return errors.New("恢复前保留 1 至 10000 份，按天留存 0 至 3650 天")
	}
	if s.Unit == "week" {
		seen := map[int]bool{}
		for _, d := range strings.Split(s.Weekdays, ",") {
			n, e := strconv.Atoi(d)
			if e != nil || n < 1 || n > 7 || seen[n] {
				return errors.New("请选择有效的星期")
			}
			seen[n] = true
		}
	}
	if s.Unit == "month" && (s.MonthDay < 0 || s.MonthDay > 31) {
		return errors.New("每月日期须为 1 至 31 或月末")
	}
	if s.Unit != "month" && s.Unit != "week" && s.Unit != "hour" && s.Unit != "day" || s.Every < 1 || s.Every > 365 {
		return errors.New("备份周期须为 1 至 365 小时或天")
	}
	if _, err := time.Parse("15:04", s.At); err != nil || len(s.At) != 5 {
		return errors.New("执行时间须为 HH:MM")
	}
	if s.Keep < 1 || s.Keep > 10000 {
		return errors.New("自动备份保留份数须为 1 至 10000")
	}
	if s.RetryCount < 0 || s.RetryCount > 10 || s.RetryMinutes < 1 || s.RetryMinutes > 1440 {
		return errors.New("重试次数须为 0 至 10，间隔须为 1 至 1440 分钟")
	}
	return nil
}

func (s backupSettings) first(now time.Time) int64 {
	if !s.Enabled {
		return 0
	}
	if s.Unit == "hour" {
		return now.Add(time.Duration(s.Every) * time.Hour).Unix()
	}
	if s.Unit == "week" || s.Unit == "month" {
		d := now.In(time.Local)
		for i := 0; i <= 62; i++ {
			day := d.AddDate(0, 0, i)
			next := s.onDate(day)
			if !next.After(now) {
				continue
			}
			if s.Unit == "week" && strings.Contains(","+s.Weekdays+",", ","+strconv.Itoa((int(day.Weekday())+6)%7+1)+",") {
				return next.Unix()
			}
			if s.Unit == "month" {
				end := time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, time.Local).Day()
				want := s.MonthDay
				if want == 0 || want > end {
					want = end
				}
				if day.Day() == want {
					return next.Unix()
				}
			}
		}
		return 0
	}
	next := s.onDate(now.In(time.Local))
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next.Unix()
}

// 保留传入的日历日期，按设置的北京时间生成执行时刻。
func (s backupSettings) onDate(day time.Time) time.Time {
	at, _ := time.Parse("15:04", s.At)
	return time.Date(day.Year(), day.Month(), day.Day(), at.Hour(), at.Minute(), 0, 0, time.Local)
}

// 旧索引只保存了 Unix 秒。UTC 计划要沿用原来的执行日期，避免晚间任务跨日。
func (s *backupState) alignDailySchedule() {
	if !s.Settings.Enabled || s.Settings.Unit != "day" {
		return
	}
	day := time.Unix(s.Next, 0).In(time.Local)
	if day.Format("15:04") == s.Settings.At {
		return
	}
	if day.UTC().Format("15:04") == s.Settings.At {
		day = day.UTC()
	}
	s.Next = s.Settings.onDate(day).Unix()
}

func (s backupState) due() int64 {
	if s.RetryAt > 0 {
		return s.RetryAt
	}
	return s.Next
}

func (s *backupState) reschedule(now time.Time, failed bool) {
	if failed && s.Missed == 0 {
		s.Missed = s.Next
	}
	if failed && s.Retries < s.Settings.RetryCount {
		s.Retries++
		s.RetryAt = now.Add(time.Duration(s.Settings.RetryMinutes) * time.Minute).Unix()
		return
	}
	s.advance(now)
}

// 以原定执行时刻为基准，合并漏掉的周期，重试不改变调度起点。
func (s *backupState) advance(now time.Time) {
	s.Retries, s.RetryAt = 0, 0
	if s.Next > now.Unix() {
		return
	}
	if s.Settings.Unit == "week" || s.Settings.Unit == "month" {
		s.Next = s.Settings.first(now)
		return
	}
	step := int64(s.Settings.Every) * 3600
	if s.Settings.Unit == "day" {
		// 北京时间固定为 UTC+8，每个自然日均为 24 小时。
		step *= 24
	}
	s.Next += ((now.Unix()-s.Next)/step + 1) * step
}

type backupManager struct {
	mu   sync.Mutex
	jobs map[string]*backupJob
}

func (c *Controller) backupJob(key string, now time.Time) (*backupJob, error) {
	m := &c.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[key]; j != nil {
		return j, nil
	}
	if m.jobs == nil {
		m.jobs = make(map[string]*backupJob)
	}
	j, err := loadBackupJob(c.Config.BackupDir, key, now)
	if err != nil {
		j, err = rescueBackup(c.Config.BackupDir, key, err)
		if err != nil {
			return nil, err
		}
	}
	j.reserve = c.Config.reserve
	j.onPrune = func(f backupFile) {
		entry := newLocal(session{User: "scheduler"}, "backup", "backup.delete", f.Name)
		entry.Source = "auto"
		entry.Group = key
		entry.Note = "超过备份留存设置"
		entry.Risk = "normal"
		entry.Bytes = f.Size
		c.recordLocal(entry)
	}
	m.jobs[key] = j
	if j.state.Settings.Enabled && j.state.Automatic.Error != "" {
		c.backupAlert(key, true, false)
	}
	return j, nil
}

func (j *backupJob) configure(settings backupSettings, revision uint64, actor string, now time.Time) error {
	settings.defaults()
	if err := settings.validate(); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running || j.checking {
		return errors.New("正在备份，请稍后重试")
	}
	s := j.state
	if revision != s.Revision {
		return errors.New("定时设置已更新，请刷新后重试")
	}
	old := s.Settings
	if settings.Enabled != old.Enabled || settings.Every != old.Every || settings.Unit != old.Unit || settings.At != old.At || settings.Weekdays != old.Weekdays || settings.MonthDay != old.MonthDay {
		s.Missed = 0
		s.Failures = 0
		s.Next = settings.first(now)
		s.RetryAt, s.Retries = 0, 0
	}
	if strings.HasPrefix(s.Warning, "索引已重建") {
		s.Warning = ""
	}
	s.Settings = settings
	s.Revision++
	if err := j.commit(s); err != nil {
		return err
	}
	log.Printf("备份审计 操作=保存设置 用户=%q 对象=%s 原设置=%+v 新设置=%+v", actor, s.Key, old, settings)
	return nil
}

func (c *Controller) backupTarget(ctx context.Context, key string) (platform.Node, error) {
	groups := c.managementOptions(c.synchronizationSnapshot(ctx, true))
	for _, g := range groups {
		if g.Key != key || g.Mode == "unknown" {
			continue
		}
		if g.ReadOnly || g.Master == "" || g.Master != g.ReadNode {
			return platform.Node{}, fmt.Errorf("主节点不可用：%s", g.Reason)
		}
		if node, ok := c.node(g.Master); ok && c.isBackend(node.Name) {
			return node, nil
		}
	}
	return platform.Node{}, errors.New("找不到该管理对象的主节点")
}

func (j *backupJob) start(auto bool, now time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running || j.checking || j.problem != "" || auto && (!j.state.Settings.Enabled || j.state.due() > now.Unix()) {
		return false
	}
	j.running = true
	j.runningID = operationID()
	return true
}

func (c *Controller) executeBackup(ctx context.Context, j *backupJob, auto bool, actor string) error {
	return c.makeBackup(ctx, j, auto, actor, "", false)
}
func (c *Controller) snapshot(ctx context.Context, key, kind, actor string) (model.Backup, error) {
	var file model.Backup
	node, e := c.backupTarget(ctx, key)
	if e != nil {
		return file, e
	}
	code, raw, e := c.call(ctx, node, "GET", "/api/backup", nil, nil)
	if e != nil {
		return file, e
	}
	if code != 200 || json.Unmarshal(raw, &file) != nil {
		return file, errors.New("主节点备份响应无效")
	}
	if e = file.Validate(); e != nil {
		return file, e
	}
	st, e := c.liveNode(ctx, node.Name)
	if e != nil {
		return file, e
	}
	label := ""
	for _, g := range c.managementOptions(c.synchronizationSnapshot(ctx, false)) {
		if g.Key == key && g.Master == node.Name && !g.ReadOnly && sameManagementGroup(g, syncNode{Name: node.Name, Status: st}) {
			label = g.Label
			break
		}
	}
	if label == "" {
		return file, errors.New("无法确认备份来源")
	}
	if v, ok := st["master"].(string); ok && v != "" && v != node.Name {
		return file, errors.New("备份期间主节点已变化")
	}
	if v, ok := st["revision"].(float64); ok && uint64(v) != file.State.Revision {
		return file, errors.New("备份期间业务版本发生变化")
	}
	version, _ := st["version"].(string)
	now := time.Now()
	file.Seal(model.BackupMeta{Group: key, Label: label, Backend: node.Name, BackendVersion: version, ControllerVersion: Version, Created: now.Unix(), Beijing: now.In(time.Local).Format(time.RFC3339), Kind: kind, Actor: actor})
	return file, nil
}
func (c *Controller) makeBackup(ctx context.Context, j *backupJob, auto bool, actor, note string, protect bool) error {
	defer c.backupSignals(j)
	j.mu.Lock()
	key := j.state.Key
	taskID, attempt := j.runningID, j.state.Retries
	start := time.Now()
	j.mu.Unlock()
	kind := "manual"
	if auto {
		kind = "auto"
	}
	defer c.trackTask(consoleTask{Key: taskID, ID: taskID, Actor: actor, Action: "backup." + kind, Group: key, Target: "controller", At: start.UnixMilli(), Result: "running"})()
	var backup model.Backup
	j.mu.Lock()
	err := j.indexHealth()
	j.mu.Unlock()
	if err == nil {
		backup, err = c.snapshot(ctx, key, kind, actor)
	}
	var raw []byte
	if err == nil {
		raw, err = json.Marshal(backup)
	}
	var f backupFile
	if err == nil {
		f, err = j.publish(raw, kind, time.Unix(backup.Meta.Created, 0), rand.Reader, note, protect)
	}
	err = j.finishTimed(f, err, auto, actor, time.Now(), start)
	if auto {
		c.backupAlert(key, err != nil, err == nil)
		a := newLocal(session{User: actor}, "backup", "backup.auto", f.Name)
		a.Source = "auto"
		a.ID = taskID
		a.Bytes = f.Size
		a.Attempt = attempt
		a.Group = key
		elapsed := time.Since(start).Milliseconds()
		a.Duration = &elapsed
		if err != nil {
			a.Result = "failed"
			a.Note = err.Error()
		}
		c.recordLocal(a)
	}
	return err
}

// 只对外提供失败状态，不暴露存储路径或原始错误。
func (c *Controller) backupAlert(key string, failed, success bool) {
	defer c.flushEvents()
	c.metricsMu.Lock()
	defer c.metricsMu.Unlock()
	node := "控制器 · " + key
	_, wasFailed := c.alerts[alertKey{Node: node, Kind: "backup_failed"}]
	c.alert(node, "backup_failed", failed, nil)
	if success && !wasFailed {
		c.event(node, "backup_ok", nil)
	}
}

func (j *backupJob) finish(f backupFile, err error, auto bool, actor string, now time.Time) error {
	return j.finishTimed(f, err, auto, actor, now, now)
}
func (j *backupJob) finishTimed(f backupFile, err error, auto bool, actor string, now, start time.Time) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	defer func() { j.running = false }()
	s := j.state
	s.Last, s.LastAuto, s.LastError = now.Unix(), auto, ""
	outcome := &s.Manual
	if auto {
		outcome = &s.Automatic
	}
	outcome.ID = j.runningID
	outcome.Time = now.Unix()
	outcome.File = f.Name
	outcome.Duration = now.Sub(start).Milliseconds()
	outcome.Error = ""
	if err != nil {
		outcome.Error = err.Error()
		if auto {
			s.Failures++
		}
	} else {
		outcome.Success = now.Unix()
		if auto {
			s.Failures = 0
			s.Missed = 0
		}
	}
	if err != nil {
		s.LastError = err.Error()
	} else {
		s.Files = append([]backupFile{f}, s.Files...)
		if auto {
			s.Warning = ""
		}
	}
	if auto {
		s.reschedule(now, err != nil)
	}
	if saveErr := j.commit(s); saveErr != nil {
		// 无法持久化时仍在内存中退避，不清理任何已登记的备份。
		s = j.state
		s.Last, s.LastAuto = now.Unix(), auto
		s.LastError = "保存备份索引失败：" + saveErr.Error()
		failed := &s.Manual
		if auto {
			failed = &s.Automatic
			s.Failures++
		}
		failed.ID = j.runningID
		failed.Time = now.Unix()
		failed.Error = s.LastError
		failed.Duration = now.Sub(start).Milliseconds()
		if auto {
			s.reschedule(now, true)
		}
		j.state = s
		err = errors.New(s.LastError)
	} else if err == nil {
		kind := "manual"
		if auto {
			kind = "auto"
		}
		if pruneErr := j.pruneKind(kind, now); pruneErr != nil {
			j.state.Warning = "历史备份清理失败：" + pruneErr.Error()
			log.Printf("备份审计 对象=%s %s", s.Key, j.state.Warning)
		}
	}
	log.Printf("备份审计 操作=备份 用户=%q 对象=%s 自动=%t 文件=%q 错误=%v", actor, s.Key, auto, f.Name, err)
	return err
}

// 重启时从磁盘加载已登记的任务，即使管理员没有登录也按期执行。
func (c *Controller) loadSchedules(now time.Time) error {
	dir := c.Config.BackupDir
	if err := backupDir(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var problem error
	for _, e := range entries {
		if e.IsDir() && backupGroupName.MatchString(e.Name()) {
			if _, err := c.backupJob(e.Name(), now); err != nil {
				problem = fmt.Errorf("%s: %w", e.Name(), err)
			}
		}
	}
	return problem
}

func (c *Controller) runBackups(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	reload := time.Now()
	c.console.scheduler.Store(reload.UnixMilli())
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, 4)
	verify := make(chan struct{}, max(1, c.Config.VerifyWorkers))
	for {
		now := time.Now()
		c.console.scheduler.Store(now.UnixMilli())
		c.vault.mu.Lock()
		c.vault.expire()
		c.vault.mu.Unlock()
		if !reload.IsZero() && !now.Before(reload) {
			err := c.loadSchedules(now)
			c.metricsMu.Lock()
			c.alert("控制器", "schedule_error", err != nil, nil)
			c.metricsMu.Unlock()
			c.flushEvents()
			if err != nil {
				log.Printf("加载定时备份失败：%v", err)
				reload = now.Add(time.Minute)
			} else {
				// 已加载的任务由 API 直接管理，无需反复扫描磁盘。
				reload = time.Time{}
			}
		}
		c.backups.mu.Lock()
		jobs := make([]*backupJob, 0, len(c.backups.jobs))
		for _, j := range c.backups.jobs {
			jobs = append(jobs, j)
		}
		c.backups.mu.Unlock()
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				if !j.start(true, now) {
					<-slots
					select {
					case verify <- struct{}{}:
						workers.Add(1)
						go func() { defer workers.Done(); defer func() { <-verify }(); c.probeBackup(ctx, j, now) }()
					default:
					}
					continue
				}
				workers.Add(1)
				go func() {
					defer workers.Done()
					defer func() { <-slots }()
					c.executeBackup(ctx, j, true, "scheduler")
				}()
			default:
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
