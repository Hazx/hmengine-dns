// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

// 从 New 的真实连接池开始，不能用 server.Client() 替换，否则会继承测试服务器的协议设置。
func localDoH(t *testing.T, h2 bool) (*Engine, *httptest.Server, *atomic.Int32) {
	t.Helper()
	b := bootstrapServer(t, false)
	connections := new(atomic.Int32)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "example.com" || !strings.HasPrefix(r.Host, "example.com:") || r.Method != "POST" {
			t.Error("wrong host or method", r.Host, r.TLS.ServerName, r.Method)
		}
		if h2 != (r.ProtoMajor == 2) {
			t.Errorf("server protocol %s", r.Proto)
		}
		raw, err := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if err != nil || q.Unpack(raw) != nil {
			t.Error("invalid request")
			return
		}
		switch q.Question[0].Name {
		case "failed.test.":
			http.Error(w, "private error body", 503)
			return
		case "invalid.test.":
			w.Write([]byte("invalid"))
			return
		case "slow.test.":
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		response := new(dns.Msg).SetReply(q)
		response.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30}, A: net.IPv4(192, 0, 2, 12)}}
		msg, _ := response.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(msg)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			connections.Add(1)
		}
	}
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	st := model.Default()
	st.BootstrapDNS = model.BootstrapList{b.addr}
	st.Groups[0].Servers = []string{strings.Replace(srv.URL, "127.0.0.1", "example.com", 1) + "/dns-query"}
	if err := model.Normalize(&st); err != nil {
		t.Fatal(err)
	}
	e := New()
	e.Set(st)
	tr := e.index.Load().bootstrap.http.Transport.(*http.Transport)
	// 只添加本地测试证书的信任根，保留运行时的 HTTP 和 ALPN 配置。
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(srv.Certificate())
	t.Cleanup(tr.CloseIdleConnections)
	return e, srv, connections
}

func TestBootstrapHTTPProtocols(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP2=%t", h2), func(t *testing.T) {
			e, _, connections := localDoH(t, h2)
			var negotiated atomic.Value
			ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{TLSHandshakeDone: func(s tls.ConnectionState, _ error) { negotiated.Store(s.NegotiatedProtocol) }})
			for range 3 {
				r, err := e.Exchange(ctx, e.State().Groups[0].Servers[0], question("ok.test.", dns.TypeA))
				if err != nil || len(r.Answer) != 1 {
					t.Fatalf("ALPN=%v, err=%v", negotiated.Load(), err)
				}
			}
			t.Logf("ALPN=%v, requests=3 connections=%d", negotiated.Load(), connections.Load())
			if connections.Load() != 1 {
				t.Fatal("connection not reused")
			}
			if h2 && negotiated.Load() != "h2" {
				t.Fatalf("unexpected ALPN=%v", negotiated.Load())
			}
		})
	}
}

func TestUpstreamDetailsAndFallback(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP2=%t", h2), func(t *testing.T) {
			e, _, _ := localDoH(t, h2)
			fallback := testUDP(t)
			state := e.State()
			state.Groups = append([]model.Group(nil), state.Groups...)
			state.Groups[0].FallbackServers = []string{fallback.url}
			state.Groups[0].ServerTimeout = "300ms"
			e.Set(state)
			for _, name := range []string{"ok.test.", "failed.test.", "invalid.test.", "slow.test.", "ok.test."} {
				answer, _, err := e.Resolve(context.Background(), question(name, dns.TypeA), netip.MustParseAddr("127.0.0.1"))
				if err != nil || len(answer.Answer) != 1 {
					t.Fatal(name, err)
				}
			}
			rows := e.UpstreamStats().Rows
			primary := rows[1]
			details := primary.Details
			protocol := "HTTP/1.1"
			if h2 {
				protocol = "HTTP/2"
			}
			if primary.Requests != 5 || primary.Failures != 3 || primary.Timeouts != 1 || rows[2].FallbackUses != 3 || rows[2].Failures != 0 {
				t.Fatal(rows)
			}
			if details.LastSuccess == 0 || details.Protocol != protocol || details.IP != "127.0.0.1" || len(details.Recent) != 3 {
				t.Fatal(details)
			}
			for i, fragment := range []string{"超时", "响应类型", "HTTP 503"} {
				failure := details.Recent[i]
				if !strings.Contains(failure.Reason, fragment) || failure.IP != details.IP || failure.Protocol != protocol || failure.Time == 0 {
					t.Fatal(failure)
				}
			}
			raw, _ := json.Marshal(rows)
			if strings.Contains(string(raw), "private error body") || strings.Contains(string(raw), "failed.test.") || !strings.Contains(string(raw), `"recent_failures"`) {
				t.Fatal(string(raw))
			}
		})
	}
}

func TestUpstreamDetailsCertificateAndRetention(t *testing.T) {
	e, _, _ := localDoH(t, true)
	// 清空测试信任根，保持正常的证书校验。
	e.index.Load().bootstrap.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = x509.NewCertPool()
	if _, _, err := e.Resolve(context.Background(), question("untrusted.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1")); err == nil {
		t.Fatal("accepted untrusted certificate")
	}
	d := e.UpstreamStats().Rows[1].Details
	if !strings.Contains(d.TLSError, "TLS 证书") || d.LastTLSFailure == 0 || len(d.Recent) != 1 || d.LastSuccess != 0 {
		t.Fatal(d)
	}
	var counter upstreamCounter
	now := time.Now()
	counter.record(now, 0, nil, false, upstreamPeer{})
	counter.record(now, 0, x509.HostnameError{Host: "private.invalid"}, false, upstreamPeer{})
	first := counter.snapshot(now)
	for i := 1; i <= 13; i++ {
		counter.record(now.Add(time.Duration(i)*time.Second), time.Millisecond, protocolError(fmt.Sprint(i)), false, upstreamPeer{})
	}
	latest := counter.snapshot(now.Add(time.Minute)).Details
	if len(latest.Recent) != 10 || latest.Recent[0].Reason != "13" || latest.Recent[9].Reason != "4" || first.Details.Recent[0].Reason != latest.TLSError || latest.LastSuccess != now.Unix() {
		t.Fatal(latest)
	}
	expired := counter.snapshot(now.Add(25 * time.Hour)).Details
	if expired.LastSuccess != 0 || expired.TLSError != "" || len(expired.Recent) != 0 {
		t.Fatal(expired)
	}
}

func TestUpstreamDetailsConcurrent(t *testing.T) {
	e, _, _ := localDoH(t, true)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("ok-%d.test.", i)
			if i%2 == 0 {
				name = "failed.test."
			}
			_, err := e.queryGroup(context.Background(), e.index.Load().upstreams["default"], question(name, dns.TypeA))
			if (err != nil) != (i%2 == 0) {
				t.Errorf("%s: %v", name, err)
			}
			_, _ = json.Marshal(e.UpstreamStats())
		}()
	}
	wg.Wait()
	row := e.UpstreamStats().Rows[1]
	if row.Requests != 32 || row.Failures != 16 || len(row.Details.Recent) != recentFailureLimit {
		t.Fatal(row)
	}
}
