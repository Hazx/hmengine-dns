// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/controller/internal/platform"
)

func TestDiagnosticInputs(t *testing.T) {
	f := diagnosticForm{Mode: "preview", Nodes: []string{"a"}, Names: []string{"例子.test", "_ldap._tcp.example.test."}, Types: []string{"A", "aaaa"}, Sources: []string{"::ffff:192.0.2.1", "2001:db8::1"}, RD: true, EDNS: true, DO: true, Size: 1232}
	items, e := f.questions()
	if e != nil || len(items) != 8 {
		t.Fatal(items, e)
	}
	q, addr, e := items[0].Decode(netip.Addr{})
	if e != nil || addr.String() != "192.0.2.1" || !q.IsEdns0().Do() || !strings.HasPrefix(q.Question[0].Name, "xn--") {
		t.Fatal(q, addr, e)
	}
	for _, name := range []string{" ", "*.example.test", "http://x", "example..test"} {
		f.Names = []string{name}
		if _, e = f.questions(); e == nil {
			t.Fatal(name)
		}
	}
	f.Names = []string{"2001:db8::1", "192.0.2.1"}
	f.Types = []string{"PTR"}
	items, e = f.questions()
	if e != nil {
		t.Fatal(e)
	}
	for j, suffix := range []string{"ip6.arpa.", "in-addr.arpa."} {
		m, _, _ := items[j*2].Decode(netip.Addr{})
		if !strings.HasSuffix(m.Question[0].Name, suffix) {
			t.Fatal(m)
		}
	}
	f.Sources = []string{"127.0.0.1%eth0"}
	if _, e = f.questions(); e == nil {
		t.Fatal("非法来源")
	}
	f.Sources = make([]string, 51)
	if _, e = f.questions(); e == nil || !strings.Contains(e.Error(), "100") {
		t.Fatal(e)
	}
}
func TestDiagnosticLegacyAuditAndCapabilities(t *testing.T) {
	var queries atomic.Int32
	server := httptest.NewServer(platform.NewAuth("secret-backend-token-12345678", nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			platform.JSON(w, 200, map[string]any{"name": "backend-1"})
		case "/api/diagnose":
			queries.Add(1)
			if r.Header.Get("X-DNS-Client-IP") != "192.0.2.1" {
				t.Error("来源未传递")
			}
			b, _ := io.ReadAll(r.Body)
			q := new(dns.Msg)
			if q.Unpack(b) != nil {
				t.Error("查询报文错误")
				return
			}
			m := new(dns.Msg).SetReply(q)
			rr, _ := dns.NewRR("example.test. 60 IN SOA dns.test. admin.test. 1 2 3 4 30")
			m.Ns = []dns.RR{rr}
			raw, _ := m.Pack()
			_, _ = w.Write(raw)
		default:
			t.Error("旧节点不应收到新协议或推演查询")
		}
	}))
	defer server.Close()
	c := controller(t, "readonly", server.URL)
	if e := c.openJournal(filepath.Join(t.TempDir(), "events.db")); e != nil {
		t.Fatal(e)
	}
	defer c.journal.db.Close()
	h := c.Handler()
	call := func(path, body string, auth bool, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		if auth {
			r.AddCookie(&http.Cookie{Name: "hm_dns", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	req := `{"node":"backend-1","name":"private.example.test","type":"A","source":"192.0.2.1"}`
	call("/api/diagnose", req, false, 401)
	call("/api/diagnose", strings.Replace(req, "192.0.2.1", "invalid", 1), true, 400)
	preview := `{"mode":"preview","nodes":["backend-1"],"names":["private.example.test"],"types":["A"]}`
	call("/api/diagnostics", strings.Replace(preview, "backend-1", "elsewhere", 1), true, 400)
	if body := call("/api/diagnostics", preview, true, 200); !strings.Contains(body, "不支持") || queries.Load() != 0 {
		t.Fatal(body)
	}
	var row diagnosticRow
	body := call("/api/diagnose", req, true, 200)
	if json.Unmarshal([]byte(body), &row) != nil || !row.Legacy || row.Supported || row.NegativeTTL == nil || *row.NegativeTTL != 30 || !row.NoData {
		t.Fatal(body)
	}
	log, e := c.nodeLogs("backend-1", 1)
	raw, _ := json.Marshal(log)
	if e != nil || len(log) != 1 || log[0].Time < time.Now().Add(-time.Minute).UnixMilli() || log[0].Actor != "user" || log[0].Action != "diagnose" || strings.Contains(string(raw), "private.example") || queries.Load() != 1 {
		t.Fatal(log, e)
	}
}
