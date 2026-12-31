// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

type localBootstrap struct {
	addr  string
	calls atomic.Int32
	fail  atomic.Bool
	ttl   atomic.Uint32
}

func bootstrapServer(t *testing.T, tcp bool) *localBootstrap {
	t.Helper()
	b := new(localBootstrap)
	b.ttl.Store(60)
	ready := make(chan struct{})
	srv := &dns.Server{NotifyStartedFunc: func() { close(ready) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		b.calls.Add(1)
		resp := new(dns.Msg).SetReply(q)
		question := q.Question[0]
		if b.fail.Load() {
			resp.Rcode = dns.RcodeServerFailure
		} else if question.Qtype == dns.TypeA {
			alias := "alias.test."
			hdr := func(n string, typ uint16, ttl uint32) dns.RR_Header {
				return dns.RR_Header{Name: n, Rrtype: typ, Class: dns.ClassINET, Ttl: ttl}
			}
			resp.Answer = []dns.RR{
				&dns.A{Hdr: hdr("other.test.", dns.TypeA, 1), A: net.IPv4(127, 0, 0, 99)},
				&dns.CNAME{Hdr: hdr(question.Name, dns.TypeCNAME, b.ttl.Load()), Target: alias},
				&dns.A{Hdr: hdr(alias, dns.TypeA, 300), A: net.IPv4(127, 0, 0, 1)},
			}
		}
		w.WriteMsg(resp)
	})}
	var err error
	if tcp {
		srv.Listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		b.addr = "tcp://" + srv.Listener.Addr().String()
	} else {
		srv.PacketConn, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		b.addr = "udp://" + srv.PacketConn.LocalAddr().String()
	}
	go srv.ActivateAndServe()
	<-ready
	t.Cleanup(func() { srv.Shutdown() })
	return b
}

func TestBootstrapDoHDoT(t *testing.T) {
	a, b := bootstrapServer(t, false), bootstrapServer(t, true)
	a.fail.Store(true)
	doh, client := testDoH(t)
	certServer := httptest.NewTLSServer(nil)
	defer certServer.Close()
	var sni atomic.Value
	config := &tls.Config{Certificates: certServer.TLS.Certificates, MinVersion: tls.VersionTLS12, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		sni.Store(hello.ServerName)
		return nil, nil
	}}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", config)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	server := &dns.Server{Listener: ln, NotifyStartedFunc: func() { close(ready) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) { w.WriteMsg(new(dns.Msg).SetReply(q)) })}
	go server.ActivateAndServe()
	<-ready
	defer server.Shutdown()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	dot := "tls://example.com:" + port
	https := strings.Replace(doh.url, "127.0.0.1", "example.com", 1)
	st := model.Default()
	st.BootstrapDNS = model.BootstrapList{a.addr, b.addr}
	st.Groups[0].Servers = []string{https, dot}
	if err := model.Normalize(&st); err != nil {
		t.Fatal(err)
	}
	e := New()
	e.HTTP = client
	e.Set(st)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, addr := range []string{https, dot} {
		if _, err := e.Exchange(ctx, addr, question("inside.test.", dns.TypeA)); err != nil {
			t.Fatal(addr, err)
		}
	}
	if sni.Load() != "example.com" || a.calls.Load() != 2 || b.calls.Load() != 2 || doh.calls.Load() != 1 {
		t.Fatal(sni.Load(), a.calls.Load(), b.calls.Load(), doh.calls.Load())
	}
	defer e.Close()
	for _, addr := range []string{https, dot} {
		if _, err := e.Exchange(ctx, addr, question("again.test.", dns.TypeA)); err != nil {
			t.Fatal(err)
		}
	}
	if e.pool.reused.Load() < 1 || e.pool.httpHits.Load() < 1 {
		t.Fatal("加密连接未复用", e.pool.metrics())
	}
	if _, err := e.Exchange(ctx, dot+"?server_name=wrong.invalid", question("inside.test.", dns.TypeA)); err == nil {
		t.Fatal("invalid certificate accepted")
	}
	if _, err := e.Exchange(ctx, doh.url, question("inside.test.", dns.TypeA)); err != nil || b.calls.Load() != 2 {
		t.Fatal("IP should bypass bootstrap", err)
	}
	rows := e.UpstreamStats().Rows
	if rows[0].Failures != 2 || rows[1].Requests != 2 || rows[1].Failures != 0 {
		t.Fatal(rows)
	}
	st.BootstrapDNS = model.BootstrapList{a.addr}
	e.Set(st)
	if _, err := e.Exchange(ctx, https, question("inside.test.", dns.TypeA)); err == nil {
		t.Fatal("old HTTP connection reused after change")
	}
}

