// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"
)

const (
	bootstrapTimeout = 350 * time.Millisecond
	bootstrapStale   = 5 * time.Minute
)

type bootstrapAnswer struct {
	ips                      []netip.Addr
	expires                  time.Time
	retry                    time.Time
	server                   string
	lastSuccess, lastFailure int64
	reason                   string
}
type bootstrapHost struct {
	cursor     atomic.Uint64
	answer     atomic.Pointer[bootstrapAnswer]
	refreshing atomic.Bool
}
type bootstrapResolver struct {
	servers []string
	stats   []*upstreamCounter
	hosts   map[string]*bootstrapHost
	next    atomic.Uint64
	flights singleflight.Group
	http    *http.Client
	roots   *x509.CertPool
}

func (e *Engine) newBootstrap(idx, old *Index) *bootstrapResolver {
	b := &bootstrapResolver{servers: idx.State.EffectiveBootstrap(), hosts: map[string]*bootstrapHost{}}
	for _, raw := range b.servers {
		b.stats = append(b.stats, idx.counter(old, "", "bootstrap", raw))
	}
	for _, configured := range idx.State.Groups {
		group := configured.Active()
		for _, tier := range [][]string{group.Servers, group.FallbackServers} {
			for _, raw := range tier {
				u, err := url.Parse(raw)
				if err != nil || (u.Scheme != "https" && u.Scheme != "tls") {
					continue
				}
				host := strings.ToLower(u.Hostname())
				if _, err := netip.ParseAddr(host); err != nil {
					b.hosts[host] = &bootstrapHost{}
				}
			}
		}
	}
	if old != nil && slices.Equal(old.bootstrap.servers, b.servers) {
		same := len(old.bootstrap.hosts) == len(b.hosts)
		for host := range b.hosts {
			same = same && old.bootstrap.hosts[host] != nil
		}
		if same {
			return old.bootstrap
		}
	}
	// 仅替换拨号地址，HTTP Host、TLS SNI 与证书校验仍使用原始域名。
	base, ok := e.HTTP.Transport.(*http.Transport)
	if !ok {
		base = http.DefaultTransport.(*http.Transport)
	}
	transport := base.Clone()
	transport.Proxy = nil
	transport.DialTLSContext = nil
	transport.DialTLS = nil
	transport.DialContext = b.dial
	// Clone 可继承 TLS 的 h2 声明。自定义拨号后也必须注册相应的 HTTP/2 处理器。
	transport.ForceAttemptHTTP2 = true
	if transport.TLSClientConfig != nil {
		b.roots = transport.TLSClientConfig.RootCAs
	}
	b.http = &http.Client{Transport: transport, Timeout: e.HTTP.Timeout, CheckRedirect: e.HTTP.CheckRedirect}
	return b
}

