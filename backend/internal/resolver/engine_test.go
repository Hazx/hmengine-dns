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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

var exampleSource = netip.MustParseAddr("192.0.2.74")

func localExchange(t testing.TB, network string, fn func(*dns.Msg) *dns.Msg) string {
	t.Helper()
	srv := &dns.Server{Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		if m := fn(q); m != nil {
			_ = w.WriteMsg(m)
		}
	})}
	var err error
	var addr string
	if network == "udp" {
		srv.PacketConn, err = net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = srv.PacketConn.LocalAddr().String()
	} else {
		srv.Listener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = srv.Listener.Addr().String()
	}
	ready := make(chan struct{})
	srv.NotifyStartedFunc = func() { close(ready) }
	go srv.ActivateAndServe()
	<-ready
	t.Cleanup(func() { _ = srv.Shutdown() })
	return network + "://" + addr
}
func TestAliasReturnsToInternalPolicy(t *testing.T) {
	var calls atomic.Int32
	src := localExchange(t, "udp", func(q *dns.Msg) *dns.Msg {
		calls.Add(1)
		m := new(dns.Msg).SetReply(q)
		n := q.Question[0].Name
		target := strings.SplitN(n, ".", 2)[0] + ".corp.test."
		for _, s := range []string{n + " 120 IN CNAME " + target, target + " 50 IN A 192.0.2.99", "irrelevant.test. 30 IN CNAME blocked.test."} {
			rr, _ := dns.NewRR(s)
			m.Answer = append(m.Answer, rr)
		}
		return m
	})
	s := model.Default()
	s.Groups[0].Servers = []string{src}
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.Zones = []model.Zone{{Name: "corp.test."}}
	s.Records = []model.Record{
		{ID: "a", Name: "local.corp.test.", View: "office", Type: "A", TTL: 60, Value: "192.0.2.44"},
		{ID: "b", Name: "loop.corp.test.", Type: "CNAME", TTL: 60, Value: "loop.ext.test."},
	}
	s.Blocks = []model.Block{{ID: "deny", Name: "blocked.test."}}
	e := engine(t, s)
	defer e.Close()
	for _, row := range []struct {
		name    string
		code, n int
	}{{"local", 0, 2}, {"missing", 3, 1}, {"loop", 2, 0}} {
		m, _, err := e.Resolve(t.Context(), question(row.name+".ext.test.", dns.TypeA), exampleSource)
		if m.Rcode != row.code || len(m.Answer) != row.n || row.code == 2 != (err != nil) {
			t.Fatal(row, err, m)
		}
		if row.n == 2 && m.Answer[1].(*dns.A).A.String() != "192.0.2.44" {
			t.Fatal(m)
		}
	}
	if calls.Load() != 3 {
		t.Fatal("本地接管后仍然访问上游", calls.Load())
	}
}
func TestAddressSetDeadlineAndRollback(t *testing.T) {
	s := model.Default()
	s.Records = []model.Record{{ID: "1", Name: "x.example.", Type: "A", TTL: 600, Value: "192.0.2.1"}, {ID: "2", Name: "x.example.", Type: "A", TTL: 600, Value: "192.0.2.2", ExpiresAt: time.Now().Unix() + 20}}
	e := engine(t, s)
	defer e.Close()
	var receipt model.AccessReceipt
	q := question("x.example.", dns.TypeA)
	q.SetEdns0(4096, true)
	m, _, _, _, err := e.ResolveAccess(t.Context(), q, exampleSource, &receipt)
	if err != nil || len(m.Answer) != 2 || m.IsEdns0() == nil || m.IsEdns0().UDPSize() != 1232 || !m.IsEdns0().Do() {
		t.Fatal(err, m)
	}
	if m.Answer[0].Header().Ttl != m.Answer[1].Header().Ttl || TTL(m) > 20 || receipt.HardUntil != s.Records[1].ExpiresAt {
		t.Fatal(m)
	}
	idx := e.index.Load()
	e.Set(model.State{Records: []model.Record{{ID: "bad", Name: "bad.", Type: "A", Value: "not-ip"}}})
	if e.index.Load() != idx || e.LoadError() == "" {
		t.Fatal("不完整的索引替换了有效快照")
	}
	q.IsEdns0().SetVersion(2)
	m, _, _ = e.Resolve(t.Context(), q, exampleSource)
	if m.Rcode != dns.RcodeBadVers || m.IsEdns0().Version() != 0 {
		t.Fatal(m)
	}
	q.SetEdns0(1232, true)
	m, _, _ = e.Resolve(t.Context(), q, exampleSource)
	if m.Rcode != dns.RcodeFormatError {
		t.Fatal(m)
	}
}
func TestExpiredViewDoesNotMaskWildcard(t *testing.T) {
	i := Index{records: map[string][]entry{}, names: map[string]bool{}, until: map[string]int64{}}
	for _, k := range []string{"office/x.test.", "/*.test."} {
		until := int64(0)
		if k[0] != '/' {
			until = time.Now().Unix() - 1
		}
		i.records[k] = []entry{{row: len(i.records) + 1, expires: until}}
		i.rememberName(k, until)
	}
	i.rememberName("/test.", 0)
	if items, ok := i.lookup("office", "x.test."); !ok || len(items) != 1 || items[0].row != 2 {
		t.Fatal(items)
	}
}
func TestDoHAgeHeadersAndTruncatedResponse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		_ = q.Unpack(raw)
		m := new(dns.Msg).SetReply(q)
		a, _ := dns.NewRR("age.example. 300 IN A 192.0.2.1")
		m.Answer = []dns.RR{a}
		m.Truncated = r.URL.Path == "/short"
		raw, _ = m.Pack()
		w.Header().Set("Content-Type", "Application/DNS-Message; charset=binary")
		w.Header().Set("Age", "120")
		w.Write(raw)
	}))
	defer srv.Close()
	e := New()
	e.HTTP = srv.Client()
	defer e.Close()
	q := question("age.example.", dns.TypeA)
	m, err := e.Exchange(t.Context(), srv.URL, q)
	if err != nil || TTL(m) != 180 {
		t.Fatal(err, m)
	}
	if _, err = e.Exchange(t.Context(), srv.URL+"/short", q); err == nil {
		t.Fatal("接受截断 DoH 应答")
	}
}
func TestEnginePoolReuseAndBudget(t *testing.T) {
	for _, proto := range []string{"udp", "tcp"} {
		addr := localExchange(t, proto, func(q *dns.Msg) *dns.Msg { return new(dns.Msg).SetReply(q) })
		e := New()
		q := question("engine.test.", dns.TypeA)
		for range 5 {
			if _, err := e.Exchange(t.Context(), addr, q); err != nil {
				t.Fatal(err)
			}
		}
		if e.pool.dials.Load() != 1 || e.pool.reused.Load() != 4 {
			t.Fatal(e.pool.metrics())
		}
		e.Close()
		if e.pool.idle.Load() != 0 {
			t.Fatal("空闲连接泄漏")
		}
	}
	var f Flights
	entered := make(chan struct{})
	stop := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	go f.Do(ctx, "k", time.Second, func(w context.Context) (any, error) { close(entered); <-w.Done(); close(stop); return nil, w.Err() })
	<-entered
	cancel()
	select {
	case <-stop:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("等待者退出后工作未结束")
	}
}
func TestIncrementalChangeChain(t *testing.T) {
	s := model.Default()
	s.Records = []model.Record{{ID: "1", Name: "one.test.", Type: "A", TTL: 300, Value: "192.0.2.1"}}
	e := engine(t, s)
	defer e.Close()
	prev := e.index.Load()
	s = e.State()
	s.Records = append([]model.Record(nil), s.Records...)
	s.Records[0].Owner = "测试"
	s.Revision++
	e.Set(s)
	if e.index.Load().CacheVersion != prev.CacheVersion || e.index.Load().records["/one.test."][0].rr != prev.records["/one.test."][0].rr {
		t.Fatal("备注修改重建了解析记录")
	}
	s.Records = append([]model.Record(nil), s.Records...)
	s.Records[0].Value = "192.0.2.77"
	s.DNSRevision++
	e.Set(s)
	d := e.Changes(prev.CacheVersion, e.index.Load().CacheVersion)
	if d == nil || len(d.Names) != 1 || d.Names[0] != "one.test." {
		t.Fatal(d)
	}
	if e.Changes("unknown", d.To) != nil {
		t.Fatal("未知基线应完整失效")
	}
}
