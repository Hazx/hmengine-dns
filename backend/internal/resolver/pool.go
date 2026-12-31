// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/miekg/dns"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

type PoolConfig struct {
	UDP  int           `yaml:"udp_sockets"`
	TCP  int           `yaml:"tcp_connections"`
	TLS  int           `yaml:"dot_connections"`
	HTTP int           `yaml:"doh_idle_connections"`
	Idle time.Duration `yaml:"idle_timeout"`
	Life time.Duration `yaml:"max_lifetime"`
}

func (e *Engine) Configure(cfg PoolConfig) error {
	for dest, def := range map[*int]int{&cfg.UDP: 8, &cfg.TCP: 16, &cfg.TLS: 16, &cfg.HTTP: 32} {
		if *dest == 0 {
			*dest = def
		}
		if *dest < 1 || *dest > 1024 {
			return errors.New("上游连接池数量须为 1 至 1024")
		}
	}
	if cfg.Idle == 0 {
		cfg.Idle = time.Minute
	}
	if cfg.Life == 0 {
		cfg.Life = 10 * time.Minute
	}
	if cfg.Idle < time.Second || cfg.Life < cfg.Idle || cfg.Life > 24*time.Hour {
		return errors.New("连接池空闲时间至少 1 秒，生命周期不得短于空闲时间或超过 24 小时")
	}
	e.pool.cfg = cfg
	if t, ok := e.HTTP.Transport.(*http.Transport); ok {
		t.MaxIdleConnsPerHost = cfg.HTTP
		t.MaxIdleConns = max(128, cfg.HTTP)
		t.IdleConnTimeout = cfg.Idle
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, ClientSessionCache: tls.NewLRUClientSessionCache(128)}
	}
	return nil
}

type upstreamKey struct {
	network, address, server string
	roots                    *x509.CertPool
}
type pooledSocket struct {
	net.Conn
	born, used time.Time
	expires    int64
}
type bucket struct {
	mu       sync.Mutex
	slots    chan struct{}
	idle     []*pooledSocket
	retired  bool
	sessions tls.ClientSessionCache
	timer    *time.Timer
}
type connectionPool struct {
	mu                                                 sync.Mutex
	cfg                                                PoolConfig
	bins                                               map[upstreamKey]*bucket
	dials, reused, waits, retries, httpCalls, httpHits atomic.Uint64
	active, idle                                       atomic.Int64
}

