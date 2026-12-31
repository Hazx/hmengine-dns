// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	identityHeader = "X-HM-Identity"
	proofHeader    = "X-HM-Proof"
)

type envelope struct {
	LinkIdentity
	Target   *LinkIdentity `json:"target,omitempty"`
	Operator *operator     `json:"operator,omitempty"`
	Version  int           `json:"protocol_version"`
	Minimum  int           `json:"minimum_version"`
	Time     int64         `json:"time_ms"`
	ID       string        `json:"request_id"`
	Old      bool          `json:"previous,omitempty"`
	Mutual   bool          `json:"mutual_tls,omitempty"`
}

func (l *Links) encode(req *http.Request, old, mutual bool) string {
	x := envelope{LinkIdentity: l.id, Time: time.Now().UnixMilli(), Version: 2, Minimum: l.minimum(), ID: req.Header.Get(NonceHeader), Old: old, Mutual: mutual}
	if target, ok := req.Context().Value(expectedKey).(LinkIdentity); ok {
		x.Target = &target
	}
	if op, ok := req.Context().Value(operatorKey).(operator); ok && l.id.Component == "controller" && op.Actor != "" {
		x.Operator = &op
	}
	raw, _ := json.Marshal(x)
	return base64.RawURLEncoding.EncodeToString(raw)
}
func parseEnvelope(token, id string) (envelope, string) {
	var x envelope
	if len(token) > 8192 {
		return x, "IDENTITY_MISMATCH"
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || json.Unmarshal(raw, &x) != nil || x.ID != id || x.Time <= 0 || x.Boot == "" || x.Instance == "" {
		return x, "IDENTITY_MISMATCH"
	}
	if x.Version != 2 || x.Minimum > 2 || x.Minimum < 1 {
		return x, "PROTOCOL_INCOMPATIBLE"
	}
	switch x.Component {
	case "gateway", "backend", "controller", "monitor":
	default:
		return x, "IDENTITY_MISMATCH"
	}
	return x, ""
}
func channelIdentity(state *tls.ConnectionState, id LinkIdentity) bool {
	return state != nil && len(state.VerifiedChains) > 0 && len(state.PeerCertificates) > 0 && certIdentity(state.PeerCertificates[0], id)
}
func permitted(target string, peer LinkIdentity, r *http.Request) bool {
	method, path := r.Method, r.URL.Path
	get := method == http.MethodGet
	post := method == http.MethodPost
	if peer.Component == "monitor" {
		return get && path == "/api/metrics"
	}
	if target == "gateway" {
		return peer.Component == "controller"
	}
	if target != "backend" {
		return false
	}
	if peer.Component == "gateway" {
		return get && (path == "/heartbeat" || path == "/api/blocks" || path == "/api/policies/snapshot") || post && path == "/api/resolve"
	}
	switch path {
	case "/api/ha/state", "/api/ha/snapshot", "/api/ha/snapshot/chunk", "/api/cluster/peer", "/api/engine/health":
		return peer.Component == "backend" && get
	case "/api/ha/probe", "/api/ha/sync", "/api/ha/catchup", "/api/ha/abort", "/api/ha/stage", "/api/ha/prepare", "/api/ha/install", "/api/ha/finish", "/api/ha/confirm", "/api/ha/snapshot/start", "/api/ha/snapshot/release":
		return peer.Component == "backend" && post
	case "/api/ha/preview", "/api/ha/switch", "/api/ha/cancel", "/api/ha/resume":
		return (peer.Component == "backend" || peer.Component == "controller") && post
	case "/api/status":
		return get && (peer.Component == "controller" || peer.Component == "backend")
	case "/api/resolve":
		return false
	}
	return peer.Component == "controller"
}
func (l *Links) inbound(r *http.Request, key []byte) (*http.Request, string) {
	token, proof := r.Header.Get(identityHeader), r.Header.Get(proofHeader)
	if token == "" && proof == "" {
		if l.minimum() > 1 {
			return r, "PROTOCOL_INCOMPATIBLE"
		}
		return r, ""
	}
	if token == "" || !equalSignature(proof, mac(key, "hmengine-dns/identity-request/2", r.Header.Get(SignatureHeader), token)) {
		return r, "AUTH_FAILED"
	}
	x, reason := parseEnvelope(token, r.Header.Get(NonceHeader))
	if reason != "" {
		return r, reason
	}
	if l != nil {
		// 发送端已确认过的归属也由接收端在业务处理之前核实，防止地址复用后误执行旧指令。
		if to := x.Target; to != nil {
			if to.Component != "" && to.Component != l.id.Component || to.Name != "" && to.Name != l.id.Name || to.Instance != "" && to.Instance != l.id.Instance {
				return r, "IDENTITY_MISMATCH"
			}
			if to.Cluster != "" && to.Cluster != l.id.Cluster {
				return r, "CLUSTER_MISMATCH"
			}
		}
		if x.Component == "backend" && l.id.Component == "backend" && x.Cluster != l.id.Cluster {
			return r, "CLUSTER_MISMATCH"
		}
		if l.Strict() && (!channelIdentity(r.TLS, x.LinkIdentity) || !permitted(l.id.Component, x.LinkIdentity, r)) {
			return r, "IDENTITY_MISMATCH"
		}
	}
	return withCaller(r, x), ""
}
func (l *Links) checkResponse(req *http.Request, resp *http.Response, key []byte, sign string, v *exchangeSample) error {
	token, proof := resp.Header.Get(identityHeader), resp.Header.Get(proofHeader)
	if token == "" && proof == "" {
		if l.minimum() > 1 {
			return &LinkError{"PROTOCOL_INCOMPATIBLE", "对端未使用要求的通信协议"}
		}
		return nil
	}
	if token == "" || !equalSignature(proof, mac(key, "hmengine-dns/identity-response/2", req.Header.Get(proofHeader), sign, token)) {
		return &LinkError{"RESPONSE_UNVERIFIED", "响应身份声明验签失败"}
	}
	x, code := parseEnvelope(token, req.Header.Get(NonceHeader))
	if code != "" {
		return &LinkError{code, "响应协议或身份无效"}
	}
	want, _ := req.Context().Value(expectedKey).(LinkIdentity)
	if want.Component != "" && want.Component != x.Component || want.Name != "" && want.Name != x.Name || want.Instance != "" && want.Instance != x.Instance {
		return &LinkError{"IDENTITY_MISMATCH", "响应组件、名称或节点实例与当前目标不符"}
	}
	if want.Cluster != "" && want.Cluster != x.Cluster {
		return &LinkError{"CLUSTER_MISMATCH", "对端集群归属不符"}
	}
	if l.Strict() && (!x.Mutual || !channelIdentity(resp.TLS, x.LinkIdentity)) {
		return &LinkError{"IDENTITY_MISMATCH", "对端证书与声明的节点身份不符"}
	}
	if v != nil {
		v.stamp = x.Time
		v.peer = x.LinkIdentity
		v.old = v.old || x.Old
		v.mutual = x.Mutual && resp.TLS != nil
		v.verified = true
	}
	return nil
}
func (l *Links) signingKey() (string, bool) {
	_, previous, signOld, _ := l.Rotation()
	if signOld {
		return previous, true
	}
	return l.active, false
}
func (l *Links) checkRotation() bool {
	return l != nil && l.previous != "" && time.Now().Before(l.expires)
}
func validMarker(s string, size int) bool {
	if len(s) != 2*size {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func limits(path string) (request, response int64) {
	switch path {
	case "/api/resolve":
		return 65535, 65535 + 65536 + 4
	case "/api/diagnose":
		return 65535, 1 << 20
	case "/heartbeat":
		return 4096, 8 << 20
	case "/api/metrics", "/api/status", "/api/engine/health", "/api/blocks", "/api/policies/snapshot":
		return 4096, responseLimit
	case "/api/cluster/peer", "/api/ha/probe", "/api/control", "/api/control/receipt", "/api/operations/receipt":
		return 128 << 10, 1 << 20
	case "/api/ha/snapshot/chunk":
		return 4096, 1 << 20
	}
	return requestLimit, responseLimit
}
func ClassifyResponse(body []byte, status int) string {
	var item struct {
		Code string `json:"error_code"`
	}
	if status < 400 || len(body) > 8192 || json.Unmarshal(body, &item) != nil {
		return ""
	}
	switch item.Code {
	case "AUTH_FAILED", "CLOCK_SKEW", "REPLAY_REJECTED", "AUTH_CAPACITY", "IDENTITY_MISMATCH", "CLUSTER_MISMATCH", "PROTOCOL_INCOMPATIBLE", "NOT_MASTER", "HISTORY_CONFLICT", "DEADLINE_EXCEEDED", "RESULT_UNKNOWN", "BUSY", "INVALID_REQUEST", "FORBIDDEN", "STORAGE_UNAVAILABLE":
		return item.Code
	}
	return ""
}
func withCaller(req *http.Request, x envelope) *http.Request {
	ctx := context.WithValue(req.Context(), callerKey, x.LinkIdentity)
	if x.Component == "controller" && x.Operator != nil {
		ctx = context.WithValue(ctx, operatorKey, *x.Operator)
	}
	return req.WithContext(ctx)
}
func protocolCode(status int, e error) string {
	if code := ErrorCode(e); code != "TRANSPORT_ERROR" && code != "" {
		return code
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return "DEADLINE_EXCEEDED"
	}
	if strings.TrimSpace(e.Error()) == "not_master" {
		return "NOT_MASTER"
	}
	switch status {
	case 400:
		return "INVALID_REQUEST"
	case 403:
		return "FORBIDDEN"
	case 409:
		return "CONFLICT"
	case 429:
		return "BUSY"
	case 504:
		return "DEADLINE_EXCEEDED"
	}
	return "NODE_ERROR"
}
