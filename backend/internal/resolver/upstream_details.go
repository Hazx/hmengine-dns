// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/miekg/dns"
)

// 只记录这次请求使用的目标地址，不保存连接、请求或 DNS 报文。
type upstreamPeer struct {
	TCPRetry     bool  `json:"tcp_retry,omitempty"`
	TLSExpiresAt int64 `json:"tls_expires_at,omitempty"`
	networkTimes
	IP       string `json:"ip,omitempty"`
	Protocol string `json:"http_protocol,omitempty"`
}

// 分段时长只在手动诊断中输出，不进入运行统计历史。
type networkTimes struct {
	bootstrap, connect, handshake time.Duration
	reused                        bool
	stage                         string
}

func (peer *upstreamPeer) certificate(state tls.ConnectionState) {
	if len(state.VerifiedChains) > 0 && len(state.PeerCertificates) > 0 {
		peer.TLSExpiresAt = state.PeerCertificates[0].NotAfter.Unix()
	}
}

func doHRequest(client *http.Client, req *http.Request, peer *upstreamPeer) (*http.Response, error) {
	// 连接可能来自连接池，也可能在请求取消之后才拨号完成。回调不持有调用方的指针。
	var mu sync.Mutex
	var observed upstreamPeer
	var dialStart, bootstrapStart, tlsStart time.Time
	trace := &httptrace.ClientTrace{
		DNSStart: func(_ httptrace.DNSStartInfo) {
			mu.Lock()
			observed.stage = "bootstrap"
			bootstrapStart = time.Now()
			mu.Unlock()
		},
		DNSDone: func(_ httptrace.DNSDoneInfo) {
			mu.Lock()
			if !bootstrapStart.IsZero() {
				observed.bootstrap += time.Since(bootstrapStart)
				bootstrapStart = time.Time{}
			}
			mu.Unlock()
		},
		ConnectDone: func(_, _ string, _ error) {
			mu.Lock()
			if !dialStart.IsZero() {
				observed.connect += time.Since(dialStart)
				dialStart = time.Time{}
			}
			mu.Unlock()
		},
		TLSHandshakeStart: func() {
			mu.Lock()
			observed.stage = "tls"
			tlsStart = time.Now()
			mu.Unlock()
		},
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			mu.Lock()
			if !tlsStart.IsZero() {
				observed.handshake += time.Since(tlsStart)
				tlsStart = time.Time{}
			}
			if err == nil {
				observed.certificate(state)
			}
			mu.Unlock()
		},
		ConnectStart: func(_, addr string) {
			if target, err := netip.ParseAddrPort(addr); err == nil {
				mu.Lock()
				observed.stage = "connect"
				dialStart = time.Now()
				observed.IP = target.Addr().Unmap().String()
				mu.Unlock()
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			defer mu.Unlock()
			observed.stage = "read"
			observed.reused = info.Reused
			if addr, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				observed.IP = addr.IP.String()
			}
			if conn, ok := info.Conn.(*tls.Conn); ok {
				state := conn.ConnectionState()
				observed.certificate(state)
				switch state.NegotiatedProtocol {
				case "h2":
					observed.Protocol = "HTTP/2"
				case "http/1.1":
					observed.Protocol = "HTTP/1.1"
				}
			}
		},
	}
	resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	mu.Lock()
	if !bootstrapStart.IsZero() {
		observed.bootstrap += time.Since(bootstrapStart)
	}
	if !dialStart.IsZero() {
		observed.connect += time.Since(dialStart)
	}
	if !tlsStart.IsZero() {
		observed.handshake += time.Since(tlsStart)
	}
	*peer = observed
	mu.Unlock()
	if resp != nil {
		peer.Protocol = resp.Proto
		if resp.ProtoMajor == 2 {
			peer.Protocol = "HTTP/2"
		}
	}
	return resp, err
}

// protocolError 仅用于由程序构造的简短错误，不包含外部响应正文。
type protocolError string

func (e protocolError) Error() string { return string(e) }

type bootstrapError struct{ cause error }

func (e bootstrapError) Error() string { return "引导解析失败：" + e.cause.Error() }
func (e bootstrapError) Unwrap() error { return e.cause }

