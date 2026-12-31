// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/controller/internal/model"
)

const (
	requestLimit    = 8 << 20
	responseLimit   = 16 << 20
	authWindow      = 30 * time.Second
	replayCapacity  = 8192
	TimeHeader      = "X-HM-Time"
	NonceHeader     = "X-HM-Nonce"
	SignatureHeader = "X-HM-Signature"
)

func ValidatePassword(password string) error {
	if len(password) < 24 || len(password) > 1024 || strings.TrimSpace(password) == "" {
		return errors.New("internal_password 必须为 24 至 1024 字节的非空白密码")
	}
	return nil
}

type Authenticator struct {
	key      []byte
	allowed  []string
	link     *Links
	replay   replayTable
	counters struct {
		accepted, rejected, previous atomic.Uint64
		mu                           sync.Mutex
		failures                     map[string]uint64
	}
}

func NewAuth(password string, allowed []string) *Authenticator {
	a := &Authenticator{key: []byte(password), allowed: allowed}
	a.replay.init(replayCapacity * replayShards)
	a.counters.failures = map[string]uint64{}
	return a
}
func (a *Authenticator) reject(code string) {
	a.counters.rejected.Add(1)
	a.counters.mu.Lock()
	a.counters.failures[code]++
	a.counters.mu.Unlock()
}
func (a *Authenticator) describe() map[string]any {
	data := a.replay.describe()
	data["accepted"] = a.counters.accepted.Load()
	data["rejected"] = a.counters.rejected.Load()
	data["previous"] = a.counters.previous.Load()
	a.counters.mu.Lock()
	data["failures"] = maps.Clone(a.counters.failures)
	a.counters.mu.Unlock()
	return data
}
func mac(key []byte, fields ...string) string {
	raw, _ := json.Marshal(fields)
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
func digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func equalSignature(got, expected string) bool {
	a, err := hex.DecodeString(got)
	if err != nil {
		return false
	}
	b, _ := hex.DecodeString(expected)
	return hmac.Equal(a, b)
}
func requestSignature(key []byte, r *http.Request, body []byte) string {
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	return mac(key, "hmengine-dns/request/1", r.Header.Get(TimeHeader), r.Header.Get(NonceHeader), r.Method, host, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get("X-DNS-Client-IP"), digest(body))
}
func responseSignature(key []byte, requestMAC string, status int, h http.Header, body []byte) string {
	return mac(key, "hmengine-dns/response/1", requestMAC, strconv.Itoa(status), h.Get("Content-Type"), h.Get("X-DNS-Version"), h.Get("X-DNS-Cluster"), h.Get("X-DNS-View"), digest(body))
}
func readBounded(r io.Reader, limit int64) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("内部 API 消息超过容量限制")
	}
	return raw, nil
}

func (w *signedWriter) SetWriteDeadline(v time.Time) error {
	return http.NewResponseController(w.dest).SetWriteDeadline(v)
}

type signedWriter struct {
	dest     http.ResponseWriter
	limit    int
	header   http.Header
	body     *bytes.Buffer
	status   int
	overflow bool
}

func (w *signedWriter) Header() http.Header { return w.header }
func (w *signedWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *signedWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.overflow || len(p) > w.limit-w.body.Len() {
		w.overflow = true
		return 0, errors.New("内部 API 响应超过容量限制")
	}
	return w.body.Write(p)
}

