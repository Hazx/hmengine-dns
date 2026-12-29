// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type User struct {
	Name         string `yaml:"name"`
	Role         string `yaml:"role"`
	PasswordHash string `yaml:"password_hash" json:"-"`
	PasswordEnv  string `yaml:"password_env" json:"-"`
}
type Config struct {
	CertWarnDays               int           `yaml:"upstream_certificate_warning_days"`
	MinBackupSpace             string        `yaml:"backup_min_free_space"`
	BackupAlert                int           `yaml:"backup_storage_alert_percent"`
	BackupCritical             int           `yaml:"backup_storage_critical_percent"`
	VerifyInterval             time.Duration `yaml:"backup_verify_interval"`
	VerifyWorkers              int           `yaml:"backup_verify_concurrency"`
	BackupGrace                time.Duration `yaml:"backup_overdue_grace"`
	reserve                    uint64
	AuditDays                  int                 `yaml:"audit_retention_days"`
	AuditLimit                 int                 `yaml:"audit_max_entries"`
	LoginDays                  int                 `yaml:"login_audit_retention_days"`
	LoginLimit                 int                 `yaml:"login_audit_max_entries"`
	EventDays                  int                 `yaml:"event_retention_days"`
	EventLimit                 int                 `yaml:"event_max_entries"`
	BackupDir                  string              `yaml:"backup_dir"`
	AdminPassword              string              `yaml:"admin_password" json:"-"`
	InternalPassword           string              `yaml:"internal_password" json:"-"`
	Remark                     string              `yaml:"platform_remark"`
	HTTP                       platform.HTTPConfig `yaml:"http"`
	Backends                   []platform.Node     `yaml:"backends"`
	Gateways                   []platform.Node     `yaml:"gateways"`
	Users                      []User              `yaml:"users"`
	SessionIdleTimeout         string              `yaml:"session_idle_timeout"`
	Retention                  time.Duration       `yaml:"history_retention"`
	Interval                   time.Duration       `yaml:"collect_interval"`
	SyncInterval               time.Duration       `yaml:"sync_interval"`
	SyncTimeout                time.Duration       `yaml:"sync_timeout"`
	ErrorThreshold             float64             `yaml:"error_rate_threshold"`
	CacheLatency               float64             `yaml:"cache_latency_alert_ms"`
	CacheCritical              float64             `yaml:"cache_latency_critical_ms"`
	LocalLatency               float64             `yaml:"local_latency_alert_ms"`
	LocalCritical              float64             `yaml:"local_latency_critical_ms"`
	UpstreamLatency            float64             `yaml:"upstream_latency_alert_ms"`
	UpstreamCritical           float64             `yaml:"upstream_latency_critical_ms"`
	EncryptedLatency           float64             `yaml:"encrypted_upstream_latency_alert_ms"`
	EncryptedCritical          float64             `yaml:"encrypted_upstream_latency_critical_ms"`
	UpstreamErrorRate          float64             `yaml:"upstream_error_rate_threshold"`
	ForwardLatency             float64             `yaml:"forward_latency_alert_ms"`
	ForwardCritical            float64             `yaml:"forward_latency_critical_ms"`
	ForwardMinSamples          int                 `yaml:"forward_latency_min_samples"`
	ForwardCriticalConsecutive int                 `yaml:"forward_latency_critical_consecutive"`
	LatencyThreshold           float64             `yaml:"latency_alert_ms"`
	LatencyCritical            float64             `yaml:"latency_critical_ms"`
	LatencyConsecutive         int                 `yaml:"latency_alert_consecutive"`
	LatencyRecovery            int                 `yaml:"latency_recovery_consecutive"`
}
type Sample struct {
	Time             time.Time      `json:"time"`
	Metrics          map[string]any `json:"metrics,omitempty"`
	Status           map[string]any `json:"status,omitempty"`
	Error            string         `json:"error,omitempty"`
	RateMissing      bool           `json:"rate_missing,omitempty"`
	ErrorRateMissing bool           `json:"error_rate_missing,omitempty"`
	HitPercent       *float64       `json:"hit_percent,omitempty"`
	P95              *float64       `json:"p95_ms,omitempty"`
	Overflow         *float64       `json:"p95_over_ms,omitempty"`
	elapsed          float64
	requests         float64
	QPS              float64 `json:"qps"`
	ErrorRate        float64 `json:"error_rate"`
}
type session struct {
	SignedIn, Active  time.Time
	Remote            string
	DiagnosticSession string
	User              string
	Role              string
	Expires           time.Time
}

func (s session) status() map[string]any {
	return map[string]any{
		"signed_in": s.SignedIn.UnixMilli(), "last_active": s.Active.UnixMilli(), "diagnostic_session": s.DiagnosticSession, "name": s.User, "role": s.Role, "idle_remaining_ms": max(0, time.Until(s.Expires).Milliseconds()),
	}
}

