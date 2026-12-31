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
	"hmengine-dns/backend/internal/model"
)

type testUpstream struct {
	url   string
	mode  atomic.Int32
	calls atomic.Int32
}

func testDoH(t *testing.T) (*testUpstream, *http.Client) {
	t.Helper()
	up := &testUpstream{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.calls.Add(1)
		mode := up.mode.Load()
		if mode == 1 {
			http.Error(w, "unavailable", 503)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		if mode == 7 {
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
			return
		}
		query := new(dns.Msg)
		if err = query.Unpack(raw); err != nil {
			t.Error(err)
			return
		}
		reply := Failure(query, dns.RcodeSuccess)
		switch mode {
		case 2:
			reply.Rcode = dns.RcodeServerFailure
		case 3:
			reply.Rcode = dns.RcodeNameError
		case 4:
			reply.Rcode = dns.RcodeRefused
		case 6:
			reply.Id++
		}
		if mode == 0 {
			reply.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: query.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30}, A: net.ParseIP("192.0.2.1")}}
		}
		raw, err = reply.Pack()
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(raw)
	}))
	up.url = server.URL + "/dns-query"
	t.Cleanup(server.Close)
	return up, server.Client()
}

func testUDP(t *testing.T) *testUpstream {
	t.Helper()
	up := &testUpstream{}
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	server := &dns.Server{PacketConn: socket, NotifyStartedFunc: func() { close(ready) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		up.calls.Add(1)
		reply := Failure(q, dns.RcodeSuccess)
		if up.mode.Load() != 0 {
			reply.Rcode = dns.RcodeServerFailure
		} else {
			reply.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30}, A: net.ParseIP("192.0.2.2")}}
		}
		w.WriteMsg(reply)
	})}
	go server.ActivateAndServe()
	<-ready
	t.Cleanup(func() { server.Shutdown(); socket.Close() })
	up.url = "udp://" + socket.LocalAddr().String()
	return up
}

func TestPrioritizedUpstreamsRotateAndRecover(t *testing.T) {
	a, client := testDoH(t)
	b, _ := testDoH(t)
	udp := []*testUpstream{testUDP(t), testUDP(t), testUDP(t)}
	state := model.Default()
	state.Groups[0].Servers = []string{a.url, b.url}
	for _, up := range udp {
		state.Groups[0].FallbackServers = append(state.Groups[0].FallbackServers, up.url)
	}
	e := engine(t, state)
	e.HTTP = client
	resolve := func() {
		t.Helper()
		reply, _, err := e.Resolve(context.Background(), question("app.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1"))
		if err != nil || len(reply.Answer) != 1 {
			t.Fatal(reply, err)
		}
	}
	resolve()
	resolve()
	if a.calls.Load() != 1 || b.calls.Load() != 1 || udp[0].calls.Load() != 0 {
		t.Fatal("首选轮询或优先级错误")
	}
	a.mode.Store(1)
	resolve()
	resolve()
	if b.calls.Load() != 3 || udp[0].calls.Load() != 0 {
		t.Fatal("首选部分失败时提前使用备用")
	}
	b.mode.Store(2)
	for range 3 {
		resolve()
	}
	for _, up := range udp {
		if up.calls.Load() != 1 {
			t.Fatal("备用列表没有独立轮询", up.calls.Load())
		}
	}
	a.mode.Store(0)
	b.mode.Store(0)
	resolve()
	for _, up := range udp {
		if up.calls.Load() != 1 {
			t.Fatal("首选恢复后继续使用备用")
		}
	}
}

func TestUpstreamFallbackResponseRules(t *testing.T) {
	for _, mode := range []int32{1, 2, 3, 4, 5, 6} {
		t.Run(string(rune('0'+mode)), func(t *testing.T) {
			primary, client := testDoH(t)
			primary.mode.Store(mode)
			fallback := testUDP(t)
			state := model.Default()
			state.Groups[0].Servers = []string{primary.url}
			state.Groups[0].FallbackServers = []string{fallback.url}
			e := engine(t, state)
			e.HTTP = client
			reply, _, err := e.Resolve(context.Background(), question("app.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1"))
			if err != nil {
				t.Fatal(err)
			}
			if mode == 3 || mode == 5 {
				if fallback.calls.Load() != 0 {
					t.Fatal("有效负响应触发备用")
				}
				if mode == 3 && reply.Rcode != dns.RcodeNameError {
					t.Fatal(reply)
				}
			} else if fallback.calls.Load() != 1 {
				t.Fatal("无效响应没有触发备用")
			}
		})
	}
}

func TestPrimaryBudgetLeavesTimeForFallback(t *testing.T) {
	a, client := testDoH(t)
	b, _ := testDoH(t)
	a.mode.Store(7)
	b.mode.Store(7)
	fallback := testUDP(t)
	state := model.Default()
	state.Groups[0] = model.Group{Name: "default", Servers: []string{a.url, b.url}, FallbackServers: []string{fallback.url}, PrimaryTimeout: "10s", ServerTimeout: "1s", FallbackServerTimeout: "100ms"}
	e := engine(t, state)
	e.HTTP = client
	e.Timeout = 300 * time.Millisecond
	start := time.Now()
	reply, _, err := e.Resolve(context.Background(), question("budget.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1"))
	if err != nil || len(reply.Answer) != 1 || fallback.calls.Load() != 1 {
		t.Fatal("首选耗尽总时间", reply, err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("超出总查询预算")
	}
}

func TestBothUpstreamTiersFail(t *testing.T) {
	primary, client := testDoH(t)
	primary.mode.Store(1)
	fallback := testUDP(t)
	fallback.mode.Store(1)
	state := model.Default()
	state.Groups[0].Servers = []string{primary.url}
	state.Groups[0].FallbackServers = []string{fallback.url}
	e := engine(t, state)
	e.HTTP = client
	reply, _, err := e.Resolve(context.Background(), question("failure.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1"))
	if err == nil || reply.Rcode != dns.RcodeServerFailure || fallback.calls.Load() != 1 {
		t.Fatal("两级失败没有返回 SERVFAIL", reply, err)
	}
}

func TestRoundRobinIsIsolatedByGroupAndSurvivesReload(t *testing.T) {
	a, client := testDoH(t)
	b, _ := testDoH(t)
	state := model.Default()
	state.Groups[0].Servers = []string{a.url, b.url}
	state.Groups = append(state.Groups, model.Group{Name: "other", Servers: []string{a.url, b.url}})
	state.Forwards = []model.Forward{{Suffix: "other.test.", Group: "other"}}
	e := engine(t, state)
	e.HTTP = client
	for _, name := range []string{"a.test.", "a.other.test.", "b.test."} {
		if _, _, err := e.Resolve(context.Background(), question(name, dns.TypeA), netip.MustParseAddr("127.0.0.1")); err != nil {
			t.Fatal(err)
		}
	}
	if a.calls.Load() != 2 || b.calls.Load() != 1 {
		t.Fatal("不同组共享轮询位置", a.calls.Load(), b.calls.Load())
	}
	e.Set(e.State())
	if _, _, err := e.Resolve(context.Background(), question("b.other.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if b.calls.Load() != 2 {
		t.Fatal("重载重置了未变更上游组的轮询位置")
	}
}