func (a *Authenticator) SignRequest(r *http.Request) error {
	return sign(r, a.key)
}
func sign(r *http.Request, key []byte) error {
	if err := ValidatePassword(string(key)); err != nil {
		return err
	}
	limit, _ := limits(r.URL.Path)
	if r.ContentLength > limit {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return errors.New("内部请求超过接口容量")
	}
	raw, e := VerifiedBody(r.Body, limit)
	if r.Body != nil {
		_ = r.Body.Close()
	}
	if e != nil {
		return e
	}
	r.Body = verified(raw)
	if len(raw) == 0 {
		r.Body = http.NoBody
	}
	r.ContentLength = int64(len(raw))
	var id [32]byte
	if _, e = rand.Read(id[:]); e != nil {
		return errors.New("内部认证随机数生成失败")
	}
	for _, h := range []string{"Authorization", "Cookie", "Proxy-Authorization", identityHeader, proofHeader} {
		r.Header.Del(h)
	}
	r.Header.Set(TimeHeader, strconv.FormatInt(time.Now().Unix(), 10))
	r.Header.Set(NonceHeader, hex.EncodeToString(id[:]))
	r.Header.Set(SignatureHeader, requestSignature(key, r, raw))
	return nil
}
func (a *Authenticator) check(r *http.Request, raw []byte) (*http.Request, []byte, bool, string) {
	stamp, err := strconv.ParseInt(r.Header.Get(TimeHeader), 10, 64)
	now := time.Now()
	if err != nil || !validMarker(r.Header.Get(NonceHeader), 32) || !validMarker(r.Header.Get(SignatureHeader), 32) {
		return r, nil, false, "AUTH_FAILED"
	}
	key := a.key
	previous := false
	if !equalSignature(r.Header.Get(SignatureHeader), requestSignature(key, r, raw)) {
		if !a.link.checkRotation() {
			return r, nil, false, "AUTH_FAILED"
		}
		key = []byte(a.link.previous)
		previous = true
		if !equalSignature(r.Header.Get(SignatureHeader), requestSignature(key, r, raw)) {
			return r, nil, false, "AUTH_FAILED"
		}
	}
	req, reason := a.link.inbound(r, key)
	if reason != "" {
		return r, key, previous, reason
	}
	if stamp < now.Add(-authWindow).Unix() || stamp > now.Add(authWindow).Unix() {
		return req, key, previous, "CLOCK_SKEW"
	}
	var id [32]byte
	_, _ = hex.Decode(id[:], []byte(r.Header.Get(NonceHeader)))
	return req, key, previous, a.replay.reserve(r.URL.Path, id, now)
}

var replyBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func (a *Authenticator) Wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !model.Allowed(a.allowed, IP(r.RemoteAddr)) {
			a.reject("SOURCE_DENIED")
			http.Error(w, "来源不允许", 403)
			return
		}
		if ValidatePassword(string(a.key)) != nil {
			http.Error(w, "内部认证不可用", 503)
			return
		}
		if a.link != nil && a.link.cfg.Authentication.RequireClientCert && (r.TLS == nil || len(r.TLS.VerifiedChains) == 0) {
			a.reject("TLS_REQUIRED")
			http.Error(w, "内部双向认证不可用", 403)
			return
		}
		if a.link != nil && a.link.cfg.Authentication.RequireTLS && r.TLS == nil {
			a.reject("TLS_REQUIRED")
			http.Error(w, "需要加密连接", 403)
			return
		}
		reqLimit, respLimit := limits(r.URL.Path)
		if r.ContentLength > reqLimit {
			a.reject("MESSAGE_SIZE")
			http.Error(w, "请求超过接口容量", 413)
			return
		}
		if a.link != nil && (r.ContentLength > 256<<10 || purpose(r.URL.Path) == "snapshot" || r.ContentLength < 0 && reqLimit > 256<<10) {
			select {
			case a.link.runtime.heavy <- struct{}{}:
				defer func() { <-a.link.runtime.heavy }()
			default:
				a.reject("BUSY")
				http.Error(w, "节点繁忙", 429)
				return
			}
		}
		raw, err := readBounded(r.Body, reqLimit)
		if r.Body != nil {
			_ = r.Body.Close()
		}
		if err != nil {
			a.reject("MESSAGE_SIZE")
			http.Error(w, "内部请求过大或无法读取", 413)
			return
		}
		req, key, old, code := a.check(r, raw)
		if code != "" {
			a.reject(code)
			if key == nil || a.link == nil || code == "AUTH_FAILED" || code == "REPLAY_REJECTED" {
				http.Error(w, "内部连接认证失败", 401)
				return
			}
		}
		req.Body = verified(raw)
		buf := replyBuffers.Get().(*bytes.Buffer)
		buf.Reset()
		defer func() {
			if buf.Cap() <= 64<<10 {
				buf.Reset()
				replyBuffers.Put(buf)
			}
		}()
		capture := &signedWriter{dest: w, header: make(http.Header), body: buf, limit: int(respLimit)}
		if code != "" {
			status := 403
			if code == "AUTH_CAPACITY" {
				status = 429
			}
			JSON(capture, status, map[string]string{"error": "节点拒绝请求", "error_code": code})
		} else {
			a.counters.accepted.Add(1)
			if old {
				a.counters.previous.Add(1)
			}
			h(capture, req)
		}
		if capture.overflow {
			buf.Reset()
			capture = &signedWriter{dest: w, header: make(http.Header), body: buf, limit: 1024}
			http.Error(capture, "内部 API 响应超过接口容量", 500)
		}
		if capture.status == 0 {
			capture.status = 200
		}
		if buf.Len() > 0 && capture.header.Get("Content-Type") == "" {
			capture.header.Set("Content-Type", http.DetectContentType(buf.Bytes()))
		}
		if r.Method == "HEAD" || capture.status == 204 || capture.status == 304 {
			buf.Reset()
		}
		for k, v := range capture.header {
			w.Header()[k] = append([]string(nil), v...)
		}
		sig := responseSignature(key, r.Header.Get(SignatureHeader), capture.status, capture.header, buf.Bytes())
		w.Header().Set(SignatureHeader, sig)
		if a.link != nil && r.Header.Get(proofHeader) != "" {
			token := a.link.encode(req, old, r.TLS != nil && len(r.TLS.VerifiedChains) > 0)
			w.Header().Set(identityHeader, token)
			w.Header().Set(proofHeader, mac(key, "hmengine-dns/identity-response/2", req.Header.Get(proofHeader), sig, token))
		}
		w.WriteHeader(capture.status)
		_, _ = w.Write(buf.Bytes())
	}
}

