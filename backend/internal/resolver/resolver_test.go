// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/diagnostic"
	"hmengine-dns/backend/internal/model"
)

func engine(t *testing.T, s model.State) *Engine {
	t.Helper()
	if e := model.Normalize(&s); e != nil {
		t.Fatal(e)
	}
	e := New()
	e.Set(s)
	return e
}
func question(name string, typ uint16) *dns.Msg {
	q := new(dns.Msg)
	q.SetQuestion(name, typ)
	return q
}
func TestLocalZonesViewsCNAME(t *testing.T) {
	s := model.Default()
	s.Zones = []model.Zone{{Name: "example."}}
	s.Views = []model.View{{Name: "office", CIDRs: []string{"10.0.0.0/8"}}}
	s.Records = []model.Record{{ID: "1", Name: "a.example.", Type: "A", Value: "192.0.2.1", TTL: 300}, {ID: "2", Name: "a.example.", Type: "A", Value: "10.0.0.1", TTL: 300, View: "office"}, {ID: "3", Name: "alias.example.", Type: "CNAME", Value: "a.example.", TTL: 300}}
	e := engine(t, s)
	for _, tc := range []struct {
		ip, name      string
		typ           uint16
		code, answers int
		value         string
	}{{"10.1.1.1", "a.example.", dns.TypeA, 0, 1, "10.0.0.1"}, {"192.0.2.2", "a.example.", dns.TypeA, 0, 1, "192.0.2.1"}, {"10.1.1.1", "missing.example.", dns.TypeA, 3, 0, ""}, {"10.1.1.1", "a.example.", dns.TypeTXT, 0, 0, ""}, {"10.1.1.1", "alias.example.", dns.TypeA, 0, 2, ""}} {
		t.Run(tc.ip+tc.name+dns.TypeToString[tc.typ], func(t *testing.T) {
			r, _, err := e.Resolve(context.Background(), question(tc.name, tc.typ), netip.MustParseAddr(tc.ip))
			if err != nil || r.Rcode != tc.code || len(r.Answer) != tc.answers {
				t.Fatalf("%v %s", err, r)
			}
			if tc.value != "" && r.Answer[0].(*dns.A).A.String() != tc.value {
				t.Fatal(r)
			}
		})
	}
}
func TestForceResolveSuppressesUpstreamForMissingTypes(t *testing.T) {
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { packet.Close() })
	var upstreamQueries atomic.Int64
	started := make(chan struct{})
	server := &dns.Server{
		PacketConn:        packet,
		NotifyStartedFunc: func() { close(started) },
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
			upstreamQueries.Add(1)
			m := Failure(q, dns.RcodeSuccess)
			rr := &dns.AAAA{
				Hdr:  dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60},
				AAAA: net.ParseIP("2001:db8::53"),
			}
			m.Answer = []dns.RR{rr}
			w.WriteMsg(m)
		}),
	}
	go server.ActivateAndServe()
	t.Cleanup(func() { server.Shutdown() })
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("测试上游未启动")
	}

	s := model.Default()
	s.Groups[0].Servers = []string{"udp://" + packet.LocalAddr().String()}
	s.Views = []model.View{{Name: "office", CIDRs: []string{"10.0.0.0/8"}}}
	s.Records = []model.Record{
		{ID: "default", Name: "app.example.", Type: "A", Value: "192.0.2.1"},
		{ID: "office", Name: "app.example.", Type: "A", Value: "10.0.0.1", View: "office", ForceResolve: true},
		{ID: "dual-a", Name: "dual.example.", Type: "A", Value: "192.0.2.2", ForceResolve: true},
		{ID: "dual-aaaa", Name: "dual.example.", Type: "AAAA", Value: "2001:db8::2"},
		{ID: "disabled", Name: "disabled.example.", Type: "A", Value: "192.0.2.3", ForceResolve: true, Disabled: true},
		{ID: "expired", Name: "expired.example.", Type: "A", Value: "192.0.2.4", ForceResolve: true, ExpiresAt: time.Now().Add(-time.Minute).Unix()},
		{ID: "alias", Name: "alias.example.", Type: "CNAME", Value: "target.example.", ForceResolve: true},
	}
	e := engine(t, s)
	for _, tc := range []struct {
		description, name, client string
		typ                       uint16
		upstream                  int64
		want                      []string
	}{
		{"本地 A", "app.example.", "10.0.0.2", dns.TypeA, 0, []string{"10.0.0.1"}},
		{"屏蔽上游 AAAA", "app.example.", "10.0.0.2", dns.TypeAAAA, 0, nil},
		{"其他视图回退", "app.example.", "192.0.2.10", dns.TypeAAAA, 1, []string{"2001:db8::53"}},
		{"保留本地 AAAA", "dual.example.", "192.0.2.10", dns.TypeAAAA, 0, []string{"2001:db8::2"}},
		{"子域独立回退", "sub.app.example.", "10.0.0.2", dns.TypeAAAA, 1, []string{"2001:db8::53"}},
		{"停用后回退", "disabled.example.", "192.0.2.10", dns.TypeAAAA, 1, []string{"2001:db8::53"}},
		{"到期后回退", "expired.example.", "192.0.2.10", dns.TypeAAAA, 1, []string{"2001:db8::53"}},
		{"CNAME 继续查询目标", "alias.example.", "192.0.2.10", dns.TypeAAAA, 1, []string{"target.example.", "2001:db8::53"}},
	} {
		t.Run(tc.description, func(t *testing.T) {
			before := upstreamQueries.Load()
			r, _, err := e.Resolve(context.Background(), question(tc.name, tc.typ), netip.MustParseAddr(tc.client))
			if err != nil || r == nil || r.Rcode != dns.RcodeSuccess || len(r.Answer) != len(tc.want) {
				t.Fatalf("解析结果 %v，错误 %v", r, err)
			}
			if got := upstreamQueries.Load() - before; got != tc.upstream {
				t.Fatalf("上游查询 %d 次，期望 %d 次", got, tc.upstream)
			}
			for i, rr := range r.Answer {
				var value string
				switch answer := rr.(type) {
				case *dns.A:
					value = answer.A.String()
				case *dns.AAAA:
					value = answer.AAAA.String()
				case *dns.CNAME:
					value = answer.Target
				}
				if value != tc.want[i] {
					t.Fatalf("记录 %s，期望 %q", rr, tc.want[i])
				}
			}
		})
	}
}

