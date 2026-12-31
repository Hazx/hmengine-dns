// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

type serviceConfig struct {
	Targets []string      `yaml:"allowed_targets"`
	Workers int           `yaml:"max_concurrent"`
	Sync    time.Duration `yaml:"sync_interval"`
}

func (c *serviceConfig) validate() error {
	if c.Workers == 0 {
		c.Workers = 8
	}
	if c.Sync == 0 {
		c.Sync = 2 * time.Second
	}
	if c.Workers < 1 || c.Workers > 64 || c.Sync < time.Second || c.Sync > time.Minute || len(c.Targets) > 4096 {
		return errors.New("健康检查并发须为 1 至 64，同步周期为 1 秒至 1 分钟，最多允许 4096 个目标")
	}
	seen := map[string]bool{}
	for i, v := range c.Targets {
		addr, err := netip.ParseAddrPort(v)
		if err != nil || addr.Port() == 0 || addr.Addr().Zone() != "" || addr.Addr().IsUnspecified() || addr.Addr().IsMulticast() || addr.Addr().IsLinkLocalUnicast() || !addr.Addr().IsGlobalUnicast() && !addr.Addr().IsLoopback() {
			return errors.New("健康检查仅允许明确的单播 IP:端口")
		}
		v = netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port()).String()
		if seen[v] {
			return errors.New("重复的健康检查目标")
		}
		seen[v] = true
		c.Targets[i] = v
	}
	return nil
}

type serviceResult struct {
	LastFailure string `json:"last_failure,omitempty"`
	FailedAt    int64  `json:"failed_at,omitempty"`
	Down        bool   `json:"down"`
	Checked     int64  `json:"checked"`
	Latency     int64  `json:"latency_us"`
	Error       string `json:"error,omitempty"`
	Failures    int    `json:"failures"`
	Successes   int    `json:"successes"`
	Sign        string `json:"signature"`
}
type healthSheet struct {
	Epoch   string                   `json:"epoch,omitempty"`
	Cluster string                   `json:"cluster"`
	Leader  string                   `json:"leader"`
	Version string                   `json:"version"`
	Time    int64                    `json:"time"`
	Rows    map[string]serviceResult `json:"rows"`
}
type serviceMonitor struct {
	mu    sync.RWMutex
	sheet healthSheet
}

func (b *Backend) sheet() healthSheet {
	b.services.mu.RLock()
	defer b.services.mu.RUnlock()
	return b.services.sheet
}
func serviceTarget(r model.Record) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(r.Value))
	if err != nil {
		return ""
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(r.RRSet.Port)).String()
}
func probeSign(r model.Record) string { return model.Hash([]any{r.ID, r.SetKey(), r.Value, r.RRSet}) }
func (c serviceConfig) allows(r model.Record) bool {
	return r.RRSet.Check == "" || slices.Contains(c.Targets, serviceTarget(r))
}
func (b *Backend) validateChecks(old, next model.State) error {
	before := map[string]model.Record{}
	for _, v := range old.Records {
		if v.RRSet.Check != "" {
			before[v.ID] = v
		}
	}
	n := 0
	for _, r := range next.Records {
		if r.RRSet.Check == "" {
			continue
		}
		n++
		if n > 4096 {
			return errors.New("启用检查的地址数量超过 4096")
		}
		if !b.Config.Checks.allows(r) {
			if p, ok := before[r.ID]; ok && probeSign(p) == probeSign(r) && (!p.Disabled || r.Disabled) {
				continue
			}
			return fmt.Errorf("健康检查目标 %s 未获后端授权，请先配置 service_checks.allowed_targets", serviceTarget(r))
		}
	}
	return nil
}

