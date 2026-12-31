// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

func validHAInstance(s string) bool {
	if len(s) != 32 || strings.ToLower(s) != s {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}

func checkClusterSecurity(cfg *Config) error {
	cc := &cfg.Cluster
	if cc.TransferRate == "" {
		cc.TransferRate = "0MB"
	}
	if cc.TransferConcurrency == 0 {
		cc.TransferConcurrency = 2
	}
	if cc.TransferConcurrency < 1 || cc.TransferConcurrency > 4 || store.StorageBytes(cc.TransferRate) < 0 {
		return errors.New("主备传输并发须为 1 至 4，带宽使用每秒整数 MB、GB 容量")
	}
	if cc.TransferTimeout == 0 {
		cc.TransferTimeout = 5 * time.Minute
	}
	if cc.TransferIdleTimeout == 0 {
		cc.TransferIdleTimeout = 15 * time.Second
	}
	if cc.TransferRetries == nil {
		n := 2
		cc.TransferRetries = &n
	}
	if cc.TransferTimeout < time.Second || cc.TransferTimeout > time.Hour || cc.TransferIdleTimeout < 10*time.Millisecond || cc.TransferIdleTimeout > cc.TransferTimeout || *cc.TransferRetries < 0 || *cc.TransferRetries > 5 {
		return errors.New("主备传输总时间须为 1s 至 1h，无进展时限至少 10ms 且不超过总时限，分块重试次数须为 0 至 5")
	}
	if cc.RaftCertificateTTL == 0 {
		cc.RaftCertificateTTL = 30 * 24 * time.Hour
	}
	if cc.RaftRenewBefore == 0 {
		cc.RaftRenewBefore = 7 * 24 * time.Hour
	}
	if cc.RaftCertificateTTL < time.Hour || cc.RaftCertificateTTL > 365*24*time.Hour || cc.RaftRenewBefore < time.Minute || cc.RaftRenewBefore > cc.RaftCertificateTTL*3/4 {
		return errors.New("Raft 证书有效期须为 1h 至 8760h，提前续期时间须为 1m 至有效期的四分之三")
	}
	seen := map[string]bool{}
	for _, peer := range cc.Peers {
		if e := platform.ValidateEndpoint(peer.API); e != nil {
			return e
		}
		if pin := peer.InstanceID; pin != "" {
			if !validHAInstance(pin) || seen[pin] {
				return errors.New("成员 instance_id 须为互不相同的 32 位小写十六进制标识")
			}
			seen[pin] = true
		}
	}
	if cc.RaftPreviousPasswordFile != "" {
		if cc.RaftPasswordFile == "" {
			return errors.New("配置 Raft 旧密码文件时须提供独立的新密码文件")
		}
		_, e := time.Parse(time.RFC3339, cc.RaftPreviousUntil)
		if e != nil {
			return errors.New("Raft 双信任须指定 RFC3339 截止时间")
		}
	} else if cc.RaftSignPrevious || cc.RaftPreviousUntil != "" {
		return errors.New("Raft 轮换须指定旧密码文件")
	}
	return nil
}
func (b *Backend) validatePeerLinks() error {
	for _, p := range b.Config.Cluster.Peers {
		if e := b.Links.ValidateEndpoint(p.API); e != nil {
			return e
		}
		if p.InstanceID != "" && (p.ID == b.Config.Name) != (p.InstanceID == b.ha.identity.Instance) {
			return errors.New("成员目录与本机持久化实例不一致")
		}
	}
	return nil
}
func (b *Backend) pairIdentityRequired() bool {
	return b.Config.Cluster.PairRequireIdentity || b.Links.Strict() || b.pair.peer.InstanceID != ""
}
func (b *Backend) pairExpectedInstance() string {
	if pin := b.pair.peer.InstanceID; pin != "" {
		return pin
	}
	if pin := b.pair.instance.Load(); pin != nil {
		return *pin
	}
	return ""
}
func (b *Backend) checkPairInstance(instance string) bool {
	if instance == "" {
		return !b.pairIdentityRequired()
	}
	pin := b.pairExpectedInstance()
	return validHAInstance(instance) && instance != b.ha.identity.Instance && (pin == "" || pin == instance)
}

// 在同一代次、同一业务摘要且操作历史一致时确认实例，不在探测收包线程写库。
func (b *Backend) rememberPeerLocked(instance string) error {
	if !b.checkPairInstance(instance) {
		return errPairIdentity
	}
	if instance == "" || instance == b.pair.meta.PeerInstance {
		return nil
	}
	m := b.pair.meta
	m.PeerInstance = instance
	if err := b.savePairMetaLocked(m); err != nil {
		return err
	}
	b.pair.instance.Store(&instance)
	return nil
}

func (b *Backend) pairCaller(r *http.Request) bool {
	management := false
	switch r.URL.Path {
	case "/api/ha/cancel", "/api/ha/resume", "/api/ha/receipt", "/api/ha/switch", "/api/ha/preview":
		management = true
	}
	id, ok := platform.Caller(r)
	if !ok {
		return !b.Links.Strict() && (management || !b.pairIdentityRequired())
	}
	if id.Component == "controller" {
		return management
	}
	return id.Component == "backend" && id.Name == b.pair.peer.ID && id.Cluster == b.Config.ClusterID && b.checkPairInstance(id.Instance)
}
func (b *Backend) raftCaller(r *http.Request) bool {
	id, ok := platform.Caller(r)
	if !ok {
		return !b.Links.Strict() && !b.Config.Cluster.RaftRequireIdentity
	}
	if id.Component != "backend" || id.Cluster != b.Config.ClusterID || b.ha.security == nil {
		return false
	}
	return b.ha.security.known(id.Name, id.Instance, "")
}

func (b *Backend) securityFields(out map[string]any) {
	if r := b.ha.security; r != nil {
		out["raft_security"] = r.metrics()
	}
	if p := b.pair; p != nil {
		out["pair_security"] = map[string]any{"require_identity": b.pairIdentityRequired(), "peer_instance": b.pairExpectedInstance(), "pinned": p.peer.InstanceID != "", "transfer_retries": p.transferRetries.Load(), "transfer_timeouts": p.transferTimeouts.Load(), "transfer_rate": b.Config.Cluster.TransferRate, "transfer_concurrency": b.Config.Cluster.TransferConcurrency, "active_receivers": len(p.receivers), "active_senders": len(p.senders)}
	}
}

var errPairIdentity = errors.New("主备对端身份与已登记实例不匹配")

// 业务错误通过稳定类型传递。签名校验和 HTTP 超时在客户端另一层处理。
func pairReplyError(w http.ResponseWriter, e error) {
	code, msg := "PAIR_REJECTED", "主备请求未通过业务校验"
	switch {
	case errors.Is(e, errPairHistory):
		code, msg = "HISTORY_CONFLICT", errPairHistory.Error()
	case errors.Is(e, errPairChanged):
		code, msg = "PAIR_STATE_CHANGED", errPairChanged.Error()
	case errors.Is(e, errPairIdentity):
		code, msg = "IDENTITY_MISMATCH", errPairIdentity.Error()
	}
	platform.JSON(w, 409, map[string]any{"error": msg, "error_code": code, "retryable": false})
}
func pairRemoteError(status int, raw []byte) *pairHTTPError {
	var info struct {
		Code  string `json:"error_code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &info)
	if info.Code == "" && status == 409 && info.Error == errPairHistory.Error() {
		info.Code = "HISTORY_CONFLICT"
	}
	text := "对端拒绝请求"
	switch info.Code {
	case "HISTORY_CONFLICT":
		text = errPairHistory.Error()
	case "PAIR_STATE_CHANGED":
		text = errPairChanged.Error()
	case "IDENTITY_MISMATCH", "CLUSTER_MISMATCH":
		text = errPairIdentity.Error()
	case "BUSY", "DEADLINE_EXCEEDED":
		text = "对端繁忙或超时"
	case "PROTOCOL_INCOMPATIBLE", "CLOCK_SKEW", "AUTH_FAILED", "REPLAY_REJECTED", "AUTH_CAPACITY":
		text = "对端未接受本次认证 · " + info.Code
	case "PAIR_MANIFEST_EXPIRED":
		text = "快照清单已失效，需重新核对历史"
	default:
		info.Code = "PAIR_HTTP"
	}
	return &pairHTTPError{Code: status, Reason: info.Code, Message: fmt.Sprintf("主备通信 %d · %s", status, text)}
}

func longPairRoute(path string) bool {
	switch path {
	case "/api/ha/sync", "/api/ha/catchup", "/api/ha/stage", "/api/ha/snapshot/start":
		return true
	}
	return false
}