// 网络错误可能包含完整 URL、查询参数及报文片段，按类型提取诊断信息。
func failureReason(err error, timeout bool) (reason string, certificate bool) {
	var bootstrap bootstrapError
	var protocol protocolError
	var invalid x509.CertificateInvalidError
	var unknown x509.UnknownAuthorityError
	var mismatch x509.HostnameError
	var verification *tls.CertificateVerificationError
	var op *net.OpError
	var header tls.RecordHeaderError
	switch {
	case errors.As(err, &bootstrap):
		if timeout {
			return "引导 DNS 解析超时", false
		}
		return "引导 DNS 未能解析上游地址", false
	case errors.As(err, &mismatch):
		return "TLS 证书名称与上游不匹配", true
	case errors.As(err, &unknown):
		return "TLS 证书签发机构不受信任", true
	case errors.As(err, &invalid):
		if invalid.Reason == x509.Expired {
			if invalid.Cert != nil && time.Now().Before(invalid.Cert.NotBefore) {
				return "TLS 证书尚未生效", true
			}
			return "TLS 证书已过期", true
		}
		return "TLS 证书无效", true
	case errors.As(err, &verification):
		return "TLS 证书校验失败", true
	case errors.As(err, &protocol):
		return string(protocol), false
	case errors.As(err, &header):
		return "TLS 握手收到无效报文", false
	case errors.Is(err, syscall.ECONNREFUSED):
		return "上游拒绝连接", false
	case errors.Is(err, syscall.ECONNRESET):
		return "上游重置连接", false
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH):
		return "目标网络或主机不可达", false
	case timeout:
		return "上游请求超时", false
	case errors.Is(err, context.Canceled):
		return "上游请求已取消", false
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "上游提前关闭连接", false
	case errors.As(err, &op):
		return "上游网络连接或读写失败", false
	}
	if inner := errors.Unwrap(err); inner != nil {
		err = inner
	}
	switch {
	case strings.Contains(err.Error(), "malformed HTTP response"):
		return "HTTP 响应格式错误，请检查协议协商", false
	case strings.Contains(err.Error(), "http2:"):
		return "HTTP/2 会话或数据流异常", false
	case strings.Contains(err.Error(), "tls:"):
		return "TLS 握手或加密传输失败", false
	}
	return "上游请求或应答处理失败", false
}

var reasonLabels = [...]string{"引导解析失败", "连接超时", "读取或请求超时", "TLS 握手或证书错误", "HTTP 响应错误", "SERVFAIL", "REFUSED", "无效 DNS 响应", "网络连接或读写失败", "其他错误"}

// 使用固定分类，避免错误文字或响应内容无限扩张统计维度。
func failureCategory(err error, reason string, timeout bool, peer upstreamPeer) int {
	var op *net.OpError
	var proto protocolError
	switch {
	case strings.HasPrefix(reason, "引导") || peer.stage == "bootstrap":
		return 0
	case strings.HasPrefix(reason, "TLS") || peer.stage == "tls":
		return 3
	case timeout:
		if peer.stage == "connect" || errors.As(err, &op) && op.Op == "dial" {
			return 1
		}
		return 2
	case strings.Contains(reason, "HTTP") || strings.HasPrefix(reason, "DoH 响应类型"):
		return 4
	case reason == "上游返回 SERVFAIL":
		return 5
	case reason == "上游返回 REFUSED":
		return 6
	case errors.As(err, &proto) || errors.Is(err, dns.ErrId) || errors.Is(err, dns.ErrShortRead):
		return 7
	case errors.As(err, &op):
		return 8
	default:
		return 9
	}
}

const recentFailureLimit = 10

type upstreamFailure struct {
	upstreamPeer
	Time       int64  `json:"time"`
	Reason     string `json:"reason"`
	DurationUS int64  `json:"duration_us"`
}
type upstreamDetails struct {
	upstreamPeer
	TLSVerifiedAt  int64             `json:"tls_verified_at,omitempty"`
	LastAttempt    int64             `json:"last_attempt"`
	LastSuccess    int64             `json:"last_success"`
	LastTLSFailure int64             `json:"last_tls_failure"`
	TLSError       string            `json:"tls_error,omitempty"`
	Recent         []upstreamFailure `json:"recent_failures,omitempty"`
}

// 调用方已持有该上游计数器的锁。
func (d *upstreamDetails) observe(at int64, duration time.Duration, peer upstreamPeer, reason string, certificate bool) {
	if at >= d.LastAttempt {
		d.LastAttempt = at
		previous := d.TLSExpiresAt
		d.upstreamPeer = peer
		if peer.TLSExpiresAt > 0 {
			if !peer.reused {
				d.TLSVerifiedAt = at
			}
		} else {
			// 保留最近有效校验及其时间。
			d.TLSExpiresAt = previous
		}
	}
	if reason == "" {
		d.LastSuccess = max(d.LastSuccess, at)
		return
	}
	if certificate && at >= d.LastTLSFailure {
		d.TLSError = reason
		d.LastTLSFailure = at
	}
	if len(d.Recent) < recentFailureLimit {
		d.Recent = append(d.Recent, upstreamFailure{})
	}
	i := len(d.Recent) - 1
	if at < d.Recent[i].Time {
		return
	}
	for i > 0 && at >= d.Recent[i-1].Time {
		d.Recent[i] = d.Recent[i-1]
		i--
	}
	d.Recent[i] = upstreamFailure{upstreamPeer: peer, Time: at, Reason: reason, DurationUS: duration.Microseconds()}
}
func (d upstreamDetails) snapshot(since int64) upstreamDetails {
	if d.LastAttempt < since {
		return upstreamDetails{}
	}
	if d.TLSVerifiedAt > 0 && d.TLSVerifiedAt < since {
		d.TLSExpiresAt = 0
		d.TLSVerifiedAt = 0
	}
	if d.LastSuccess < since {
		d.LastSuccess = 0
	}
	if d.LastTLSFailure < since {
		d.LastTLSFailure = 0
		d.TLSError = ""
	}
	count := 0
	for _, failure := range d.Recent {
		if failure.Time >= since {
			count++
		}
	}
	d.Recent = append([]upstreamFailure(nil), d.Recent[:count]...)
	return d
}