func TestConcurrentBootstrapCacheAndExpiry(t *testing.T) {
	a, b := bootstrapServer(t, false), bootstrapServer(t, false)
	st := model.Default()
	st.Groups[0].Servers = []string{"https://secure.invalid/dns-query", "tls://second.invalid:853"}
	st.BootstrapDNS = model.BootstrapList{a.addr, b.addr}
	e := engine(t, st)
	resolver := e.index.Load().bootstrap
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ips, err := resolver.lookup(ctx, "secure.invalid")
			if err != nil || len(ips) != 1 || ips[0].String() != "127.0.0.1" {
				t.Error(ips, err)
			}
		}()
	}
	wg.Wait()
	target := resolver.hosts["secure.invalid"]
	old := target.answer.Load()
	if old == nil || time.Until(old.expires) > time.Minute || a.calls.Load() != 2 || b.calls.Load() != 0 {
		t.Fatal("TTL or singleflight", old, a.calls.Load(), b.calls.Load())
	}
	if _, err := resolver.lookup(ctx, "second.invalid"); err != nil || b.calls.Load() != 2 {
		t.Fatal("round robin", err)
	}
	target.answer.Store(&bootstrapAnswer{ips: old.ips, expires: time.Now().Add(-time.Second)})
	done := make(chan struct{})
	go func() { defer close(done); e.RefreshBootstrap(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && target.answer.Load().expires.Before(time.Now()) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if a.calls.Load() != 4 || target.answer.Load().expires.Before(time.Now()) {
		t.Fatal("automatic refresh")
	}
	a.fail.Store(true)
	b.fail.Store(true)
	target.answer.Store(&bootstrapAnswer{ips: old.ips, expires: time.Now().Add(-time.Second)})
	if _, err := resolver.lookup(context.Background(), "secure.invalid"); err != nil {
		t.Fatal("stale", err)
	}
	target.answer.Store(&bootstrapAnswer{ips: old.ips, expires: time.Now().Add(-bootstrapStale - time.Second)})
	if _, err := resolver.lookup(context.Background(), "secure.invalid"); err == nil {
		t.Fatal("stale beyond limit")
	}
}

func TestStatsWindowAndFallback(t *testing.T) {
	var c upstreamCounter
	now := time.Now().Truncate(time.Minute)
	for i := 0; i < 3000; i++ {
		c.record(now.Add(-time.Duration(i)*time.Minute), time.Millisecond, nil, false, upstreamPeer{})
	}
	if len(c.slots) != 1440 {
		t.Fatal(len(c.slots))
	}
	c = upstreamCounter{}
	c.record(now.Add(-24*time.Hour), time.Second, nil, false, upstreamPeer{})
	c.record(now, 100*time.Millisecond, context.DeadlineExceeded, true, upstreamPeer{})
	c.record(now, 20*time.Millisecond, errors.New("offline"), false, upstreamPeer{})
	s := c.snapshot(now)
	if s.Requests != 2 || s.Timeouts != 1 || s.Failures != 2 || s.LastFailure != now.Unix() || s.FallbackUses != 1 || s.DurationUS != 120000 {
		t.Fatal(s)
	}
	if c.snapshot(now.Add(24*time.Hour)).Requests != 0 {
		t.Fatal("expired")
	}
	primary, fallback := testUDP(t), testUDP(t)
	primary.mode.Store(1)
	st := model.Default()
	st.Groups[0].Servers = []string{primary.url}
	st.Groups[0].FallbackServers = []string{fallback.url}
	e := engine(t, st)
	if _, _, err := e.Resolve(context.Background(), question("app.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	e.Set(st)
	rows := e.UpstreamStats().Rows
	if len(rows) != 4 || rows[2].Failures != 1 || rows[3].FallbackUses != 1 || rows[3].Requests != 1 || rows[0].Requests != 0 {
		t.Fatal(rows)
	}
}
func BenchmarkUpstreamCounter(b *testing.B) {
	var c upstreamCounter
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			c.record(time.Now(), 10*time.Millisecond, nil, false, upstreamPeer{})
		}
	})
}
