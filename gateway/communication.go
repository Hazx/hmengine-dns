// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"hmengine-dns/gateway/internal/platform"
)

type peerMeter struct {
	attempts, success, failed, servfail, timeout, retried, recovered, discarded, background, canceled atomic.Uint64
}

func (m *peerMeter) snapshot() map[string]uint64 {
	return map[string]uint64{
		"attempts": m.attempts.Load(), "success": m.success.Load(), "failed": m.failed.Load(),
		"servfail": m.servfail.Load(), "timeout": m.timeout.Load(), "retried": m.retried.Load(),
		"recovered": m.recovered.Load(), "discarded": m.discarded.Load(), "background": m.background.Load(),
		"canceled": m.canceled.Load(),
	}
}
func (m *peerMeter) observe(err error, background bool) {
	m.attempts.Add(1)
	if background {
		m.background.Add(1)
	}
	if err == nil {
		m.success.Add(1)
		return
	}
	if errors.Is(err, context.Canceled) {
		m.canceled.Add(1)
		return
	}
	m.failed.Add(1)
	if errors.Is(err, context.DeadlineExceeded) {
		m.timeout.Add(1)
	}
	if errors.Is(err, errBackendServfail) {
		m.servfail.Add(1)
	}
	if code := platform.ErrorCode(err); errors.Is(err, errPeerChanged) || code == "IDENTITY_MISMATCH" || code == "CLUSTER_MISMATCH" {
		m.discarded.Add(1)
	}
}

var errPeerChanged = errors.New("后端应答的身份、协议或发布版本已变化")

// 只比较规范化地址，保留原始 URL 供主机签名与证书名称验证。别名指到同一实例仍需心跳复核。
func backendAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("无效的后端地址")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return "", errors.New("后端主机名为空")
	}
	if ip, e := netip.ParseAddr(u.Hostname()); e == nil {
		host = ip.Unmap().String()
	}
	port := u.Port()
	switch {
	case port != "":
		n, e := strconv.ParseUint(port, 10, 16)
		if e != nil || n == 0 {
			return "", errors.New("无效的后端端口")
		}
		port = strconv.FormatUint(n, 10)
	case u.Scheme == "https":
		port = "443"
	default:
		port = "80"
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port), nil
}