func (p *connectionPool) metrics() map[string]any {
	return map[string]any{"dials": p.dials.Load(), "reused": p.reused.Load(), "waiting_total": p.waits.Load(), "reconnected": p.retries.Load(), "active": p.active.Load(), "idle": p.idle.Load(), "doh_requests": p.httpCalls.Load(), "doh_reused": p.httpHits.Load()}
}
func (p *connectionPool) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, b := range p.bins {
		b.mu.Lock()
		b.retired = true
		if b.timer != nil {
			b.timer.Stop()
		}
		p.purge(b)
		b.mu.Unlock()
	}
	p.bins = nil
}
func (p *connectionPool) expired(c *pooledSocket) bool {
	return time.Since(c.born) >= p.cfg.Life || time.Since(c.used) >= p.cfg.Idle || c.expires > 0 && time.Now().Unix() >= c.expires
}
func (p *connectionPool) purge(b *bucket) {
	keep := b.idle[:0]
	for _, c := range b.idle {
		if b.retired || p.expired(c) {
			c.Close()
			p.idle.Add(-1)
		} else {
			keep = append(keep, c)
		}
	}
	clear(b.idle[len(keep):])
	b.idle = keep
}
func (p *connectionPool) bucket(key upstreamKey) *bucket {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bins == nil {
		p.bins = map[upstreamKey]*bucket{}
	}
	if b := p.bins[key]; b != nil {
		return b
	}
	size := p.cfg.UDP
	if key.network == "tcp" {
		size = p.cfg.TCP
	}
	if key.network == "tcp-tls" {
		size = p.cfg.TLS
	}
	b := &bucket{slots: make(chan struct{}, max(1, size))}
	if key.network == "tcp-tls" {
		b.sessions = tls.NewLRUClientSessionCache(4)
	}
	// 未纳入常驻池的临时端点在归还时立即关闭。
	if len(p.bins) >= 1024 {
		b.retired = true
	} else {
		p.bins[key] = b
	}
	return b
}
func (p *connectionPool) release(b *bucket, c *pooledSocket) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c.used = time.Now()
	if b.retired || p.expired(c) {
		c.Close()
		return
	}
	b.idle = append(b.idle, c)
	p.idle.Add(1)
	if b.timer == nil {
		var sweep func()
		sweep = func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			p.purge(b)
			if !b.retired && len(b.idle) > 0 {
				b.timer.Reset(min(p.cfg.Idle, 10*time.Second))
			} else {
				b.timer = nil
			}
		}
		b.timer = time.AfterFunc(min(p.cfg.Idle, 10*time.Second), sweep)
	}
}
func (e *Engine) Close() {
	e.pool.reset()
	if e.HTTP != nil {
		e.HTTP.CloseIdleConnections()
	}
	if i := e.index.Load(); i != nil && i.bootstrap != nil {
		i.bootstrap.http.CloseIdleConnections()
	}
}
func (e *Engine) exchangeDNS(ctx context.Context, c *dns.Client, q *dns.Msg, address string, peer *upstreamPeer) (*dns.Msg, error) {
	key := upstreamKey{network: c.Net, address: address}
	if c.TLSConfig != nil {
		key.server = c.TLSConfig.ServerName
		key.roots = c.TLSConfig.RootCAs
	}
	p := &e.pool
	b := p.bucket(key)
	select {
	case b.slots <- struct{}{}:
	default:
		p.waits.Add(1)
		select {
		case b.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.active.Add(1)
	defer func() { <-b.slots; p.active.Add(-1) }()
	b.mu.Lock()
	var socket *pooledSocket
	for len(b.idle) > 0 {
		n := len(b.idle) - 1
		s := b.idle[n]
		b.idle[n] = nil
		b.idle = b.idle[:n]
		p.idle.Add(-1)
		if p.expired(s) {
			s.Close()
			continue
		}
		socket = s
		break
	}
	b.mu.Unlock()
	for {
		reused := socket != nil
		if reused {
			p.reused.Add(1)
			peer.reused = true
		} else {
			start := time.Now()
			peer.stage = "connect"
			network := c.Net
			if network == "tcp-tls" {
				network = "tcp"
			}
			dial := net.Dialer{Timeout: c.Timeout}
			conn, err := dial.DialContext(ctx, network, address)
			peer.connect += time.Since(start)
			if err != nil {
				return nil, err
			}
			p.dials.Add(1)
			if c.Net == "tcp-tls" {
				start = time.Now()
				peer.stage = "tls"
				cfg := c.TLSConfig.Clone()
				cfg.ClientSessionCache = b.sessions
				secure := tls.Client(conn, cfg)
				err = secure.HandshakeContext(ctx)
				peer.handshake += time.Since(start)
				if err != nil {
					conn.Close()
					return nil, err
				}
				conn = secure
			}
			socket = &pooledSocket{Conn: conn, born: time.Now()}
		}
		if secure, ok := socket.Conn.(*tls.Conn); ok {
			peer.certificate(secure.ConnectionState())
			socket.expires = peer.TLSExpiresAt
		}
		peer.stage = "read"
		wire := *q
		wire.Id = dns.Id()
		conn := socket.Conn
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		m, _, err := c.ExchangeWithConnContext(ctx, &wire, &dns.Conn{Conn: conn, UDPSize: c.UDPSize})
		if !stop() || ctx.Err() != nil {
			conn.Close()
			return nil, ctx.Err()
		}
		if err != nil {
			conn.Close()
			if reused && c.Net != "udp" {
				socket = nil
				p.retries.Add(1)
				continue
			}
			return nil, err
		}
		if err = validateReply(m, &wire); err != nil {
			conn.Close()
			return nil, err
		}
		m.Id = q.Id
		p.release(b, socket)
		return m, nil
	}
}