type signedTransport struct {
	auth *Authenticator
	base http.RoundTripper
}

func NewTransport(password string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = &http.Transport{MaxIdleConns: 64, MaxIdleConnsPerHost: 8, MaxConnsPerHost: 32, IdleConnTimeout: time.Minute, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 30 * time.Second}
	}
	return &signedTransport{NewAuth(password, nil), base}
}
func (t *signedTransport) RoundTrip(req *http.Request) (out *http.Response, err error) {
	r := req.Clone(req.Context())
	a := t.auth
	l := a.link
	key := a.key
	var sample *exchangeSample
	var resp *http.Response
	base := t.base
	old := false
	if l != nil {
		class := purpose(req.URL.Path)
		expect, _ := req.Context().Value(expectedKey).(LinkIdentity)
		sample = l.trace(r, class, expect)
		defer func() { sample.record(resp, err) }()
		if l.cfg.Authentication.RequireTLS && req.URL.Scheme != "https" {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, &LinkError{"TLS_REQUIRED", "内部节点要求 HTTPS"}
		}
		base = l.pool(class, expect)
		var chosen string
		chosen, old = l.signingKey()
		key = []byte(chosen)
	}
	if err = sign(r, key); err != nil {
		return nil, err
	}
	if l != nil {
		token := l.encode(r, old, false)
		r.Header.Set(identityHeader, token)
		r.Header.Set(proofHeader, mac(key, "hmengine-dns/identity-request/2", r.Header.Get(SignatureHeader), token))
		sample.old = old
		sample.sent = int(r.ContentLength)
	}
	resp, err = base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	_, limit := limits(r.URL.Path)
	raw, e := readBounded(resp.Body, limit)
	_ = resp.Body.Close()
	if e != nil {
		return nil, e
	}
	if sample != nil {
		sample.received = len(raw)
	}
	sig := resp.Header.Get(SignatureHeader)
	if len(sig) != 64 || !equalSignature(sig, responseSignature(key, r.Header.Get(SignatureHeader), resp.StatusCode, resp.Header, raw)) {
		return nil, &LinkError{"RESPONSE_UNVERIFIED", "内部连接响应认证失败"}
	}
	if err = l.checkResponse(r, resp, key, sig, sample); err != nil {
		return nil, err
	}
	if sample != nil {
		sample.code = ClassifyResponse(raw, resp.StatusCode)
	}
	resp.Body = verified(raw)
	return resp, nil
}
func (t *signedTransport) CloseIdleConnections() {
	if l := t.auth.link; l != nil {
		l.CloseIdleConnections()
		return
	}
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
