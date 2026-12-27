// Copyright (c) 2026 Hazx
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
	"net/http"
	"strconv"
	"strings"
	"sync"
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

type replayEntry struct {
	nonce   [32]byte
	expires time.Time
}
type replayShard struct {
	sync.Mutex
	seen  map[[32]byte]struct{}
	queue []replayEntry
	head  int
}

// Authenticator 的 nonce 表分片、有界；同一 Handler 实例在所有路由间共享。
type Authenticator struct {
	key     []byte
	allowed []string
	replay  [64]replayShard
}

func NewAuth(password string, allowed []string) *Authenticator {
	return &Authenticator{key: []byte(password), allowed: allowed}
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

// SignRequest 用于内部客户端；密码本身不进入 HTTP 头或正文。
func (a *Authenticator) SignRequest(r *http.Request) error {
	if err := ValidatePassword(string(a.key)); err != nil {
		return err
	}
	raw, err := readBounded(r.Body, requestLimit)
	if r.Body != nil {
		_ = r.Body.Close()
	}
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	var nonce [32]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return errors.New("内部认证随机数生成失败")
	}
	r.Header.Del("Authorization")
	r.Header.Set(TimeHeader, strconv.FormatInt(time.Now().Unix(), 10))
	r.Header.Set(NonceHeader, hex.EncodeToString(nonce[:]))
	r.Header.Set(SignatureHeader, requestSignature(a.key, r, raw))
	return nil
}
func (a *Authenticator) verify(r *http.Request, raw []byte) bool {
	stamp, err := strconv.ParseInt(r.Header.Get(TimeHeader), 10, 64)
	now := time.Now()
	if err != nil || stamp < now.Add(-authWindow).Unix() || stamp > now.Add(authWindow).Unix() {
		return false
	}
	nonce, err := hex.DecodeString(r.Header.Get(NonceHeader))
	if err != nil || len(nonce) != 32 || !equalSignature(r.Header.Get(SignatureHeader), requestSignature(a.key, r, raw)) {
		return false
	}
	var id [32]byte
	copy(id[:], nonce)
	s := &a.replay[id[0]%64]
	s.Lock()
	defer s.Unlock()
	if s.seen == nil {
		s.seen = make(map[[32]byte]struct{})
	}
	for s.head < len(s.queue) && !now.Before(s.queue[s.head].expires) {
		delete(s.seen, s.queue[s.head].nonce)
		s.head++
	}
	if _, exists := s.seen[id]; exists || len(s.seen) >= replayCapacity {
		return false
	}
	if s.head > 0 && (s.head >= len(s.queue)/2 || len(s.queue) >= 2*replayCapacity) {
		copy(s.queue, s.queue[s.head:])
		s.queue = s.queue[:len(s.queue)-s.head]
		s.head = 0
	}
	s.seen[id] = struct{}{}
	// 未来时间戳允许 30 秒偏差，保留 61 秒覆盖其完整有效期。
	s.queue = append(s.queue, replayEntry{id, now.Add(2*authWindow + time.Second)})
	return true
}

type signedWriter struct {
	header   http.Header
	body     bytes.Buffer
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
	if w.overflow || len(p) > responseLimit-w.body.Len() {
		w.overflow = true
		return 0, errors.New("内部 API 响应超过容量限制")
	}
	return w.body.Write(p)
}

func (a *Authenticator) Wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !model.Allowed(a.allowed, IP(r.RemoteAddr)) {
			http.Error(w, "来源不允许", 403)
			return
		}
		if ValidatePassword(string(a.key)) != nil {
			http.Error(w, "内部认证不可用", 503)
			return
		}
		raw, err := readBounded(r.Body, requestLimit)
		if r.Body != nil {
			_ = r.Body.Close()
		}
		if err != nil {
			http.Error(w, "内部 API 请求超过容量限制或无法读取", 413)
			return
		}
		if !a.verify(r, raw) {
			http.Error(w, "内部连接认证失败", 401)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		capture := &signedWriter{header: make(http.Header)}
		h(capture, r)
		if capture.overflow {
			capture = &signedWriter{header: make(http.Header)}
			http.Error(capture, "内部 API 响应超过容量限制", 500)
		}
		if capture.status == 0 {
			capture.status = http.StatusOK
		}
		if capture.body.Len() > 0 && capture.header.Get("Content-Type") == "" {
			capture.header.Set("Content-Type", http.DetectContentType(capture.body.Bytes()))
		}
		if r.Method == http.MethodHead || capture.status == http.StatusNoContent || capture.status == http.StatusNotModified {
			capture.body.Reset()
		}
		for k, v := range capture.header {
			w.Header()[k] = append([]string(nil), v...)
		}
		w.Header().Set(SignatureHeader, responseSignature(a.key, r.Header.Get(SignatureHeader), capture.status, capture.header, capture.body.Bytes()))
		w.WriteHeader(capture.status)
		_, _ = w.Write(capture.body.Bytes())
	}
}

type signedTransport struct {
	auth *Authenticator
	base http.RoundTripper
}

func NewTransport(password string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &signedTransport{NewAuth(password, nil), base}
}
func (t *signedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if err := t.auth.SignRequest(r); err != nil {
		return nil, err
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	raw, err := readBounded(resp.Body, responseLimit)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if !equalSignature(resp.Header.Get(SignatureHeader), responseSignature(t.auth.key, r.Header.Get(SignatureHeader), resp.StatusCode, resp.Header, raw)) {
		return nil, errors.New("内部连接响应认证失败")
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return resp, nil
}

func (t *signedTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