func TestForwardTruncationFallsBackTCP(t *testing.T) {
	tcp, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	udp, e := net.ListenPacket("udp", tcp.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	h := dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		m := Failure(q, 0)
		if w.RemoteAddr().Network() == "udp" {
			m.Truncated = true
		} else {
			rr, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.8")
			m.Answer = []dns.RR{rr}
		}
		w.WriteMsg(m)
	})
	ts := &dns.Server{Listener: tcp, Handler: h}
	us := &dns.Server{PacketConn: udp, Handler: h}
	go ts.ActivateAndServe()
	go us.ActivateAndServe()
	defer ts.Shutdown()
	defer us.Shutdown()
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://" + tcp.Addr().String()}
	r, _, err := engine(t, s).Resolve(context.Background(), question("remote.example.", dns.TypeA), netip.MustParseAddr("127.0.0.1"))
	if err != nil || len(r.Answer) != 1 {
		t.Fatalf("%v %s", err, r)
	}
	rows, err := engine(t, s).Diagnostics(context.Background(), diagnostic.Request{Mode: "query", Items: []diagnostic.Question{traceItem(t, "remote.example.", dns.TypeA)}}, netip.MustParseAddr("127.0.0.1"))
	if err != nil || !rows[0].Attempts.([]routingAttempt)[0].TCPRetry {
		t.Fatal(rows, err)
	}
}
func TestNegativeTTLAndAging(t *testing.T) {
	q := question("missing.example.", dns.TypeA)
	m := Failure(q, 3)
	m.Ns = []dns.RR{soa("example.", 1)}
	if TTL(m) != 30 {
		t.Fatal(TTL(m))
	}
	Age(m, 31, true)
	if m.Ns[0].Header().Ttl != 30 {
		t.Fatal(m)
	}
	m = Failure(q, 2)
	if TTL(m) != 0 {
		t.Fatal("缓存了故障")
	}
}
func TestExpiryVersion(t *testing.T) {
	s := model.Default()
	s.Records = []model.Record{{ID: "x", Name: "a.example.", Type: "A", Value: "10.0.0.1", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	a := model.ExpiryVersion(s, time.Now())
	b := model.ExpiryVersion(s, time.Now().Add(2*time.Hour))
	if a == b {
		t.Fatal("临时记录到期未改变缓存版本")
	}
}

func TestConfigurationVersionIsBoundToAnswer(t *testing.T) {
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	server := &dns.Server{PacketConn: packet, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		close(started)
		<-release
		r := Failure(q, 0)
		rr, _ := dns.NewRR("a.example. 60 IN A 192.0.2.1")
		r.Answer = []dns.RR{rr}
		w.WriteMsg(r)
	})}
	go server.ActivateAndServe()
	defer server.Shutdown()
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://" + packet.LocalAddr().String()}
	e := engine(t, s)
	oldVersion := e.Version()
	type result struct {
		m       *dns.Msg
		version string
		err     error
	}
	first := make(chan result, 1)
	q := question("a.example.", dns.TypeA)
	go func() {
		m, _, v, err := e.ResolveVersion(context.Background(), q, netip.MustParseAddr("127.0.0.1"))
		first <- result{m, v, err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("上游未收到请求")
	}
	s.DNSRevision = 1
	s.Records = []model.Record{{ID: "new", Name: "a.example.", Type: "A", Value: "192.0.2.2", TTL: 60}}
	e.Set(s)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	m, _, v, err := e.ResolveVersion(ctx, q, netip.MustParseAddr("127.0.0.1"))
	close(release)
	if err != nil || v != e.Version() || m.Answer[0].(*dns.A).A.String() != "192.0.2.2" {
		t.Fatalf("新查询混入旧版本请求: %v %s", err, m)
	}
	rechecked := <-first
	if rechecked.err != nil || rechecked.version == oldVersion || rechecked.version != e.Version() ||
		len(rechecked.m.Answer) != 1 || rechecked.m.Answer[0].(*dns.A).A.String() != "192.0.2.2" {
		t.Fatalf("回源期间配置已变更，必须按新版本重判且不能把旧答案标为新版本: %+v", rechecked)
	}
}

func BenchmarkLocalResolveParallel(b *testing.B) {
	s := model.Default()
	s.Zones = []model.Zone{{Name: "example."}}
	s.Records = []model.Record{{ID: "a", Name: "a.example.", Type: "A", Value: "192.0.2.1", TTL: 300}}
	if err := model.Normalize(&s); err != nil {
		b.Fatal(err)
	}
	e := New()
	e.Set(s)
	q := question("a.example.", dns.TypeA)
	ip := netip.MustParseAddr("127.0.0.1")
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			r, _, err := e.Resolve(context.Background(), q, ip)
			if err != nil || len(r.Answer) != 1 {
				b.Error("本地解析失败")
			}
		}
	})
}

func TestDoHValidatesTLSAndResponse(t *testing.T) {
	var wrongID atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if err := q.Unpack(raw); err != nil {
			t.Error(err)
			return
		}
		m := Failure(q, 0)
		rr, _ := dns.NewRR("secure.example. 60 IN A 192.0.2.3")
		m.Answer = []dns.RR{rr}
		if wrongID.Load() {
			m.Id++
		}
		out, _ := m.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(out)
	}))
	defer server.Close()
	e := New()
	q := question("secure.example.", dns.TypeA)
	if _, err := e.Exchange(context.Background(), server.URL, q); err == nil {
		t.Fatal("接受了不受信任的 HTTPS 证书")
	}
	e.HTTP = server.Client()
	r, err := e.Exchange(context.Background(), server.URL, q)
	if err != nil || len(r.Answer) != 1 {
		t.Fatalf("%v %s", err, r)
	}
	wrongID.Store(true)
	if _, err = e.Exchange(context.Background(), server.URL, q); err == nil {
		t.Fatal("接受了请求 ID 不匹配的 DoH 响应")
	}
}
