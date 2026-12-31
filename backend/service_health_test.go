// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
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
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

func TestServiceChecksAuthorizationAndThresholds(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.Path != "/ready" {
			t.Error("检查路径错误")
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	ap := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "http://"))
	o := model.RRSetOptions{Order: "rotate", Check: "http", Port: int(ap.Port()), Path: "/ready"}
	if e := o.Normalize(); e != nil {
		t.Fatal(e)
	}
	r := model.Record{ID: "a", Type: "A", Name: "www.example.", Value: ap.Addr().String(), RRSet: o}
	c := serviceConfig{}
	if c.probe(t.Context(), r) == "" || requests.Load() != 0 {
		t.Fatal("检查了未授权目标")
	}
	c.Targets = []string{ap.String()}
	if e := c.validate(); e != nil {
		t.Fatal(e)
	}
	if err := c.probe(t.Context(), r); err != "" || requests.Load() != 1 {
		t.Fatal(err)
	}
	p := serviceResult{}
	for i := 1; i <= 3; i++ {
		p = p.observe(o, "异常", time.Now())
		if p.Down != (i == 3) {
			t.Fatal(p)
		}
	}
	for i := 1; i <= 2; i++ {
		p = p.observe(o, "", time.Now())
		if p.Down != (i == 1) {
			t.Fatal(p)
		}
	}
	r.RRSet.Path = "//invalid.example/"
	if r.RRSet.Normalize() == nil {
		t.Fatal("接受外部路径")
	}
}
func TestRRSetPersistenceAndSignedHealth(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	cfg := baseConfig(t, "one")
	cfg.Checks.Targets = []string{listener.Addr().String()}
	b, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := *b.Store.State.Load()
	s.Records = []model.Record{{ID: "one", Name: "pool.test.", Type: "A", Value: "127.0.0.1", TTL: 10}}
	req := recordRequest{ID: "update-rrset", Actor: "user", Action: "rrset", Record: model.Record{ID: "one", RRSet: model.RRSetOptions{Check: "tcp", Port: port, Order: "rotate"}}}
	next, plan, err := recordPlan(s, req, time.Now().Unix())
	if err != nil || plan.Changed != 1 || next.Records[0].RRSet.Failures != 3 {
		b.Close()
		t.Fatal(err, plan)
	}
	if err = b.validateChecks(s, next); err != nil {
		b.Close()
		t.Fatal(err)
	}
	body, _ := json.Marshal(store.Command{ID: "set-initial", Actor: "user", Expected: s.Revision, State: next})
	rr := httptest.NewRecorder()
	b.putState(rr, httptest.NewRequest("PUT", "/api/state", strings.NewReader(string(body))))
	if rr.Code != 200 {
		b.Close()
		t.Fatal(rr.Code, rr.Body)
	}
	b.Close()
	b, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	reloaded := b.Store.State.Load()
	if len(reloaded.Records) != 1 || reloaded.Records[0].RRSet.Order != "rotate" {
		t.Fatal("记录集设置未保存")
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && b.sheet().Rows["one"].Checked == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if v := b.sheet().Rows["one"]; v.Error != "" || v.Checked == 0 {
		t.Fatal("健康检查未成功", v)
	}
	api := httptest.NewServer(b.Handler())
	defer api.Close()
	client := http.Client{Transport: platform.NewTransport(cfg.InternalPassword, nil)}
	response, e := client.Get(api.URL + "/api/engine/health")
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	var sh healthSheet
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&sh) != nil || sh.Rows["one"].Checked == 0 {
		t.Fatal(response.StatusCode)
	}
	q := new(dns.Msg).SetQuestion("pool.test.", dns.TypeA)
	b.Engine.ApplyHealth(b.Engine.Version(), map[string]bool{"one": true})
	m, _, err := b.Engine.Resolve(t.Context(), q, netip.MustParseAddr("127.0.0.1"))
	if err != nil || len(m.Answer) != 1 {
		t.Fatal("全部异常默认保持有效地址", err, m)
	}
}
