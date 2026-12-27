// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

type routingAttempt struct {
	upstreamPeer
	Address     string `json:"address"`
	Tier        string `json:"tier"`
	BootstrapUS int64  `json:"bootstrap_us"`
	ConnectUS   int64  `json:"connect_us"`
	TLSUS       int64  `json:"tls_us"`
	DNSUS       int64  `json:"dns_us"`
	Reused      bool   `json:"reused"`
	DurationUS  int64  `json:"duration_us"`
	Reason      string `json:"reason"`
	Rcode       string `json:"rcode"`
}
type testReport struct {
	OK         bool             `json:"ok"`
	Rcode      string           `json:"rcode"`
	DurationUS int64            `json:"duration_us"`
	Attempts   []routingAttempt `json:"attempts"`
}

// Successful 供管理 API 记录测试结论；目标失败仍需返回诊断轨迹。
func (r *testReport) Successful() bool { return r.OK }

type forwardingLog struct {
	attempts uint64
	fallback bool
	probe    *testReport
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}

// 常规流量只计数，不保留逐次查询、原始错误、响应或域名。
func (log *forwardingLog) record(address string, fallback bool, r *dns.Msg, err error, d time.Duration, peer upstreamPeer) {
	log.attempts++
	log.fallback = log.fallback || fallback
	if log.probe == nil {
		return
	}
	a := routingAttempt{
		upstreamPeer: peer, Address: address, Tier: "primary", Reused: peer.reused,
		DurationUS: d.Microseconds(), ConnectUS: peer.connect.Microseconds(),
		BootstrapUS: peer.bootstrap.Microseconds(), TLSUS: peer.handshake.Microseconds(),
		DNSUS: max(0, (d - peer.bootstrap - peer.connect - peer.handshake).Microseconds()),
	}
	if fallback {
		a.Tier = "fallback"
	}
	if r != nil {
		a.Rcode = dns.RcodeToString[r.Rcode]
	}
	if err != nil {
		a.Reason, _ = failureReason(err, isTimeout(err))
	}
	log.probe.Attempts = append(log.probe.Attempts, a)
}

// 使用独立的轮询游标、统计、引导缓存、HTTP 连接池及合并队列。
// 共享只读解析索引，诊断既不会占用正常并发额度，也不会复用进行中的业务查询。
func (e *Engine) probe(i *Index) *Engine {
	p := New()
	p.Timeout = e.Timeout
	client := *e.HTTP
	client.CheckRedirect = p.HTTP.CheckRedirect
	if t, ok := e.HTTP.Transport.(*http.Transport); ok {
		transport := t.Clone()
		transport.Proxy = nil
		client.Transport = transport
	}
	p.HTTP = &client
	idx := *i
	p.buildRouting(&idx, nil)
	for name, g := range idx.upstreams {
		active := i.upstreams[name]
		g.primary.Store(active.primary.Load())
		g.fallback.Store(active.fallback.Load())
	}
	idx.bootstrap.next.Store(i.bootstrap.next.Load())
	p.index.Store(&idx)
	return p
}
func (p *Engine) closeProbe() {
	p.HTTP.CloseIdleConnections()
	p.index.Load().bootstrap.http.CloseIdleConnections()
}

func (e *Engine) DiagnoseDetailed(ctx context.Context, q *dns.Msg, source netip.Addr) (*dns.Msg, string, string, *model.BlockRule, error) {
	i := e.index.Load()
	if i == nil {
		return Failure(q, dns.RcodeServerFailure), "", "", nil, errors.New("解析数据未加载")
	}
	p := e.probe(i)
	defer p.closeProbe()
	return p.ResolveDetailed(ctx, q, source)
}

func (e *Engine) RoutingTest(ctx context.Context, group, tier, address, name, qtype string) (any, error) {
	q, err := routingQuestion(name, qtype)
	if err != nil {
		return nil, err
	}
	i := e.index.Load()
	if i == nil {
		return nil, errors.New("解析数据未加载")
	}
	key := endpoint{group, tier, address}
	switch tier {
	case "group":
		if address != "" || i.upstreams[group] == nil {
			return nil, errors.New("请选择已启用的上游组")
		}
	case "primary", "fallback", "bootstrap":
		if i.counters[key] == nil || i.disabled[key] {
			return nil, errors.New("请选择已启用的上游地址")
		}
		if tier == "bootstrap" {
			host := strings.TrimSuffix(q.Question[0].Name, ".")
			if i.bootstrap.hosts[host] == nil && i.bootstrap.hosts[host+"."] == nil || q.Question[0].Qtype != dns.TypeA && q.Question[0].Qtype != dns.TypeAAAA {
				return nil, errors.New("引导 DNS 仅能测试已启用的加密上游域名 A 或 AAAA 记录")
			}
		}
	default:
		return nil, errors.New("请选择有效的测试层级")
	}
	p := e.probe(i)
	defer p.closeProbe()
	idx := p.index.Load()
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	out := &testReport{Attempts: []routingAttempt{}}
	log := forwardingLog{probe: out}
	start := time.Now()
	var r *dns.Msg
	if tier == "group" {
		r, err = p.queryGroupLogged(ctx, idx.upstreams[group], q, &log)
	} else {
		timeout := bootstrapTimeout
		if tier != "bootstrap" {
			config := idx.upstreams[group].config
			phase, primary, backup, _ := config.Timeouts()
			timeout = primary
			if tier == "fallback" {
				timeout = backup
			} else if len(config.FallbackServers) > 0 {
				timeout = min(phase, primary, p.Timeout-p.Timeout/3)
			} else if config.ServerTimeout == "" {
				timeout = p.Timeout
			}
		}
		attempt, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		var peer upstreamPeer
		r, err = p.exchange(attempt, address, q, idx.bootstrap, &peer)
		err = checkResponse(r, err)
		log.record(address, tier == "fallback", r, err, time.Since(start), peer)
		out.Attempts[0].Tier = tier
	}
	out.DurationUS = time.Since(start).Microseconds()
	out.OK = err == nil
	if r != nil {
		out.Rcode = dns.RcodeToString[r.Rcode]
	} else if n := len(out.Attempts); n > 0 {
		out.Rcode = out.Attempts[n-1].Rcode
	}
	return out, nil
}

func checkResponse(r *dns.Msg, err error) error {
	if err == nil && (r.Rcode == dns.RcodeServerFailure || r.Rcode == dns.RcodeRefused) {
		return protocolError("上游返回 " + dns.RcodeToString[r.Rcode])
	}
	return err
}

// 分开建立连接和 TLS 握手，遵循同一单次请求上下文及原有证书链校验。
func exchangeDNS(ctx context.Context, c *dns.Client, q *dns.Msg, address string, peer *upstreamPeer) (*dns.Msg, error) {
	start := time.Now()
	peer.stage = "connect"
	network := c.Net
	if network == "tcp-tls" {
		network = "tcp"
	}
	d := net.Dialer{Timeout: c.Timeout}
	conn, err := d.DialContext(ctx, network, address)
	peer.connect += time.Since(start)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if c.Net == "tcp-tls" {
		start = time.Now()
		peer.stage = "tls"
		secure := tls.Client(conn, c.TLSConfig)
		err = secure.HandshakeContext(ctx)
		peer.handshake += time.Since(start)
		if err != nil {
			return nil, err
		}
		peer.certificate(secure.ConnectionState())
		conn = secure
	}
	peer.stage = "read"
	r, _, err := c.ExchangeWithConnContext(ctx, q, &dns.Conn{Conn: conn, UDPSize: c.UDPSize})
	return r, err
}
