// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type linkStats struct {
	entries sync.Map
	size    atomic.Int64
}
type linkMetric struct {
	mu                                     sync.Mutex
	host, purpose, target                  string
	calls, success, sent, received, reused uint64
	active, open                           atomic.Int64
	protocol                               int
	peer                                   LinkIdentity
	encrypted, mutual, previous, verified  bool
	lastErr                                string
	lastSuccess, lastFailure, certExpires  int64
	offset, uncertainty, handshake, queue  float64
	samples                                [256]int64
	failed                                 map[string]int64
}

func hostKey(addr string) string {
	if h, p, e := net.SplitHostPort(addr); e == nil && (p == "443" || p == "80") {
		return strings.Trim(h, "[]")
	}
	return addr
}
func (s *linkStats) get(host, class string) *linkMetric {
	key := class + "|" + host
	if m, ok := s.entries.Load(key); ok {
		return m.(*linkMetric)
	}
	if s.size.Load() >= 1024 {
		key = "other"
		host = "other"
		class = "other"
	}
	v := &linkMetric{host: host, purpose: class, target: host, failed: map[string]int64{}}
	p, exists := s.entries.LoadOrStore(key, v)
	if !exists {
		s.size.Add(1)
	}
	return p.(*linkMetric)
}
func (s *linkStats) list() []map[string]any {
	out := []map[string]any{}
	s.entries.Range(func(_, v any) bool {
		m := v.(*linkMetric)
		m.mu.Lock()
		samples := slices.Clone(m.samples[:min(uint64(len(m.samples)), m.calls)])
		row := map[string]any{
			"host":              m.host,
			"target":            m.target,
			"purpose":           m.purpose,
			"protocol_version":  m.protocol,
			"component":         m.peer.Component,
			"name":              m.peer.Name,
			"cluster_id":        m.peer.Cluster,
			"instance_id":       m.peer.Instance,
			"boot_id":           m.peer.Boot,
			"tls":               m.encrypted,
			"mutual_tls":        m.mutual,
			"cert_expires":      m.certExpires,
			"requests":          m.calls,
			"success":           m.success,
			"failed":            m.calls - m.success,
			"sent_bytes":        m.sent,
			"received_bytes":    m.received,
			"reused":            m.reused,
			"active":            m.active.Load(),
			"connections":       m.open.Load(),
			"idle":              max(0, m.open.Load()-m.active.Load()),
			"old_key":           m.previous,
			"queue_ms":          m.queue,
			"handshake_ms":      m.handshake,
			"identity_verified": m.verified,
			"last_success":      m.lastSuccess,
			"last_failure":      m.lastFailure,
			"last_error":        m.lastErr,
			"failures":          maps.Clone(m.failed),
		}
		if m.protocol >= 2 && m.uncertainty > 0 {
			row["time_offset_ms"] = m.offset
			row["time_uncertainty_ms"] = m.uncertainty
		}
		m.mu.Unlock()
		slices.Sort(samples)
		if len(samples) > 0 {
			for key, p := range map[string]int{"p50_ms": 50, "p95_ms": 95, "p99_ms": 99} {
				row[key] = float64(samples[(len(samples)*p+99)/100-1]) / 1e3
			}
		}
		out = append(out, row)
		return true
	})
	slices.SortFunc(out, func(a, b map[string]any) int {
		return strings.Compare(a["host"].(string)+"/"+a["purpose"].(string), b["host"].(string)+"/"+b["purpose"].(string))
	})
	return out
}

type countConn struct {
	net.Conn
	once sync.Once
	m    *linkMetric
}

func (c *countConn) Close() error { c.once.Do(func() { c.m.open.Add(-1) }); return c.Conn.Close() }
func (l *Links) dial(class string, timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		m := l.runtime.stats.get(hostKey(addr), class)
		m.open.Add(1)
		return &countConn{Conn: conn, m: m}, nil
	}
}

type exchangeSample struct {
	m                              *linkMetric
	begin                          time.Time
	got, handshakeStart, handshake atomic.Int64
	reused                         atomic.Bool
	sent, received                 int
	peer                           LinkIdentity
	target                         string
	code                           string
	stamp                          int64
	old, mutual, verified          bool
}

func (l *Links) trace(req *http.Request, class string, expected LinkIdentity) *exchangeSample {
	m := l.runtime.stats.get(hostKey(req.URL.Host), class)
	m.active.Add(1)
	v := &exchangeSample{m: m, begin: time.Now(), target: expected.Name}
	trace := &httptrace.ClientTrace{
		GotConn: func(i httptrace.GotConnInfo) {
			v.got.Store(time.Since(v.begin).Microseconds())
			v.reused.Store(i.Reused)
		},
		TLSHandshakeStart: func() { v.handshakeStart.Store(time.Since(v.begin).Nanoseconds()) },
		TLSHandshakeDone: func(_ tls.ConnectionState, _ error) {
			v.handshake.Store(max(0, time.Since(v.begin).Nanoseconds()-v.handshakeStart.Load()))
		},
	}
	*req = *req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	return v
}
func (v *exchangeSample) record(resp *http.Response, err error) {
	m := v.m
	m.active.Add(-1)
	now := time.Now()
	d := now.Sub(v.begin)
	m.mu.Lock()
	defer m.mu.Unlock()
	if v.target != "" {
		m.target = v.target
	}
	m.samples[m.calls%uint64(len(m.samples))] = d.Microseconds()
	m.calls++
	m.sent += uint64(v.sent)
	m.received += uint64(v.received)
	if v.reused.Load() {
		m.reused++
	}
	m.queue = float64(v.got.Load()) / 1e3
	if v.handshake.Load() != 0 {
		m.handshake = float64(v.handshake.Load()) / 1e6
	}
	if v.stamp > 0 {
		m.peer = v.peer
		m.protocol = 2
		if v.target == "" && v.peer.Name != "" {
			m.target = v.peer.Name
		}
		m.offset = float64(v.stamp - v.begin.Add(d/2).UnixMilli())
		m.uncertainty = float64(d)/2e6 + 1
	} else if resp != nil && err == nil {
		m.protocol = 1
		m.peer = LinkIdentity{}
		m.offset = 0
		m.uncertainty = 0
	}
	m.verified = v.verified
	m.previous = v.old
	if resp != nil {
		m.encrypted = resp.TLS != nil
		m.mutual = v.mutual
		m.certExpires = 0
		if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
			m.certExpires = resp.TLS.PeerCertificates[0].NotAfter.Unix()
		}
	}
	if err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		m.success++
		m.lastSuccess = now.Unix()
		return
	}
	code := ErrorCode(err)
	if code == "" {
		code = v.code
	}
	if code == "TRANSPORT_ERROR" {
		var tlsErr *tls.CertificateVerificationError
		var unknown x509.UnknownAuthorityError
		var op *net.OpError
		switch {
		case errors.As(err, &tlsErr), errors.As(err, &unknown):
			code = "TLS_VERIFY"
		case errors.As(err, &op):
			code = "NETWORK_ERROR"
		}
	}
	if code == "" && resp != nil {
		code = "HTTP_" + strconv.Itoa(resp.StatusCode)
	}
	if code == "" {
		code = "TRANSPORT_ERROR"
	}
	m.failed[code]++
	m.lastFailure = now.Unix()
	m.lastErr = code
}
