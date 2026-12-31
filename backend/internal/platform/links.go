// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type LinkConfig struct {
	InternalPasswordFile string     `yaml:"internal_password_file" json:"-"`
	Authentication       AuthConfig `yaml:"authentication" json:"-"`
	Communication        CommConfig `yaml:"communication" json:"-"`
}
type AuthConfig struct {
	Mode                 string        `yaml:"mode"`
	RotationEnabled      bool          `yaml:"rotation_enabled"`
	PreviousPasswordFile string        `yaml:"previous_password_file"`
	RotationGracePeriod  time.Duration `yaml:"rotation_grace_period"`
	RotationStartedAt    string        `yaml:"rotation_started_at"`
	SignPrevious         bool          `yaml:"sign_previous"`
	RequireClientCert    bool          `yaml:"require_client_cert"`
	RequireTLS           bool          `yaml:"require_tls"`
	CAFile               string        `yaml:"ca_file"`
	ClientCert           string        `yaml:"client_cert"`
	ClientKey            string        `yaml:"client_key"`
	ReloadInterval       time.Duration `yaml:"reload_interval"`
	ReplayCapacity       int           `yaml:"replay_capacity"`
	ReplayMemory         string        `yaml:"replay_memory"`
	RequireV2            bool          `yaml:"require_v2"`
}
type CommConfig struct {
	ConnectTimeout       time.Duration `yaml:"connect_timeout"`
	HandshakeTimeout     time.Duration `yaml:"handshake_timeout"`
	HeaderTimeout        time.Duration `yaml:"header_timeout"`
	IdleTimeout          time.Duration `yaml:"idle_timeout"`
	MaxConnections       int           `yaml:"max_connections"`
	ResolveConnections   int           `yaml:"resolve_connections"`
	HeartbeatConnections int           `yaml:"heartbeat_connections"`
	BulkConnections      int           `yaml:"bulk_connections"`
	MaxBulk              int           `yaml:"max_bulk"`
}
type LinkIdentity struct {
	Component string `json:"component"`
	Name      string `json:"name"`
	Cluster   string `json:"cluster_id,omitempty"`
	Instance  string `json:"instance_id,omitempty"`
	Boot      string `json:"boot_id"`
}
type linkContext int

const (
	callerKey linkContext = iota
	expectedKey
	operatorKey
)

type operator struct{ Actor, Role string }

func Caller(r *http.Request) (LinkIdentity, bool) {
	v, ok := r.Context().Value(callerKey).(LinkIdentity)
	return v, ok
}
func Expect(req *http.Request, component, name, cluster, instance string) {
	*req = *req.WithContext(context.WithValue(req.Context(), expectedKey, LinkIdentity{Component: component, Name: name, Cluster: cluster, Instance: instance}))
}
func ExpectRole(req *http.Request, actor, role string) {
	*req = *req.WithContext(context.WithValue(req.Context(), operatorKey, operator{actor, role}))
}
func ValidateEndpoint(raw string) error {
	u, e := url.Parse(raw)
	if e == nil && u.Hostname() != "" && strings.TrimSpace(raw) == raw && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(raw, "#") && !strings.HasSuffix(u.Host, ":") && (u.EscapedPath() == "" || u.EscapedPath() == "/") {
		if u.Port() == "" {
			return nil
		}
		if p, e := strconv.Atoi(u.Port()); e == nil && p >= 1 && p <= 65535 {
			return nil
		}
	}
	return errors.New("节点 URL 仅允许 HTTP(S)、主机和有效端口")
}
func (l *Links) ValidateEndpoint(raw string) error {
	if err := ValidateEndpoint(raw); err != nil {
		return err
	}
	if l != nil && l.cfg.Authentication.RequireTLS && !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return errors.New("此节点要求使用 HTTPS")
	}
	return nil
}
func ResolveSecret(value, file string) (string, error) {
	if file == "" {
		return value, nil
	}
	if value != "" {
		return "", errors.New("密码和密码文件只能设置一项")
	}
	if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() {
		return "", errors.New("无法读取密码文件或文件类型无效")
	}
	f, e := os.Open(file)
	if e != nil {
		return "", errors.New("无法读取密码文件")
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return "", errors.New("密码文件必须是普通文件")
	}
	raw, e := io.ReadAll(io.LimitReader(f, 1027))
	if e != nil || len(raw) > 1026 {
		return "", errors.New("密码文件读取失败或过长")
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if strings.TrimSpace(s) == "" || strings.ContainsAny(s, "\r\n\x00") {
		return "", errors.New("密码文件应有且仅有一行非空内容")
	}
	return s, nil
}

type Links struct {
	id               LinkIdentity
	cfg              LinkConfig
	active, previous string
	expires          time.Time
	runtime          linkRuntime
}

func (l *Links) Strict() bool { return l != nil && l.cfg.Authentication.Mode == "enhanced" }
func (l *Links) Rotation() (string, string, bool, time.Time) {
	if l == nil {
		return "", "", false, time.Time{}
	}
	return l.active, l.previous, l.cfg.Authentication.SignPrevious && time.Now().Before(l.expires), l.expires
}
func OpenLinks(cfg *LinkConfig, secret *string, component, name, cluster, instance string, server *HTTPConfig) (*Links, error) {
	value, e := ResolveSecret(*secret, cfg.InternalPasswordFile)
	if e != nil {
		return nil, e
	}
	if e = ValidatePassword(value); e != nil {
		return nil, e
	}
	if strings.TrimSpace(value) == "replace-with-one-shared-internal-password" {
		return nil, errors.New("必须替换内部密码示例值")
	}
	var nonce [16]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		return nil, e
	}
	boot := hex.EncodeToString(nonce[:])
	if instance == "" {
		instance = boot
	}
	l := &Links{active: value, id: LinkIdentity{component, name, cluster, instance, boot}}
	if e = l.init(cfg, server); e != nil {
		return nil, e
	}
	*secret = value
	return l, nil
}
func (l *Links) SetInstance(id string) { l.id.Instance = id }

type LinkError struct {
	Code    string
	message string
}

func (e *LinkError) Error() string { return e.message }
func ErrorCode(err error) string {
	var typed *LinkError
	if errors.As(err, &typed) {
		return typed.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "DEADLINE_EXCEEDED"
	}
	if errors.Is(err, context.Canceled) {
		return "CANCELED"
	}
	if err == nil {
		return ""
	}
	return "TRANSPORT_ERROR"
}
