// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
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
	ips     []netip.Addr
	expires time.Time
	retry   time.Time
}
type bootstrapHost struct {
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
	for _, group := range idx.State.Groups {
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
	ips, err := b.lookup(ctx, host)
	if err != nil {
		return nil, bootstrapError{err}
	}
	dialer := net.Dialer{Timeout: time.Second}
	for _, ip := range ips {
		var conn net.Conn
		conn, err = dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, err
}

func (b *bootstrapResolver) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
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
	if cached != nil && now.Before(cached.expires) {
		return cached.ips, nil
	}
	if cached != nil && now.Before(cached.retry) {
		if len(cached.ips) > 0 && now.Before(cached.expires.Add(bootstrapStale)) {
			return cached.ips, nil
		}
		return nil, errors.New("引导 DNS 暂时不可用")
	}
	// 同一主机并发请求共享一次查询，调用方各自遵守原有的超时。
	done := b.flights.DoChan(host, func() (any, error) {
		if current := target.answer.Load(); current != nil && time.Now().Before(current.expires) {
			return current.ips, nil
		}
		work, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ips, ttl, err := b.resolve(work, host)
		now := time.Now()
		previous := target.answer.Load()
		if err == nil {
			target.answer.Store(&bootstrapAnswer{ips: ips, expires: now.Add(ttl)})
			if previous != nil && !slices.Equal(previous.ips, ips) {
				b.http.CloseIdleConnections()
			}
			return ips, nil
		}
		failed := &bootstrapAnswer{retry: now.Add(5 * time.Second)}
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

func (b *bootstrapResolver) resolve(ctx context.Context, host string) ([]netip.Addr, time.Duration, error) {
	if len(b.servers) == 0 {
		return nil, 0, errors.New("缺少引导 DNS")
	}
	start := int((b.next.Add(1) - 1) % uint64(len(b.servers)))
	var last error
	for offset := range b.servers {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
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
			return ips, time.Duration(ttl) * time.Second, nil
		}
	}
	if last == nil {
		last = errors.New("引导 DNS 没有返回可用地址")
	}
	return nil, 0, last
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
		host, _, _ := net.SplitHostPort(addr)
		b.stats[index].record(time.Now(), time.Since(start), err, false, upstreamPeer{IP: host})
		if err != nil || !r.Truncated {
			return r, err
		}
		network = "tcp"
	}
}