// 只向本地配置明确列出的地址拨号。健康检查不使用代理、系统域名解析或 HTTP 跳转。
func (c serviceConfig) probe(parent context.Context, r model.Record) string {
	if !c.allows(r) || r.RRSet.Check == "" {
		return "目标未授权"
	}
	cfg := r.RRSet
	target := serviceTarget(r)
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.Timeout)*time.Second)
	defer cancel()
	var dial net.Dialer
	connect := func(ctx context.Context, _, _ string) (net.Conn, error) { return dial.DialContext(ctx, "tcp", target) }
	if cfg.Check == "tcp" {
		conn, e := connect(ctx, "", "")
		if e != nil {
			return "TCP 连接失败"
		}
		conn.Close()
		return ""
	}
	host := strings.TrimSuffix(r.Name, ".")
	if strings.HasPrefix(host, "*.") || host == "" {
		host = strings.TrimSpace(r.Value)
	}
	t := &http.Transport{DialContext: connect, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16384}
	defer t.CloseIdleConnections()
	client := http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, e := http.NewRequestWithContext(ctx, "GET", cfg.Check+"://"+net.JoinHostPort(host, strconv.Itoa(cfg.Port))+cfg.Path, nil)
	if e != nil {
		return "HTTP 路径无效"
	}
	res, e := client.Do(req)
	if e != nil {
		return "HTTP 连接、证书校验或读取失败"
	}
	res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Sprintf("HTTP %d", res.StatusCode)
	}
	return ""
}
func (p serviceResult) observe(cfg model.RRSetOptions, reason string, start time.Time) serviceResult {
	p.Checked = time.Now().Unix()
	p.Latency = time.Since(start).Microseconds()
	p.Error = reason
	if reason == "" {
		p.Failures = 0
		p.Successes = min(cfg.Successes, p.Successes+1)
		if p.Successes >= cfg.Successes {
			p.Down = false
		}
	} else {
		p.Successes = 0
		p.LastFailure = reason
		p.FailedAt = p.Checked
		p.Failures = min(cfg.Failures, p.Failures+1)
		if p.Failures >= cfg.Failures {
			p.Down = true
		}
	}
	return p
}
func (b *Backend) probeLeader() (string, string) {
	if b.pair != nil {
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		name := b.pair.meta.Primary
		if !b.pairConnectedLocked() || b.pair.sync != "synced" {
			return "", ""
		}
		for _, v := range b.Config.Cluster.Peers {
			if v.ID == name {
				return name, v.API
			}
		}
		if name == b.Config.Name {
			return name, ""
		}
		return "", ""
	}
	return b.leader()
}
func (b *Backend) authorizeSheet(w http.ResponseWriter, r *http.Request) {
	if b.pair != nil && !b.pairCaller(r) || b.Raft != nil && !b.raftCaller(r) {
		platform.Error(w, http.StatusForbidden, errors.New("检查结果调用方身份不匹配"))
		return
	}
	if sender, ok := platform.Caller(r); ok && b.ha.security != nil && b.ha.security.retired(sender.Name) {
		platform.Error(w, http.StatusForbidden, errors.New("已退出集群的成员不能同步检查结果"))
		return
	}
	name, _ := b.probeLeader()
	sheet := b.sheet()
	if name != b.Config.Name || sheet.Leader != name || sheet.Version != b.Engine.Version() || sheet.Epoch != b.serviceEpoch() {
		platform.Error(w, 409, errors.New("等待主节点检查结果"))
		return
	}
	platform.JSON(w, 200, sheet)
}
func (b *Backend) monitorServices() {
	defer b.workers.Done()
	cfg := b.Config.Checks
	client := &http.Client{Transport: b.Links.Transport(), Timeout: cfg.Sync, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-b.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	type probeResult struct {
		id      string
		value   serviceResult
		version string
		epoch   string
	}
	done := make(chan probeResult, cfg.Workers)
	inFlight := map[string]bool{}
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	offset := 0
	var signatures map[string]string
	var previous *model.State
	var list []model.Record
	var nextFetch time.Time
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		st := b.Store.State.Load()
		if previous != st {
			previous = st
			signatures = map[string]string{}
			offset = 0
			list = nil
			for _, r := range st.Records {
				if !r.Disabled && r.RRSet.Check != "" {
					list = append(list, r)
					signatures[r.ID] = probeSign(r)
				}
			}
			nextFetch = time.Time{}
		}
		completed := map[string]probeResult{}
	drain:
		for {
			select {
			case v := <-done:
				delete(inFlight, v.id)
				completed[v.id] = v
			default:
				break drain
			}
		}
		if len(list) == 0 {
			if len(b.sheet().Rows) > 0 {
				b.services.mu.Lock()
				b.services.sheet = healthSheet{}
				b.ha.serviceLast.Store(0)
				b.ha.serviceErr.Store(nil)
				b.services.mu.Unlock()
			}
			continue
		}
		if !b.Store.Healthy.Load() || b.Engine.State().Revision != st.Revision {
			continue
		}
		leader, addr := b.probeLeader()
		if leader == "" {
			b.healthIssue("主节点未确认，沿用上次检查结果")
			continue
		}
		epoch := b.serviceEpoch()
		version := b.Engine.Version()
		next := healthSheet{Epoch: epoch, Cluster: b.Config.ClusterID, Version: version, Leader: leader, Time: time.Now().Unix(), Rows: map[string]serviceResult{}}
		if leader != b.Config.Name {
			if addr == "" {
				b.healthIssue("未登记当前主节点 API")
				continue
			}
			if time.Now().Before(nextFetch) {
				continue
			}
			nextFetch = time.Now().Add(cfg.Sync)
			req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(addr, "/")+"/api/engine/health", nil)
			if e != nil {
				continue
			}
			p, ok := b.registered(leader)
			if !ok {
				b.healthIssue("未登记当前主节点身份")
				continue
			}
			pin := p.InstanceID
			if b.pair != nil {
				pin = b.pairExpectedInstance()
			}
			platform.Expect(req, "backend", leader, b.Config.ClusterID, pin)
			resp, e := client.Do(req)
			if e != nil {
				b.healthIssue("获取主节点检查结果失败")
				continue
			}
			raw, e := platform.VerifiedBody(resp.Body, 4<<20)
			resp.Body.Close()
			if e != nil || resp.StatusCode != 200 || json.Unmarshal(raw, &next) != nil || next.Epoch != epoch || next.Version != version || next.Leader != leader || next.Cluster != b.Config.ClusterID || next.Time < time.Now().Unix()-int64(cfg.Sync.Seconds())-15 {
				b.healthIssue("检查结果过期、代次不符或内容不可用")
				continue
			}
		} else {
			prior := b.sheet()
			for _, row := range list {
				if row.ExpiresAt != 0 && row.ExpiresAt <= next.Time {
					continue
				}
				p := prior.Rows[row.ID]
				if p.Sign != signatures[row.ID] {
					p = serviceResult{Sign: signatures[row.ID]}
				}
				if result, ok := completed[row.ID]; ok && result.value.Sign == p.Sign && result.version == version && result.epoch == epoch && prior.Leader == leader && prior.Epoch == epoch {
					p = result.value
				}
				if !cfg.allows(row) {
					p.Down = false
					p.Error = "目标未授权"
				}
				next.Rows[row.ID] = p
			}
			// 每轮只提交空闲额度内的任务，不让慢服务拖住其他地址的结果发布。
			for i := 0; i < len(list) && len(inFlight) < cfg.Workers; i++ {
				row := list[offset%len(list)]
				offset = (offset + 1) % len(list)
				p, ok := next.Rows[row.ID]
				if !ok || inFlight[row.ID] || !cfg.allows(row) || next.Time-p.Checked < int64(row.RRSet.Interval) {
					continue
				}
				inFlight[row.ID] = true
				workers.Add(1)
				go func() {
					defer workers.Done()
					start := time.Now()
					v := p.observe(row.RRSet, cfg.probe(ctx, row), start)
					select {
					case done <- probeResult{row.ID, v, version, epoch}:
					case <-ctx.Done():
					}
				}()
			}
			next.Time = time.Now().Unix()
		}
		if ctx.Err() != nil || st != b.Store.State.Load() {
			continue
		}
		if current, _ := b.probeLeader(); current != leader || epoch != b.serviceEpoch() {
			continue
		}
		down := map[string]bool{}
		for _, r := range list {
			if p, ok := next.Rows[r.ID]; ok && p.Sign == signatures[r.ID] && p.Down {
				down[r.ID] = true
			}
		}
		if b.Engine.ApplyHealth(version, down) {
			b.services.mu.Lock()
			b.services.sheet = next
			b.ha.serviceLast.Store(next.Time)
			b.ha.serviceErr.Store(nil)
			b.services.mu.Unlock()
		}
	}
}

func (b *Backend) healthIssue(reason string) { b.ha.serviceErr.Store(&reason) }
