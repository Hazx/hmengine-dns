// Copyright (c) 2026 Hazx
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
)

// 只记录这次请求使用的目标地址，不保存连接、请求或 DNS 报文。
type upstreamPeer struct {
	IP       string `json:"ip,omitempty"`
	Protocol string `json:"http_protocol,omitempty"`
}

func doHRequest(client *http.Client, req *http.Request, peer *upstreamPeer) (*http.Response, error) {
	// 连接可能来自连接池，也可能在请求取消之后才拨号完成。回调不持有调用方的指针。
	var mu sync.Mutex
	var observed upstreamPeer
	trace := &httptrace.ClientTrace{
		ConnectStart: func(_, addr string) {
			if target, err := netip.ParseAddrPort(addr); err == nil {
				mu.Lock()
				observed.IP = target.Addr().Unmap().String()
				mu.Unlock()
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			defer mu.Unlock()
			if addr, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				observed.IP = addr.IP.String()
			}
			if conn, ok := info.Conn.(*tls.Conn); ok {
				switch conn.ConnectionState().NegotiatedProtocol {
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

const recentFailureLimit = 10

type upstreamFailure struct {
	upstreamPeer
	Time       int64  `json:"time"`
	Reason     string `json:"reason"`
	DurationUS int64  `json:"duration_us"`
}
type upstreamDetails struct {
	upstreamPeer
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
		d.upstreamPeer = peer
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