func (b *bootstrapResolver) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	trace := httptrace.ContextClientTrace(ctx)
	if trace != nil && trace.DNSStart != nil {
		trace.DNSStart(httptrace.DNSStartInfo{Host: host})
	}
	ips, err := b.lookup(ctx, host)
	if trace != nil && trace.DNSDone != nil {
		trace.DNSDone(httptrace.DNSDoneInfo{Err: err})
	}
	if err != nil {
		return nil, bootstrapError{err}
	}
	dialer := net.Dialer{Timeout: time.Second}
	for j, ip := range ips {
		var conn net.Conn
		attempt, cancel := addressBudget(ctx, len(ips)-j)
		conn, err = dialer.DialContext(attempt, network, net.JoinHostPort(ip.String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, err
}

func addressBudget(ctx context.Context, n int) (context.Context, context.CancelFunc) {
	if d, ok := ctx.Deadline(); ok && n > 1 {
		return context.WithTimeout(ctx, time.Until(d)/time.Duration(n))
	}
	return context.WithCancel(ctx)
}
func (b *bootstrapResolver) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := b.lookupRaw(ctx, host)
	if h := b.hosts[strings.ToLower(host)]; h != nil && len(ips) > 1 {
		off := int((h.cursor.Add(1) - 1) % uint64(len(ips)))
		ips = append(slices.Clone(ips[off:]), ips[:off]...)
	}
	return ips, err
}
func (b *bootstrapResolver) lookupRaw(ctx context.Context, host string) ([]netip.Addr, error) {
	return b.lookupMode(ctx, host, false)
}

func (b *bootstrapResolver) lookupMode(ctx context.Context, host string, force bool) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	host = strings.ToLower(host)
	target := b.hosts[host]
	if target == nil {
		return nil, errors.New("未配置的加密上游域名")
	}
	cached := target.answer.Load()
	now := time.Now()
	if !force && cached != nil && now.Before(cached.expires) {
		return cached.ips, nil
	}
	if !force && cached != nil && now.Before(cached.retry) {
		if len(cached.ips) > 0 && now.Before(cached.expires.Add(bootstrapStale)) {
			return cached.ips, nil
		}
		return nil, errors.New("引导 DNS 暂时不可用")
	}
	// 同一主机并发请求共享一次查询，调用方各自遵守原有的超时。
	done := b.flights.DoChan(host, func() (any, error) {
		if current := target.answer.Load(); !force && current != nil && time.Now().Before(current.expires) {
			return current.ips, nil
		}
		work, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		resolver := b
		if force {
			// 手动刷新共享最终地址，单独执行轮询，避免污染真实请求及告警。
			resolver = &bootstrapResolver{servers: b.servers}
			resolver.next.Store(b.next.Load())
		}
		ips, ttl, server, err := resolver.resolve(work, host)
		now := time.Now()
		previous := target.answer.Load()
		if err == nil {
			fresh := &bootstrapAnswer{ips: ips, expires: now.Add(ttl), lastSuccess: now.Unix(), server: server}
			if previous != nil {
				fresh.lastFailure = previous.lastFailure
				fresh.reason = previous.reason
			}
			target.answer.Store(fresh)
			if previous != nil && !slices.Equal(previous.ips, ips) {
				b.http.CloseIdleConnections()
			}
			return ips, nil
		}
		reason, _ := failureReason(err, isTimeout(err))
		failed := &bootstrapAnswer{retry: now.Add(5 * time.Second), reason: reason, lastFailure: now.Unix()}
		if previous != nil {
			failed.lastSuccess = previous.lastSuccess
			failed.server = previous.server
		}
		if previous != nil && len(previous.ips) > 0 && now.Before(previous.expires.Add(bootstrapStale)) {
			failed.ips, failed.expires = previous.ips, previous.expires
		}
		target.answer.Store(failed)
		if len(failed.ips) > 0 {
			return failed.ips, nil
		}
		return nil, err
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		if force && result.Err == nil {
			if a := target.answer.Load(); a != nil && !a.retry.IsZero() {
				return nil, errors.New("引导 DNS 刷新失败，保留可用的旧地址")
			}
		}
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.([]netip.Addr), nil
	}
}

// 只刷新已经使用过的加密上游，未配置的域名不进入缓存。
func (e *Engine) RefreshBootstrap(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			b := e.index.Load().bootstrap
			for name, h := range b.hosts {
				a := h.answer.Load()
				if a == nil || now.Before(a.expires) || now.Before(a.retry) || !h.refreshing.CompareAndSwap(false, true) {
					continue
				}
				select {
				case slots <- struct{}{}:
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer func() { <-slots; h.refreshing.Store(false) }()
						_, _ = b.lookup(ctx, name)
					}()
				default:
					h.refreshing.Store(false)
				}
			}
		}
	}
}

type addressResult struct {
	ips []netip.Addr
	ttl uint32
	err error
}

func (b *bootstrapResolver) resolve(ctx context.Context, host string) ([]netip.Addr, time.Duration, string, error) {
	if len(b.servers) == 0 {
		return nil, 0, "", errors.New("缺少引导 DNS")
	}
	start := int((b.next.Add(1) - 1) % uint64(len(b.servers)))
	var last error
	for offset := range b.servers {
		if ctx.Err() != nil {
			return nil, 0, "", ctx.Err()
		}
		i := (start + offset) % len(b.servers)
		both := make(chan addressResult, 2)
		for _, typ := range []uint16{dns.TypeA, dns.TypeAAAA} {
			go func() { both <- b.addresses(ctx, i, host, typ) }()
		}
		var ips []netip.Addr
		ttl := uint32(86400)
		for range 2 {
			answer := <-both
			if answer.err != nil {
				last = answer.err
				continue
			}
			if len(answer.ips) > 0 {
				ttl = min(ttl, answer.ttl)
				ips = append(ips, answer.ips...)
			}
		}
		if len(ips) > 0 {
			slices.SortStableFunc(ips, func(a, b netip.Addr) int { return a.BitLen() - b.BitLen() })
			return ips, time.Duration(ttl) * time.Second, b.servers[i], nil
		}
	}
	if last == nil {
		last = protocolError("引导 DNS 没有返回可用地址")
	}
	return nil, 0, "", last
}

