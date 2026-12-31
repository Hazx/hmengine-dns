// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"crypto/tls"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type linkRuntime struct {
	auth  *Authenticator
	certs certificates
	mu    sync.Mutex
	pools map[string]*http.Transport
	stats linkStats
	heavy chan struct{}
}

func parseBudget(s string) int64 {
	unit := int64(1 << 20)
	if strings.HasSuffix(s, "GB") {
		unit = 1 << 30
	} else if !strings.HasSuffix(s, "MB") {
		return -1
	}
	n, e := strconv.ParseUint(s[:len(s)-2], 10, 32)
	if e != nil {
		return -1
	}
	return int64(n) * unit
}
func (cfg *LinkConfig) defaults() error {
	a := &cfg.Authentication
	c := &cfg.Communication
	if a.Mode == "" {
		a.Mode = "basic"
	}
	if a.Mode != "basic" && a.Mode != "enhanced" {
		return errors.New("内部认证模式必须为 basic 或 enhanced")
	}
	if a.Mode == "enhanced" {
		a.RequireV2 = true
		a.RequireClientCert = true
	}
	if a.RequireClientCert {
		a.RequireTLS = true
	}
	if a.RotationGracePeriod == 0 {
		a.RotationGracePeriod = 24 * time.Hour
	}
	if a.ReloadInterval == 0 {
		a.ReloadInterval = time.Minute
	}
	if a.ReloadInterval < time.Second || a.ReloadInterval > 24*time.Hour || a.RotationGracePeriod < time.Minute || a.RotationGracePeriod > 30*24*time.Hour {
		return errors.New("认证轮换或证书检查周期无效")
	}
	if a.ReplayCapacity == 0 {
		a.ReplayCapacity = 1048576
	}
	if a.ReplayMemory == "" {
		a.ReplayMemory = "128MB"
	}
	if a.ReplayCapacity < 1024 || a.ReplayCapacity > 1<<26 || a.ReplayCapacity%1024 != 0 || int64(a.ReplayCapacity)*80 > parseBudget(a.ReplayMemory) {
		return errors.New("防重放容量须为 1024 的倍数且符合内存预算，容量单位 MB 或 GB")
	}
	for p, def := range map[*time.Duration]time.Duration{&c.ConnectTimeout: 2 * time.Second, &c.HandshakeTimeout: 3 * time.Second, &c.HeaderTimeout: 30 * time.Second, &c.IdleTimeout: time.Minute} {
		if *p == 0 {
			*p = def
		}
		if *p < time.Millisecond || *p > time.Hour {
			return errors.New("内部连接超时配置无效")
		}
	}
	for p, def := range map[*int]int{&c.MaxConnections: 32, &c.ResolveConnections: 512, &c.HeartbeatConnections: 8, &c.BulkConnections: 8, &c.MaxBulk: 4} {
		if *p == 0 {
			*p = def
		}
		if *p < 1 || *p > 65536 {
			return errors.New("内部连接并发上限须为 1 至 65536")
		}
	}
	return nil
}
func (l *Links) init(cfg *LinkConfig, h *HTTPConfig) error {
	if err := cfg.defaults(); err != nil {
		return err
	}
	l.cfg = *cfg
	a := cfg.Authentication
	if a.RotationEnabled {
		start, e := time.Parse(time.RFC3339, a.RotationStartedAt)
		if e != nil || start.After(time.Now().Add(authWindow)) {
			return errors.New("轮换必须指定带时区的已开始时间 rotation_started_at")
		}
		l.expires = start.Add(a.RotationGracePeriod)
		if time.Now().Before(l.expires) {
			prev, e := ResolveSecret("", a.PreviousPasswordFile)
			if e != nil || ValidatePassword(prev) != nil || prev == l.active || prev == "replace-with-one-shared-internal-password" {
				return errors.New("轮换需要不同且有效的旧密码文件")
			}
			l.previous = prev
		}
	} else if a.PreviousPasswordFile != "" || a.SignPrevious || a.RotationStartedAt != "" {
		return errors.New("未启用轮换时不能设置旧密码、切换开关或开始时间")
	}
	if err := l.trustConfig(h); err != nil {
		return err
	}
	l.runtime.pools = make(map[string]*http.Transport)
	l.runtime.heavy = make(chan struct{}, cfg.Communication.MaxBulk)
	l.runtime.auth = NewAuth(l.active, h.AllowedCIDRs)
	l.runtime.auth.link = l
	l.runtime.auth.replay.init(a.ReplayCapacity)
	return nil
}
func (l *Links) Transport() http.RoundTripper {
	if l == nil {
		return NewTransport("", nil)
	}
	return &signedTransport{auth: l.runtime.auth}
}
func (l *Links) Auth(_ []string) *Authenticator {
	if l == nil {
		return NewAuth("", nil)
	}
	return l.runtime.auth
}
func (l *Links) Summary() map[string]any {
	if l == nil {
		return nil
	}
	a := l.cfg.Authentication
	_, _, signOld, expires := l.Rotation()
	until := int64(0)
	if !expires.IsZero() {
		until = expires.Unix()
	}
	certUntil := int64(0)
	if set := l.trust(); set != nil {
		for _, p := range []*tls.Certificate{set.server, set.client} {
			if p != nil && (certUntil == 0 || certUntil > p.Leaf.NotAfter.Unix()) {
				certUntil = p.Leaf.NotAfter.Unix()
			}
		}
	}
	auth := l.runtime.auth.describe()
	return map[string]any{
		"component":        l.id.Component,
		"name":             l.id.Name,
		"cluster_id":       l.id.Cluster,
		"instance_id":      l.id.Instance,
		"boot_id":          l.id.Boot,
		"protocol_version": 2,
		"minimum_version":  l.minimum(),
		"capabilities":     []string{"signed_requests", "signed_responses", "node_identity", "clock", "traffic_pools"},
		"mode":             a.Mode,
		"require_tls":      a.RequireTLS,
		"mutual_tls":       a.RequireClientCert,
		"rotation_enabled": a.RotationEnabled && time.Now().Before(expires),
		"rotation_expires": until,
		"sign_previous":    signOld,
		"cert_expires":     certUntil,
		"reload_error":     l.runtime.certs.failed.Load(),
		"auth":             auth,
	}
}
func (l *Links) Snapshot() map[string]any {
	data := l.Summary()
	if data != nil {
		data["links"] = l.runtime.stats.list()
	}
	return data
}
func (l *Links) minimum() int {
	if l != nil && l.cfg.Authentication.RequireV2 {
		return 2
	}
	return 1
}
func (l *Links) CloseIdleConnections() {
	if l == nil {
		return
	}
	l.runtime.mu.Lock()
	defer l.runtime.mu.Unlock()
	for _, t := range l.runtime.pools {
		t.CloseIdleConnections()
	}
}
func (l *Links) dropOldTransport() {
	l.runtime.mu.Lock()
	defer l.runtime.mu.Unlock()
	for k, t := range l.runtime.pools {
		t.CloseIdleConnections()
		delete(l.runtime.pools, k)
	}
}
func (l *Links) pool(class string, want LinkIdentity) *http.Transport {
	l.trust()
	l.runtime.mu.Lock()
	defer l.runtime.mu.Unlock()
	index := class
	if l.Strict() {
		index += "|" + want.Component + "|" + want.Name
	}
	if t := l.runtime.pools[index]; t != nil {
		return t
	}
	c := l.cfg.Communication
	cap := c.MaxConnections
	switch class {
	case "heartbeat":
		cap = c.HeartbeatConnections
	case "resolve":
		cap = c.ResolveConnections
	case "snapshot", "replication":
		cap = c.BulkConnections
	}
	trust := l.runtime.certs.current.Load()
	tc := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: trust.roots}
	if l.Strict() {
		// 保留 TLS 主机名和 CA 验证，在发送应用请求前另核对证书中的目标身份。
		tc.VerifyConnection = func(cs tls.ConnectionState) error {
			if want.Component == "" || !channelIdentity(&cs, want) {
				return &LinkError{"IDENTITY_MISMATCH", "对端证书与预期身份不符"}
			}
			return nil
		}
	}
	if trust.client != nil {
		tc.Certificates = []tls.Certificate{*trust.client}
	}
	header := c.HeaderTimeout
	if class == "replication" || class == "snapshot" {
		header = 0
	} // 交接及快照受整笔任务与无进展时限控制。
	t := &http.Transport{
		Proxy:                  nil,
		DisableCompression:     true,
		MaxIdleConns:           max(32, cap),
		MaxIdleConnsPerHost:    min(cap, 128),
		MaxConnsPerHost:        cap,
		IdleConnTimeout:        c.IdleTimeout,
		TLSClientConfig:        tc,
		TLSHandshakeTimeout:    c.HandshakeTimeout,
		ResponseHeaderTimeout:  header,
		MaxResponseHeaderBytes: 64 << 10,
		DialContext:            l.dial(class, c.ConnectTimeout),
	}
	l.runtime.pools[index] = t
	return t
}
func purpose(path string) string {
	switch path {
	case "/api/resolve":
		return "resolve"
	case "/heartbeat", "/api/ha/probe", "/api/cluster/peer":
		return "heartbeat"
	case "/api/status", "/api/metrics", "/api/engine/health", "/api/upstream-stats":
		return "metrics"
	case "/api/policies/snapshot", "/api/blocks", "/api/backup", "/api/workspace", "/api/backup/restore", "/api/ha/snapshot", "/api/ha/snapshot/start", "/api/ha/snapshot/chunk", "/api/ha/snapshot/release":
		return "snapshot"
	}
	if strings.HasPrefix(path, "/api/ha/") || strings.HasPrefix(path, "/api/cluster/") {
		return "replication"
	}
	return "management"
}