type attempt struct {
	Count int
	Start time.Time
}
type Controller struct {
	console            consoleState
	syncFlight         *syncSample
	vault              backupVault
	auditing           auditManager
	diagnosticBusy     atomic.Int32
	nodeOps            nodeManager
	journal            *eventJournal
	rollups            map[string][]*minuteStats
	backups            backupManager
	managementMu       sync.Mutex
	managementKnown    map[string]managementGroup
	syncVersion        atomic.Uint64
	syncSampleVersion  uint64
	syncMu             sync.Mutex
	syncAt             time.Time
	syncView           synchronizationView
	Config             Config
	Client             *http.Client
	mu                 sync.Mutex
	metricsMu          sync.RWMutex
	sessions           map[string]session
	sessionIdleTimeout time.Duration
	attempts           map[string]attempt
	history            map[string][]Sample
	events             []map[string]any
	alerts             map[alertKey]any
	incidents          map[alertKey]string
	histograms         map[string]latencyHistogram
	observedClusters   map[string]string
	pathStates         map[string]map[pathSource]*pathState
}

func New(c Config) (*Controller, error) {
	if c.CertWarnDays == 0 {
		c.CertWarnDays = 14
	}
	if c.CertWarnDays < 1 || c.CertWarnDays > 365 {
		return nil, errors.New("证书到期提醒须为 1 至 365 天")
	}
	if e := auditDefaults(&c); e != nil {
		return nil, e
	}
	if c.EventDays == 0 {
		c.EventDays = 30
	}
	if c.EventLimit == 0 {
		c.EventLimit = 100000
	}
	if c.EventDays < 1 || c.EventDays > 3650 || c.EventLimit < 1 || c.EventLimit > 1000000 {
		return nil, errors.New("事件保留天数应为 1 至 3650，事件条数应为 1 至 1000000")
	}
	if c.BackupDir == "" {
		c.BackupDir = "/var/lib/hmengine-dns/backup"
	} else if !filepath.IsAbs(c.BackupDir) && c.BackupDir != "/var/lib/hmengine-dns/backup" {
		return nil, errors.New("backup_dir 必须是绝对路径")
	}
	if e := backupDefaults(&c); e != nil {
		return nil, e
	}
	if c.SessionIdleTimeout == "" {
		c.SessionIdleTimeout = "72h"
	}
	idleTimeout, err := time.ParseDuration(c.SessionIdleTimeout)
	if err != nil || idleTimeout < time.Second {
		return nil, errors.New("session_idle_timeout 必须为至少 1s 的时长")
	}
	if c.ErrorThreshold == 0 {
		c.ErrorThreshold = .05
	}
	if c.ErrorThreshold < 0 || c.ErrorThreshold > 1 {
		return nil, errors.New("错误率告警阈值必须在 0 到 1 之间")
	}
	if err := c.latencyDefaults(); err != nil {
		return nil, err
	}
	if len(c.Backends) == 0 || len(c.Backends)+len(c.Gateways) > 256 {
		return nil, errors.New("必须配置后端，总节点数不能超过 256")
	}
	if err := platform.ValidatePassword(c.InternalPassword); err != nil {
		return nil, err
	}
	if len(c.AdminPassword) < 12 || len(c.AdminPassword) > 72 || strings.TrimSpace(c.AdminPassword) == "" {
		return nil, errors.New("admin_password 必须为 12 至 72 字节的非空白密码")
	}
	if err := c.HTTP.Validate(); err != nil {
		return nil, err
	}
	adminHash, err := bcrypt.GenerateFromPassword([]byte(c.AdminPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	c.Users = append(append([]User(nil), c.Users...), User{Name: "admin", Role: "admin", PasswordHash: string(adminHash)})
	c.AdminPassword = ""
	if c.Retention <= 0 {
		c.Retention = 6 * time.Hour
	}
	if c.Interval < time.Second {
		c.Interval = 10 * time.Second
	}
	if c.SyncInterval == 0 {
		c.SyncInterval = 2 * time.Second
	}
	if c.SyncTimeout == 0 {
		c.SyncTimeout = 2 * time.Second
	}
	if c.SyncInterval < time.Second || c.SyncTimeout < time.Second {
		return nil, errors.New("sync_interval 和 sync_timeout 至少为 1s")
	}
	if c.Retention/c.Interval > 10000 {
		return nil, errors.New("每节点历史采样点不能超过 10000")
	}
	seen := map[string]bool{}
	for n := range c.Users {
		u := &c.Users[n]
		if u.Name == "" || (strings.EqualFold(u.Name, "admin") && n != len(c.Users)-1) || seen[u.Name] || !platform.Can(u.Role, "read") {
			return nil, errors.New("用户名重复或角色无效")
		}
		seen[u.Name] = true
		if u.PasswordEnv != "" {
			p := os.Getenv(u.PasswordEnv)
			if len(p) < 12 {
				return nil, fmt.Errorf("用户 %s 的密码环境变量需至少 12 字符", u.Name)
			}
			hash, e := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
			if e != nil {
				return nil, e
			}
			u.PasswordHash = string(hash)
		}
		if _, e := bcrypt.Cost([]byte(u.PasswordHash)); e != nil {
			return nil, fmt.Errorf("用户 %s 密码哈希无效", u.Name)
		}
	}
	seen = map[string]bool{}
	for _, group := range [][]platform.Node{c.Backends, c.Gateways} {
		for _, node := range group {
			u, e := url.Parse(node.URL)
			if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || node.Name == "" || seen[node.Name] {
				return nil, errors.New("纳管节点名称重复、地址无效")
			}
			seen[node.Name] = true
		}
	}
	return &Controller{
		Config:  c,
		console: consoleState{started: time.Now()},
		Client: &http.Client{
			Timeout: 5 * time.Second,
			Transport: platform.NewTransport(c.InternalPassword, &http.Transport{
				MaxIdleConns: 256, MaxIdleConnsPerHost: 8, IdleConnTimeout: 60 * time.Second,
			}),
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("不跟随节点重定向") },
		},
		sessionIdleTimeout: idleTimeout,
		sessions:           map[string]session{},
		attempts:           map[string]attempt{},
		history:            map[string][]Sample{},
		events:             []map[string]any{},
	}, nil
}
func (c *Controller) node(name string) (platform.Node, bool) {
	for _, g := range [][]platform.Node{c.Config.Backends, c.Config.Gateways} {
		for _, n := range g {
			if n.Name == name {
				return n, true
			}
		}
	}
	return platform.Node{}, false
}
func (c *Controller) isBackend(name string) bool {
	for _, n := range c.Config.Backends {
		if n.Name == name {
			return true
		}
	}
	return false
}
func (c *Controller) call(ctx context.Context, node platform.Node, method, path string, body []byte, headers map[string]string) (int, []byte, error) {
	req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(node.URL, "/")+path, bytes.NewReader(body))
	if e != nil {
		return 0, nil, e
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := c.Client
	if strings.HasPrefix(path, "/api/workspace") || strings.HasPrefix(path, "/api/backup/restore") {
		client = &http.Client{Transport: c.Client.Transport, Timeout: 20 * time.Second, CheckRedirect: c.Client.CheckRedirect}
	}
	resp, e := client.Do(req)
	if e != nil {
		return 0, nil, e
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, raw, e
}
func (c *Controller) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/brand", func(w http.ResponseWriter, r *http.Request) {
		title := "HMengine-DNS"
		if c.Config.Remark != "" {
			title += "（" + c.Config.Remark + "）"
		}
		platform.JSON(w, 200, map[string]string{"title": title, "remark": c.Config.Remark, "version": Version})
	})
	mux.HandleFunc("POST /api/audit", c.auth("read", c.auditAPI))
	mux.HandleFunc("POST /api/login", c.login)
	mux.HandleFunc("POST /api/logout", c.auth("read", func(w http.ResponseWriter, r *http.Request, s session) {
		cookie, _ := r.Cookie("hm_dns")
		c.mu.Lock()
		delete(c.sessions, cookie.Value)
		c.mu.Unlock()
		c.accessLog(r, s, "logout", "success", "主动退出")
		http.SetCookie(w, &http.Cookie{Name: "hm_dns", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		platform.JSON(w, 200, map[string]bool{"ok": true})
	}))
	sessionStatus := func(w http.ResponseWriter, r *http.Request, s session) {
		platform.JSON(w, 200, s.status())
	}
	mux.HandleFunc("GET /api/me", c.auth("read", sessionStatus))
	mux.HandleFunc("POST /api/session/activity", c.withSession("read", true, sessionStatus))
	mux.HandleFunc("GET /api/nodes", c.auth("read", func(w http.ResponseWriter, r *http.Request, s session) {
		platform.JSON(w, 200, map[string]any{"backends": c.Config.Backends, "gateways": c.Config.Gateways})
	}))
	mux.HandleFunc("GET /api/events", c.auth("read", c.eventResponse))
	mux.HandleFunc("GET /api/history", c.auth("read", c.historyResponse))
	mux.HandleFunc("GET /api/node-status", c.auth("read", c.nodeSummary))
	mux.HandleFunc("GET /api/node-resources", c.auth("read", c.nodeTrendData))
	mux.HandleFunc("POST /api/node-ops", c.auth("read", c.nodeOperationAPI))
	mux.HandleFunc("GET /api/summary", c.auth("read", c.summaryResponse))
	mux.HandleFunc("GET /api/trend", c.auth("read", c.trendResponse))
	mux.HandleFunc("GET /api/sync-status", c.auth("read", c.synchronization))
	c.registerBackups(mux)
	mux.HandleFunc("POST /api/console", c.auth("read", c.consoleAPI))
	mux.HandleFunc("/api/node", c.auth("read", c.proxy))
	mux.HandleFunc("POST /api/blocks/import/preview", c.auth("write", c.previewRecordImport))
	mux.HandleFunc("POST /api/common_records/import/preview", c.auth("write", c.previewRecordImport))
	mux.HandleFunc("POST /api/records/import/preview", c.auth("write", c.previewRecordImport))
	mux.HandleFunc("POST /api/diagnose", c.auth("read", c.diagnostics))
	mux.HandleFunc("POST /api/diagnostics", c.auth("read", c.diagnostics))
	mux.HandleFunc("GET /api/diagnostics/views", c.auth("read", c.diagnosticViews))
	mux.HandleFunc("GET /api/about", aboutHTTP)
	mux.HandleFunc("GET /api/notices", noticesHTTP)
	registerWeb(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Referrer-Policy", "same-origin")
		if !model.Allowed(c.Config.HTTP.AllowedCIDRs, platform.IP(r.RemoteAddr)) {
			http.Error(w, "来源不允许", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "GET" && r.Method != "HEAD" {
			origin := r.Header.Get("Origin")
			if origin != "" {
				u, e := url.Parse(origin)
				if e != nil || u.Host != r.Host {
					http.Error(w, "来源校验失败", 403)
					return
				}
			}
			if r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "需要 application/json", 415)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}
func (c *Controller) auth(action string, h func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return c.withSession(action, false, h)
}

func (c *Controller) withSession(action string, renew bool, h func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, e := r.Cookie("hm_dns")
		if e != nil {
			http.Error(w, "需要登录", 401)
			return
		}
		c.mu.Lock()
		now := time.Now()
		s, ok := c.sessions[cookie.Value]
		if !ok {
			c.mu.Unlock()
			http.Error(w, "登录已失效", 401)
			return
		}
		if !now.Before(s.Expires) {
			delete(c.sessions, cookie.Value)
			c.mu.Unlock()
			c.accessLog(r, s, "expire", "success", "会话到期")
			http.Error(w, "长时间未操作，请重新登录", 401)
			return
		}
		if sid := r.Header.Get("X-HM-Session"); sid != "" && sid != s.DiagnosticSession {
			c.mu.Unlock()
			http.Error(w, "登录身份已改变，请重新进入", 401)
			return
		}
		if !platform.Can(s.Role, action) {
			c.mu.Unlock()
			c.accessLog(r, s, "permission", "denied", "权限不足")
			http.Error(w, "权限不足", 403)
			return
		}
		if renew {
			s.Active = now
			s.Expires = now.Add(c.sessionIdleTimeout)
			c.sessions[cookie.Value] = s
		}
		c.mu.Unlock()
		if renew {
			c.setSessionCookie(w, r, cookie.Value)
		}
		w.Header().Set("X-HM-Session", s.DiagnosticSession)
		if !c.console.admit(s.User, r) {
			http.Error(w, "操作过于频繁，请稍后重试", 429)
			return
		}
		defer c.console.leave(s.User, r)
		s.Remote = platform.IP(r.RemoteAddr).String()
		aw := &auditWriter{ResponseWriter: w}
		h(aw, r, s)
		if aw.code == 403 {
			c.accessLog(r, s, "permission", "denied", "操作未获授权")
		}
	}
}

func (c *Controller) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	maxAge := int((c.sessionIdleTimeout-1)/time.Second) + 1
	http.SetCookie(w, &http.Cookie{
		Name: "hm_dns", Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode,
	})
}

func (c *Controller) login(w http.ResponseWriter, r *http.Request) {
	ip := platform.IP(r.RemoteAddr).String()
	c.mu.Lock()
	a := c.attempts[ip]
	if time.Since(a.Start) > time.Minute {
		a = attempt{Start: time.Now()}
	}
	a.Count++
	if len(c.attempts) > 4096 {
		for k := range c.attempts {
			delete(c.attempts, k)
			break
		}
	}
	c.attempts[ip] = a
	c.mu.Unlock()
	if a.Count > 10 {
		c.accessLog(r, session{}, "limit", "denied", "登录尝试过于频繁")
		http.Error(w, "登录尝试过多，请稍后重试", 429)
		return
	}
	var v struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if e := platform.Decode(w, r, &v); e != nil {
		platform.Error(w, 400, e)
		return
	}
	for _, u := range c.Config.Users {
		if u.Name == v.Name && bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(v.Password)) == nil {
			raw := make([]byte, 32)
			if _, e := rand.Read(raw); e != nil {
				platform.Error(w, 500, e)
				return
			}
			token := hex.EncodeToString(raw)
			c.expireAuditSessions()
			c.mu.Lock()
			now := time.Now()

			if len(c.sessions) >= 2048 {
				c.mu.Unlock()
				c.accessLog(r, session{User: v.Name}, "login", "failed", "会话数量已达上限")
				http.Error(w, "会话数量已达上限", 503)
				return
			}
			s := session{SignedIn: now, Active: now, Remote: ip, DiagnosticSession: operationID(), User: u.Name, Role: u.Role, Expires: now.Add(c.sessionIdleTimeout)}
			c.sessions[token] = s
			c.mu.Unlock()
			c.setSessionCookie(w, r, token)
			c.accessLog(r, s, "login", "success", "登录成功")
			platform.JSON(w, 200, s.status())
			return
		}
	}
	c.accessLog(r, session{User: v.Name}, "login", "failed", "账号或密码验证失败")
	http.Error(w, "用户名或密码错误", 401)
}
func (c *Controller) proxy(w http.ResponseWriter, r *http.Request, s session) {
	node, ok := c.node(r.URL.Query().Get("node"))
	if !ok {
		http.Error(w, "节点不存在", 404)
		return
	}
	path := r.URL.Query().Get("path")
	if path == "/api/backup/restore" {
		platform.Error(w, 409, errors.New("请通过备份与恢复进行安全预览并提交"))
		return
	}
	action := "read"
	allowed := false
	if r.Method == "GET" {
		switch path {
		case "/api/upstream-stats":
			allowed = c.isBackend(node.Name)
		case "/api/state", "/api/status", "/api/metrics", "/api/audit", "/api/backup", "/api/cache", "/api/about", "/api/notices":
			allowed = true
		}
	} else {
		switch {
		case (strings.HasPrefix(path, "/api/policies/") || strings.HasPrefix(path, "/api/views/") || strings.HasPrefix(path, "/api/zones/")) && r.Method == "POST":
			allowed = c.isBackend(node.Name) && r.URL.Query().Get("scope") == "management" && r.URL.Query().Get("group") != "" && managementPath(path)
			if strings.HasSuffix(path, "/preview") || strings.HasSuffix(path, "/apply") {
				action = "write"
			}
		case (path == "/api/routing/query" || path == "/api/routing/preview" || path == "/api/routing/apply") && r.Method == "POST":
			allowed = c.isBackend(node.Name) && r.URL.Query().Get("scope") == "management" && r.URL.Query().Get("group") != ""
			if path != "/api/routing/query" {
				action = "write"
			}
		case (path == "/api/routing/stats" || path == "/api/routing/test" || path == "/api/routing/refresh") && r.Method == "POST":
			// 手动操作要求管理员权限，但只能在所选节点执行，不能由主节点代执行。
			allowed = c.isBackend(node.Name) && r.URL.Query().Get("scope") == ""
			if path != "/api/routing/stats" && !platform.Can(s.Role, "write") {
				http.Error(w, "权限不足", 403)
				return
			}
		case (strings.HasPrefix(path, "/api/blocks/") || strings.HasPrefix(path, "/api/records/") || strings.HasPrefix(path, "/api/common_records/")) && r.Method == "POST":
			allowed = c.isBackend(node.Name) && r.URL.Query().Get("scope") == "management" && managementPath(path)
			if !strings.HasSuffix(path, "/query") && path != "/api/blocks/match" && path != "/api/blocks/stats" {
				action = "write"
			}
		case path == "/api/state" && r.Method == "PUT":
			allowed = true
			action = "write"
		case (path == "/api/preview" || path == "/api/backup/preview" || path == "/api/backup/restore") && r.Method == "POST":
			allowed = true
			action = "write"
		case path == "/api/control" && r.Method == "POST":
			allowed = true
			action = "control"
		case path == "/api/cache/clear" && r.Method == "POST":
			allowed = true
			action = "control"
		case path == "/api/cluster/voter" && r.Method == "POST":
			allowed = true
			action = "write"
		case (path == "/api/ha/preview" || path == "/api/ha/switch") && r.Method == "POST":
			allowed = true
			action = "write"
		}
	}
	if !allowed {
		http.Error(w, "接口不允许", 400)
		return
	}
	if !platform.Can(s.Role, action) {
		http.Error(w, "权限不足", 403)
		return
	}
	managed := r.URL.Query().Get("scope") == "management"
	if scope := r.URL.Query().Get("scope"); scope != "" && scope != "management" {
		platform.Error(w, 400, errors.New("管理范围无效"))
		return
	}
	if managed && (!c.isBackend(node.Name) || !managementPath(path)) {
		platform.Error(w, 400, errors.New("该接口不属于公共配置管理"))
		return
	}
	var body []byte
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		var e error
		body, e = io.ReadAll(r.Body)
		if e != nil {
			platform.Error(w, 400, e)
			return
		}
	}
	if path == "/api/backup" && !platform.Can(s.Role, "write") {
		http.Error(w, "权限不足", 403)
		return
	}
	finishAudit := c.trackProxy(r, s, path, body)
	if finishAudit != nil {
		defer func() { finishAudit(w, node.Name) }()
	}
	blockQuery := path == "/api/blocks/query" || path == "/api/blocks/stats"
	recordQuery := blockQuery || path == "/api/policies/query" || path == "/api/views/query" || path == "/api/zones/query" || path == "/api/routing/query" || path == "/api/records/query" || path == "/api/common_records/query"
	if recordQuery {
		var query struct{ Mode string }
		if err := json.Unmarshal(body, &query); err != nil {
			platform.Error(w, 400, err)
			return
		}
		// 导出、回收站和写入结果核对仅开放给管理员。操作结果必须向主节点查询。
		switch query.Mode {
		case "batch", "batches", "batch_export", "export", "recycle", "result", "selection", "ids", "link_ids", "link_selection", "link_export", "candidate_ids", "candidates":
			if !platform.Can(s.Role, "write") {
				http.Error(w, "权限不足", 403)
				return
			}
			if query.Mode == "result" {
				action = "write"
			}
		}
	}
	if path == "/api/state" && r.Method == "PUT" {
		var cmd model.Command
		if e := json.Unmarshal(body, &cmd); e != nil {
			platform.Error(w, 400, e)
			return
		}
		cmd.Actor = s.User
		cmd.BlocksIncluded = cmd.State.Blocks != nil && len(cmd.State.Blocks) == 0
		cmd.CommonIncluded = cmd.State.CommonRecords != nil && len(cmd.State.CommonRecords) == 0
		if cmd.Time == 0 {
			cmd.Time = time.Now().Unix()
		}
		body, _ = json.Marshal(cmd)
	}
	if recordQuery || strings.HasPrefix(path, "/api/policies/") || strings.HasPrefix(path, "/api/views/") || strings.HasPrefix(path, "/api/zones/") || strings.HasPrefix(path, "/api/routing/") || path == "/api/blocks/apply" || path == "/api/blocks/preview" || path == "/api/control" || path == "/api/backup/restore" || path == "/api/ha/switch" || path == "/api/records/apply" || path == "/api/records/preview" || path == "/api/common_records/apply" || path == "/api/common_records/preview" {
		var obj map[string]json.RawMessage
		if e := json.Unmarshal(body, &obj); e != nil || obj == nil {
			if e == nil {
				e = errors.New("请求必须为 JSON 对象")
			}
			platform.Error(w, 400, e)
			return
		}
		if recordQuery {
			for key := range obj {
				if key != "mode" && key != "Mode" && strings.EqualFold(key, "mode") {
					http.Error(w, "无效的查询字段", 400)
					return
				}
			}
			if obj["Mode"] != nil && obj["mode"] != nil {
				http.Error(w, "查询模式重复", 400)
				return
			}
		}
		for key := range obj {
			if strings.EqualFold(key, "actor") {
				delete(obj, key)
			}
		}
		obj["actor"], _ = json.Marshal(s.User)
		body, _ = json.Marshal(obj)
	}
	if path == "/api/cache/clear" {
		platform.Error(w, 409, errors.New("请先通过节点管理预览清理范围"))
		return
	}
	if path == "/api/control" {
		var op struct{ Action string }
		if json.Unmarshal(body, &op) != nil || op.Action != "refresh" && op.Action != "resume" {
			platform.Error(w, 409, errors.New("请先通过节点管理预览暂停影响"))
			return
		}
	}
	anchor := node.Name
	if !managed && needsPolicySchema(path, body) {
		platform.Error(w, 400, errors.New("包含访问策略的恢复必须选择管理对象"))
		return
	}
	if managed {
		group, target, err := c.managementTarget(r.Context(), anchor, action == "write", r.URL.Query().Get("group"))
		if err != nil {
			platform.Error(w, 503, err)
			return
		}
		node = target
		if path == "/api/policies/stats" {
			var q policyProbe
			if json.Unmarshal(body, &q) != nil || len(q.ID) > 128 {
				platform.Error(w, 400, errors.New("统计条件无效"))
				return
			}
			setManagementHeaders(w, group)
			platform.JSON(w, 200, c.policyReport(r.Context(), group, q, false))
			return
		}
		if needsPolicySchema(path, body) && !c.policyReport(r.Context(), group, policyProbe{Sync: true}, true).Ready {
			platform.Error(w, 409, errors.New("无法确认所有纳管网关及当前组后端支持新版访问策略，请检查节点版本和连接"))
			return
		}
		if blockQuery {
			body, err = c.blockMetrics(r.Context(), group.Cluster, body)
			if err != nil {
				platform.Error(w, 400, err)
				return
			}
		}
		setManagementHeaders(w, group)
	} else if action == "write" && path != "/api/preview" && path != "/api/backup/preview" && path != "/api/ha/preview" && path != "/api/ha/switch" {
		code, raw, e := c.call(r.Context(), node, "GET", "/api/status", nil, nil)
		if e != nil || code != 200 {
			platform.Error(w, 503, errors.New("无法发现 master"))
			return
		}
		var status struct {
			Master string `json:"master"`
		}
		if json.Unmarshal(raw, &status) != nil || status.Master == "" {
			platform.Error(w, 503, errors.New("集群暂时没有 master"))
			return
		}
		target, exists := c.node(status.Master)
		if !exists || !c.isBackend(target.Name) {
			platform.Error(w, 503, errors.New("master 未在控制器纳管列表中"))
			return
		}
		node = target
	}
	if path == "/api/audit" {
		path += "?limit=100"
	}
	var sw nodeOutcome
	if path == "/api/ha/switch" {
		var err error
		sw, err = c.startSwitch(node.Name, body, s, r.Header.Get("X-HM-Confirm-Primary"))
		if err != nil {
			platform.Error(w, 409, err)
			return
		}
	}
	callPath := path
	if strings.HasSuffix(path, "/apply") || path == "/api/backup/restore" || path == "/api/state" && r.Method == "PUT" {
		callPath += "?origin=web"
	}
	code, raw, e := c.call(r.Context(), node, r.Method, callPath, body, nil)
	if sw.ID != "" && c.journal != nil {
		sw.Duration = time.Now().UnixMilli() - sw.Time
		sw.Result = "unknown"
		sw.Message = "需核对节点交接状态"
		if e == nil && code == 200 {
			sw.Result = "success"
			sw.Message = "已完成交接"
		}
		if err := c.nodeLog(sw); err != nil {
			log.Printf("节点交接回执保存失败 %v", err)
		}
	}
	retryDiscovery := managed && action == "read" && (e != nil || code == http.StatusServiceUnavailable)
	if managed && code == 409 && e == nil {
		var rejected struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &rejected) == nil && rejected.Error == "not_master" {
			retryDiscovery = true
		}
	}
	if retryDiscovery && r.Context().Err() == nil {
		c.syncVersion.Add(1)
		if group, target, err := c.managementTarget(r.Context(), anchor, action == "write", r.URL.Query().Get("group")); err == nil {
			node = target
			setManagementHeaders(w, group)
			code, raw, e = c.call(r.Context(), node, r.Method, callPath, body, nil)
		}
	}
	if callPath != path && code == 200 {
		captureAuditResult(w, raw)
	}
	if path == "/api/backup/restore" {
		log.Printf("备份审计 操作=恢复 用户=%q 节点=%q HTTP=%d 错误=%v", s.User, node.Name, code, e)
	}
	if e != nil {
		platform.Error(w, 502, e)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-HM-Sync-Node", node.Name)
	if code >= 200 && code < 300 && action == "write" {
		c.syncVersion.Add(1)
	}
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}
func (c *Controller) CollectOnce(ctx context.Context) {
	defer func() { c.console.collect.Store(time.Now().UnixMilli()) }()
	c.expireAuditSessions()
	c.collectControllerResources()
	round := time.Now()
	if c.journal != nil {
		c.metricsMu.Lock()
		c.journal.collecting = true
		c.metricsMu.Unlock()
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, group := range [][]platform.Node{c.Config.Backends, c.Config.Gateways} {
		for _, node := range group {
			wg.Add(1)
			go func(n platform.Node) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				sample := Sample{Time: time.Now()}
				code, raw, e := c.call(ctx, n, "GET", "/api/metrics", nil, nil)
				if e == nil && code == 200 {
					e = json.Unmarshal(raw, &sample.Metrics)
					if _, ok := sample.Metrics["requests"].(float64); e == nil && !ok {
						e = errors.New("指标缺少请求数")
					}
				} else if e == nil {
					e = fmt.Errorf("指标 HTTP %d", code)
				}
				if e != nil {
					sample.Error = e.Error()
				}
				code, raw, e = c.call(ctx, n, "GET", "/api/status", nil, nil)
				if e != nil || code != 200 || json.Unmarshal(raw, &sample.Status) != nil || sample.Status == nil {
					if sample.Error == "" {
						sample.Error = "节点状态采集失败"
					}
					sample.Status = nil
				} else if name, ok := sample.Status["name"]; ok && name != n.Name {
					sample.Error = "节点身份与纳管配置不一致"
					sample.Status = nil
				}
				paths := readPaths(sample.Metrics)
				histogram := readHistogram(sample.Metrics)
				c.metricsMu.Lock()
				defer c.metricsMu.Unlock()
				hist := c.history[n.Name]
				previous := c.histograms[n.Name]
				c.measure(n.Name, &sample, hist, histogram, paths)
				c.recordMinute(n.Name, sample, hist, histogram, previous)
				cut := sample.Time.Add(-c.Config.Retention)
				start := 0
				for start < len(hist) && hist[start].Time.Before(cut) {
					start++
				}
				hist = append(append([]Sample(nil), hist[start:]...), sample)
				max := int(c.Config.Retention/c.Config.Interval) + 1
				if len(hist) > max {
					hist = hist[len(hist)-max:]
				}
				c.history[n.Name] = hist
			}(node)
		}
	}
	wg.Wait()
	c.metricsMu.Lock()
	c.clusterAlerts()
	c.linkForwardEvents(round)
	if c.journal != nil {
		c.journal.collecting = false
	}
	c.metricsMu.Unlock()
	c.flushEvents()
}
func (c *Controller) event(node, kind string, value any) {
	c.signalEvent(alertKey{Node: node, Kind: kind}, value)
}
func (c *Controller) signalEvent(key alertKey, value any) {
	event := map[string]any{"time": time.Now(), "node": key.Node, "kind": key.Kind, "value": value}
	if key.Source.Path != "" {
		event["source"] = key.Source
	}
	if c.journal != nil {
		c.journal.pending = append(c.journal.pending, event)
	}
	c.events = append(c.events, event)
	limit := 1000
	if c.Config.EventLimit > 0 {
		limit = min(limit, c.Config.EventLimit)
	}
	if len(c.events) > limit {
		c.events = c.events[len(c.events)-limit:]
	}
}
func (c *Controller) Collect(ctx context.Context) {
	for {
		c.CollectOnce(ctx)
		t := time.NewTimer(c.Config.Interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// 统一日志和本地日历时间，不依赖宿主机时区或系统时区数据库。
func init() {
	time.Local = time.FixedZone("Asia/Shanghai", 8*60*60)
}

var eventDatabase = "/var/lib/hmengine-dns/events.db"

func main() {
	path := flag.String("config", "config.yaml", "控制器配置文件")
	hash := flag.Bool("hash-password", false, "从 HM_DNS_PASSWORD 生成 bcrypt 密码哈希")
	versionOnly := flag.Bool("version", false, "显示程序版本并退出")
	flag.Parse()
	if *versionOnly {
		fmt.Printf("HMengine-DNS controller %s\n", Version)
		return
	}
	if infoCommand() {
		return
	}
	if *hash {
		v := os.Getenv("HM_DNS_PASSWORD")
		if len(v) < 12 {
			log.Fatal("HM_DNS_PASSWORD 至少 12 字符")
		}
		b, e := bcrypt.GenerateFromPassword([]byte(v), bcrypt.DefaultCost)
		if e != nil {
			log.Fatal(e)
		}
		fmt.Println(string(b))
		return
	}
	cfg := Config{HTTP: platform.HTTPConfig{Listen: "0.0.0.0:8080", AllowedCIDRs: []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7"}}}
	if e := platform.Load(*path, &cfg); e != nil {
		log.Fatal(e)
	}
	c, e := New(cfg)
	if e != nil {
		log.Fatal(e)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e = c.openJournal(eventDatabase); e != nil {
		log.Fatal(e)
	}
	defer c.journal.db.Close()
	defer c.flushEvents()
	collectDone := make(chan struct{})
	go func() {
		defer close(collectDone)
		expiryDone := make(chan struct{})
		go func() { defer close(expiryDone); c.watchExpiry(ctx) }()
		watchDone := make(chan struct{})
		go func() { defer close(watchDone); c.watchConsole(ctx) }()
		c.Collect(ctx)
		<-watchDone
		<-expiryDone
	}()
	backupDone := make(chan struct{})
	go func() {
		defer close(backupDone)
		c.runBackups(ctx)
	}()
	srv, e := platform.Serve(cfg.HTTP, c.Handler())
	if e != nil {
		log.Fatal(e)
	}
	log.Printf("控制器已启动: %s，版本 %s", cfg.HTTP.Listen, Version)
	logLicense()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(shutdown)
	select {
	case <-collectDone:
	case <-shutdown.Done():
	}
	select {
	case <-backupDone:
	case <-shutdown.Done():
	}
}