// 只接受问题名称和其 CNAME 链上的地址，TTL 取整条链的最小值。
func (b *bootstrapResolver) addresses(ctx context.Context, index int, host string, typ uint16) addressResult {
	u, err := url.Parse(b.servers[index])
	if err != nil {
		return addressResult{err: err}
	}
	if _, err = netip.ParseAddrPort(u.Host); err != nil {
		return addressResult{err: err}
	}
	name := dns.Fqdn(host)
	ttl := uint32(86400)
	seen := map[string]bool{}
	for len(seen) < 12 {
		q := new(dns.Msg).SetQuestion(name, typ)
		reply, err := b.query(ctx, index, u.Scheme, u.Host, q)
		if err != nil {
			return addressResult{err: err}
		}
		for len(seen) < 12 {
			if seen[name] {
				return addressResult{err: errors.New("引导 DNS 别名循环")}
			}
			next := ""
			var ips []netip.Addr
			for _, rr := range reply.Answer {
				if rr.Header().Class != dns.ClassINET || !strings.EqualFold(rr.Header().Name, name) {
					continue
				}
				var raw net.IP
				switch v := rr.(type) {
				case *dns.CNAME:
					next = strings.ToLower(v.Target)
					ttl = min(ttl, v.Hdr.Ttl)
				case *dns.A:
					if typ == dns.TypeA {
						raw = v.A
					}
				case *dns.AAAA:
					if typ == dns.TypeAAAA {
						raw = v.AAAA
					}
				}
				if ip, ok := netip.AddrFromSlice(raw); ok && !ip.IsUnspecified() && !ip.IsMulticast() {
					ips = append(ips, ip.Unmap())
					ttl = min(ttl, rr.Header().Ttl)
				}
			}
			if len(ips) > 0 || next == "" && name == q.Question[0].Name {
				return addressResult{ips: ips, ttl: ttl}
			}
			if next == "" {
				break
			}
			seen[name] = true
			name = next
		}
	}
	return addressResult{err: errors.New("引导 DNS 别名层数过多")}
}

func (b *bootstrapResolver) query(ctx context.Context, index int, network, addr string, q *dns.Msg) (*dns.Msg, error) {
	for {
		start := time.Now()
		client := &dns.Client{Net: network, Timeout: bootstrapTimeout}
		attempt, cancel := context.WithTimeout(ctx, bootstrapTimeout)
		r, _, err := client.ExchangeContext(attempt, q, addr)
		cancel()
		if err == nil {
			err = validateReply(r, q)
		}
		if err == nil && r.Rcode != dns.RcodeSuccess {
			err = protocolError(fmt.Sprintf("引导 DNS 响应码 %d", r.Rcode))
		}
		if err == nil && r.Truncated && network == "tcp" {
			err = protocolError("引导 DNS TCP 应答被截断")
		}
		if b.stats != nil {
			host, _, _ := net.SplitHostPort(addr)
			b.stats[index].record(time.Now(), time.Since(start), err, false, upstreamPeer{IP: host})
		}
		if err != nil || !r.Truncated {
			return r, err
		}
		network = "tcp"
	}
}

type bootstrapStatus struct {
	Host        string   `json:"host"`
	IPs         []string `json:"ips"`
	ExpiresAt   int64    `json:"expires_at"`
	LastSuccess int64    `json:"last_success"`
	LastFailure int64    `json:"last_failure"`
	Reason      string   `json:"reason"`
	Server      string   `json:"server"`
	RetryAt     int64    `json:"retry_at"`
	Stale       bool     `json:"stale"`
	Status      string   `json:"status"`
}

func (b *bootstrapResolver) statuses(now int64) []bootstrapStatus {
	out := make([]bootstrapStatus, 0, len(b.hosts))
	for host, v := range b.hosts {
		s := bootstrapStatus{Host: host, Status: "idle", IPs: []string{}}
		if a := v.answer.Load(); a != nil {
			s.LastSuccess, s.LastFailure, s.Reason, s.Server = a.lastSuccess, a.lastFailure, a.reason, a.server
			if !a.retry.IsZero() {
				s.RetryAt = a.retry.Unix()
			}
			if !a.expires.IsZero() {
				s.ExpiresAt = a.expires.Unix()
			}
			s.Status = "error"
			if len(a.ips) > 0 && now < a.expires.Add(bootstrapStale).Unix() {
				for _, ip := range a.ips {
					s.IPs = append(s.IPs, ip.String())
				}
				s.Stale = now >= s.ExpiresAt
				if s.Stale {
					s.Status = "stale"
				} else {
					s.Status = "ok"
				}
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Host < out[b].Host })
	return out
}

// 手工刷新只接受当前配置中启用的加密上游域名，保留已有地址直至取得新结果。
func (e *Engine) RefreshRoutingHost(ctx context.Context, host string) error {
	host = strings.ToLower(strings.TrimSpace(host))
	i := e.index.Load()
	if i == nil {
		return errors.New("解析数据未加载")
	}
	b := i.bootstrap
	if b.hosts[host] == nil {
		return errors.New("未启用的加密上游域名")
	}
	if _, err := b.lookupMode(ctx, host, true); err != nil {
		if a := b.hosts[host].answer.Load(); a != nil && a.reason != "" {
			return errors.New("引导 DNS 刷新失败，" + a.reason)
		}
		return errors.New("引导 DNS 刷新失败")
	}
	if b != e.index.Load().bootstrap {
		return errors.New("引导 DNS 配置已变更，请重新刷新")
	}
	return nil
}
