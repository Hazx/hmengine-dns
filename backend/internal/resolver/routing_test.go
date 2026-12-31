// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

func TestRoutingAliasIntoAuthority(t *testing.T) {
	up := testUDP(t)
	s := model.Default()
	s.Groups[0].Servers = []string{up.url}
	s.Zones = []model.Zone{{Name: "first.test."}, {Name: "second.test."}}
	s.Records = []model.Record{
		{ID: "1", Name: "alias.first.test.", Type: "CNAME", Value: "x.second.test."},
		{ID: "2", Name: "x.second.test.", Type: "CNAME", Value: "y.child.second.test."},
		{ID: "3", Name: "exists.first.test.", Type: "CNAME", Value: "exists.second.test."},
		{ID: "4", Name: "exists.second.test.", Type: "TXT", Value: "ok"},
	}
	e := engine(t, s)
	for _, tc := range []struct {
		name        string
		code, count int
	}{{"alias.first.test.", dns.RcodeNameError, 2}, {"exists.first.test.", dns.RcodeSuccess, 1}} {
		r, _, err := e.Resolve(context.Background(), question(tc.name, dns.TypeA), netip.MustParseAddr("127.0.0.1"))
		if err != nil || r.Rcode != tc.code || len(r.Answer) != tc.count || len(r.Ns) != 1 || r.Ns[0].Header().Name != "second.test." {
			t.Fatal(r, err)
		}
		m, err := e.RoutingMatch(s, tc.name, "A", "")
		if err != nil || m.(*routeMatch).Group != "" || !strings.Contains(strings.Join(m.(*routeMatch).Steps, " "), "权威区域 second.test.") {
			t.Fatal(m, err)
		}
	}
	if up.calls.Load() != 0 || e.Metrics.Requests.Load() != 2 {
		t.Fatal("跨区缺失项被错误转发或预览被计入真实流量")
	}
	if r := RecordRelations(s, s.Records[0], time.Now().Unix()); !strings.Contains(r.Result, "权威区域 second.test.") {
		t.Fatal(r.Result)
	}
}

func TestRoutingPreviewAndRealSelection(t *testing.T) {
	primary, office := testUDP(t), testUDP(t)
	s := model.Default()
	s.Groups = []model.Group{{Name: "default", Servers: []string{primary.url}}, {Name: "office", Servers: []string{office.url}}}
	s.Views = []model.View{{Name: "corp", CIDRs: []string{"192.0.2.0/24"}}}
	s.AllowedCIDRs = []string{"192.0.2.0/24"}
	s.Forwards = []model.Forward{{Suffix: "test.", Group: "office"}, {Suffix: "dev.test.", Group: "default"}, {Suffix: "dev.test.", Group: "office", View: "corp", ViewFirst: true}, {Suffix: "api.dev.test.", Group: "default", Disabled: true}}
	s.Policies = []model.Policy{{Suffix: "unsafe.test.", Action: "refuse"}}
	s.Records = []model.Record{{ID: "1", Name: "alias.test.", Type: "CNAME", Value: "api.dev.test."}, {ID: "2", Name: "local.test.", Type: "A", Value: "192.0.2.7", ForceResolve: true}}
	s.Blocks = []model.Block{{ID: "1", Name: "blocked.test."}}
	e := engine(t, s)
	ip := "192.0.2.11"
	match := func(state model.State, name, source string) *routeMatch {
		t.Helper()
		out, err := e.RoutingMatch(state, name, "AAAA", source)
		if err != nil {
			t.Fatal(err)
		}
		return out.(*routeMatch)
	}
	for _, tc := range []struct{ name, expect string }{
		{"blocked.test", "NXDOMAIN"}, {"unsafe.test", "REFUSED"}, {"local.test", "NODATA"},
	} {
		r := match(s, tc.name, ip)
		if r.Group != "" || !strings.Contains(r.Result, tc.expect) {
			t.Fatal(r)
		}
	}
	if out := match(s, "dev.test", "198.51.100.1"); !strings.Contains(out.Result, "REFUSED") {
		t.Fatal(out)
	}
	if out := match(s, "alias.test", ip); out.View != "corp" || out.Group != "office" || len(out.Candidates) != 3 || !out.Candidates[2].Selected {
		t.Fatal(out)
	}
	draft := s
	draft.Forwards = append([]model.Forward(nil), s.Forwards...)
	draft.Forwards[2].ViewFirst = false
	if out := match(draft, "alias.test", ip); out.Group != "default" || !out.Candidates[1].Selected {
		t.Fatal(out)
	}
	if e.Metrics.Requests.Load() != 0 || primary.calls.Load()+office.calls.Load() != 0 {
		t.Fatal("草稿预览触发真实解析")
	}
	_, _, err := e.Resolve(context.Background(), question("alias.test.", dns.TypeA), netip.MustParseAddr(ip))
	if err != nil || primary.calls.Load() != 0 || office.calls.Load() != 1 {
		t.Fatal("预览与实际转发不符", err)
	}
}

func TestRoutingDisabledAndReload(t *testing.T) {
	a, b, off := testUDP(t), testUDP(t), testUDP(t)
	group := model.Group{Name: "default", Servers: []string{a.url, off.url, b.url}, DisabledServers: []string{off.url},
		FallbackServers: []string{"https://off.test/dns-query"}, DisabledFallbackServers: []string{"https://off.test/dns-query"}}
	s := model.Default()
	s.Groups = []model.Group{group, {Name: "paused", Disabled: true, Servers: []string{"tls://pause.test:853"}}}
	e := engine(t, s)
	ctx := context.Background()
	sample := func() {
		t.Helper()
		if _, _, err := e.Resolve(ctx, question("internal.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1")); err != nil {
			t.Fatal(err)
		}
	}
	sample()
	s.Groups = append([]model.Group(nil), s.Groups...)
	s.Groups[0].ID = "group"
	s.Groups[0].Remark = "办公网"
	prev := e.index.Load()
	e.Set(s)
	sample()
	if prev.Version != e.index.Load().Version || prev.upstreams["default"] != e.index.Load().upstreams["default"] || len(prev.bootstrap.hosts) != 0 || a.calls.Load() != 1 || b.calls.Load() != 1 || off.calls.Load() != 0 {
		t.Fatal("停用筛选或重载轮询异常")
	}
	if len(e.MetricsSnapshot()["latency_paths"].([]any)) != 5 {
		t.Fatal("告警包含停用上游")
	}
	if got := e.RoutingStats(60, false).(routingReport); len(got.Rows) != 7 || !got.Rows[3].Disabled || !got.Rows[5].Disabled || !got.Rows[6].Disabled || got.Groups[0].Requests != 2 {
		t.Fatal(got)
	}
	if _, err := e.RoutingTest(ctx, "default", "primary", off.url, "internal.test", "A"); err == nil {
		t.Fatal("允许测试已停用地址")
	}
	if _, err := e.RoutingTest(ctx, "paused", "group", "", "internal.test", "A"); err == nil {
		t.Fatal("允许测试已停用组")
	}
	for _, tc := range []struct{ group, tier, address string }{
		{"default", "fallback", a.url}, {"paused", "primary", a.url}, {"default", "group", off.url}, {"", "bootstrap", a.url}, {"default", "arbitrary", a.url},
	} {
		if _, err := e.RoutingTest(ctx, tc.group, tc.tier, tc.address, "internal.test", "A"); err == nil {
			t.Fatal("未拒绝跨组或跨层请求", tc)
		}
	}
	if a.calls.Load() != 1 || off.calls.Load() != 0 {
		t.Fatal("非法请求触发网络访问")
	}
	if err := e.RefreshRoutingHost(ctx, "off.test"); err == nil {
		t.Fatal("允许手工刷新停用地址")
	}
}

func TestRoutingGroupTotalsAndSeparateTests(t *testing.T) {
	a, b, c := testUDP(t), testUDP(t), testUDP(t)
	a.mode.Store(1)
	b.mode.Store(1)
	s := model.Default()
	s.Groups[0].Servers = []string{a.url, b.url}
	s.Groups[0].FallbackServers = []string{c.url}
	e := engine(t, s)
	ctx := context.Background()
	src := netip.MustParseAddr("127.0.0.1")
	if _, err := e.RoutingTest(ctx, "default", "primary", "udp://127.0.0.1:1", "host.test", "A"); err == nil {
		t.Fatal("允许未配置服务器")
	}
	out, err := e.RoutingTest(ctx, "default", "group", "", "host.test", "A")
	if err != nil {
		t.Fatal(err)
	}
	probe := out.(*testReport)
	if !probe.Successful() || len(probe.Attempts) != 3 || probe.Attempts[0].Rcode != "SERVFAIL" || probe.Attempts[1].Reason == "" || probe.Attempts[2].Tier != "fallback" || probe.Rcode != "NOERROR" {
		t.Fatal(probe)
	}
	if _, _, _, _, err = e.DiagnoseDetailed(ctx, question("host.test.", dns.TypeA), src); err != nil {
		t.Fatal(err)
	}
	monitor := e.RoutingStats(15, false).(routingReport)
	if monitor.Groups[0].Requests != 0 || monitor.Rows[2].Requests != 0 || e.index.Load().upstreams["default"].primary.Load() != 0 || e.Metrics.Requests.Load() != 0 {
		t.Fatal("诊断影响了业务轮询或计数")
	}
	if _, _, err = e.Resolve(ctx, question("host.test.", dns.TypeA), src); err != nil {
		t.Fatal(err)
	}
	c.mode.Store(1)
	if _, _, err = e.Resolve(ctx, question("host.test.", dns.TypeA), src); err == nil {
		t.Fatal("两级失败应返回错误")
	}
	got := e.RoutingStats(15, true, monitor.Rows[2].ID).(routingReport)
	g := got.Groups[0]
	if g.Requests != 2 || g.Attempts != 6 || g.Retries != 4 || g.FallbackUses != 2 || g.Recovered != 1 || g.Failures != 1 || g.DurationUS == 0 {
		t.Fatal(g)
	}
	if len(got.Rows) != 1 || got.Rows[0].FailureCounts["SERVFAIL"] != 2 || len(got.Rows[0].Details.Recent) != 2 || got.Rows[0].Trend[0].Requests == 0 {
		t.Fatal(got)
	}
	e.UpstreamSlots = make(chan struct{}, 1)
	e.UpstreamSlots <- struct{}{}
	if _, _, err = e.Resolve(ctx, question("limit.test.", dns.TypeA), src); err == nil {
		t.Fatal("并发限制失效")
	}
	got = e.RoutingStats(15, false).(routingReport)
	if got.Pressure.Rejected != 1 || got.Pressure.Inflight != 1 || got.Pressure.Limit != 1 || got.Pressure.Peak != 1 || got.Groups[0].Requests != 2 {
		t.Fatal(got)
	}
}

func TestRoutingManualRefreshAndTLS(t *testing.T) {
	doh, client := testDoH(t)
	bootstrap := bootstrapServer(t, false)
	ctx := context.Background()
	s := model.Default()
	s.BootstrapDNS = model.BootstrapList{bootstrap.addr}
	s.Groups[0].Servers = []string{strings.Replace(doh.url, "127.0.0.1", "example.com", 1)}
	e := New()
	e.HTTP = client
	e.Set(s)
	if r := e.RoutingStats(15, false).(routingReport).Bootstrap[0]; r.Status != "idle" {
		t.Fatal(r)
	}
	if _, err := e.RoutingTest(ctx, "", "bootstrap", bootstrap.addr, "unauthorized.test.", "A"); err == nil {
		t.Fatal("引导不能测试未配置域名")
	}
	out, err := e.RoutingTest(ctx, "default", "primary", s.Groups[0].Servers[0], "ok.test.", "A")
	if err != nil {
		t.Fatal(err)
	}
	probe := out.(*testReport)
	if !probe.OK || len(probe.Attempts) != 1 || probe.Attempts[0].TLSExpiresAt <= time.Now().Unix() || probe.Attempts[0].Protocol == "" || probe.Attempts[0].IP != "127.0.0.1" {
		t.Fatal(probe)
	}
	if e.index.Load().bootstrap.next.Load() != 0 || e.RoutingStats(15, false).(routingReport).Bootstrap[0].Status != "idle" {
		t.Fatal("测试污染引导解析状态")
	}
	if err := e.RefreshRoutingHost(ctx, "example.com"); err != nil {
		t.Fatal(err)
	}
	report := e.RoutingStats(60, false).(routingReport)
	status := report.Bootstrap[0]
	if status.Status != "ok" || len(status.IPs) != 1 || status.Server != bootstrap.addr || status.LastSuccess == 0 || status.ExpiresAt <= time.Now().Unix() || report.Rows[0].Requests != 0 {
		t.Fatal(report)
	}
	if _, _, err = e.Resolve(ctx, question("ok.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	details := e.RoutingStats(60, true).(routingReport).Rows[1].Details
	if details.TLSExpiresAt <= time.Now().Unix() || details.TLSVerifiedAt == 0 {
		t.Fatal(details)
	}
	target := e.index.Load().bootstrap.hosts["example.com"]
	old := *target.answer.Load()
	old.expires = time.Now().Add(-time.Second)
	target.answer.Store(&old)
	bootstrap.fail.Store(true)
	if err := e.RefreshRoutingHost(ctx, "example.com"); err == nil {
		t.Fatal("引导刷新失败没有报告")
	}
	if stale := e.RoutingStats(15, false).(routingReport).Bootstrap[0]; !stale.Stale || stale.LastFailure == 0 || stale.Reason == "" || stale.Status != "stale" || stale.RetryAt == 0 {
		t.Fatal(stale)
	}
}

func TestRoutingWindowBoundsAndConcurrentSnapshot(t *testing.T) {
	var c upstreamCounter
	now := time.Now().Truncate(time.Minute)
	end := now.Unix() / 60
	c.record(now.Add(-15*time.Minute), time.Millisecond, nil, false, upstreamPeer{})
	c.record(now.Add(-14*time.Minute), time.Millisecond, nil, false, upstreamPeer{})
	c.record(now, time.Millisecond, context.DeadlineExceeded, false, upstreamPeer{networkTimes: networkTimes{stage: "connect"}})
	stats := c.readWindow(end-14, end, 1)
	if stats.Requests != 2 || stats.SuccessBuckets[0] != 1 || stats.Buckets[0] != 2 || stats.FailureCounts["连接超时"] != 1 || len(stats.Trend) != 2 || stats.Trend[0].Time != (end-14)*60 {
		t.Fatal(stats)
	}
	var wg sync.WaitGroup
	for n := 0; n < 6; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				c.record(now.Add(-time.Duration(j%2)*time.Minute), time.Millisecond, context.DeadlineExceeded, false, upstreamPeer{})
				got := c.readWindow(end-14, end, 1)
				if got.Requests != got.Failures+1 || got.SuccessBuckets[0] != 1 {
					t.Error(got)
					return
				}
				if _, err := json.Marshal(got); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if c.readWindow(end-14, end, 1).Requests != 602 {
		t.Fatal("并发计数丢失")
	}
}

func TestRoutingMergedWaiters(t *testing.T) {
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := &dns.Server{PacketConn: socket, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.WriteMsg(new(dns.Msg).SetReply(q))
	})}
	go server.ActivateAndServe()
	t.Cleanup(func() { server.Shutdown(); socket.Close() })
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://" + socket.LocalAddr().String()}
	e := engine(t, s)
	var wg sync.WaitGroup
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := e.Resolve(context.Background(), question("shared.test.", dns.TypeA), netip.MustParseAddr("127.0.0.1"))
			if err != nil {
				t.Error(err)
			}
		}()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("未收到本机测试请求")
	}
	for expires := time.Now().Add(500 * time.Millisecond); e.Metrics.Inflight.Load() < 8 && time.Now().Before(expires); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()
	r := e.RoutingStats(60, false).(routingReport)
	if r.Pressure.Merged == 0 || r.Pressure.Merged+r.Groups[0].Requests != 8 {
		t.Fatal(fmt.Sprint(r.Pressure), r.Groups)
	}
}

func TestRoutingInternationalAndServiceNames(t *testing.T) {
	suffix, err := model.RoutingSuffix("企业.测试")
	if err != nil {
		t.Fatal(err)
	}
	up := testUDP(t)
	s := model.Default()
	s.Groups = []model.Group{{Name: "default", Servers: []string{up.url}}, {Name: "corp", Servers: []string{up.url}}}
	s.Forwards = []model.Forward{{Suffix: suffix, Group: "corp"}}
	s.Zones = []model.Zone{{Name: "private." + suffix}}
	e := engine(t, s)
	for _, tc := range []struct{ name, typ, group string }{
		{"API.企业.测试", "A", "corp"}, {"_ldap._tcp.企业.测试", "SRV", "corp"}, {"missing.private.企业.测试", "AAAA", ""},
	} {
		out, err := e.RoutingMatch(s, tc.name, tc.typ, "")
		if err != nil {
			t.Fatal(err)
		}
		match := out.(*routeMatch)
		if !strings.HasSuffix(match.Name, suffix) || match.Group != tc.group || tc.group == "" && !strings.Contains(match.Result, "NXDOMAIN") {
			t.Fatal(match)
		}
	}
	for _, name := range []string{"", "https://not-an-address.test", "*.test", "not_ a_label"} {
		if _, err := e.RoutingMatch(s, name, "A", ""); err == nil {
			t.Fatalf("无效名称通过匹配 %q", name)
		}
	}
	if up.calls.Load() != 0 {
		t.Fatal("预览不应发送真实请求")
	}
}

func TestRoutingConcurrentReloadAndDiagnostics(t *testing.T) {
	up := testUDP(t)
	s := model.Default()
	s.Groups[0].Servers = []string{up.url}
	e := engine(t, s)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for worker := 0; worker < 6; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 8; j++ {
				name := fmt.Sprintf("app-%d-%d.test.", worker, j)
				switch worker {
				case 0:
					e.Set(s)
				case 1:
					if _, err := json.Marshal(e.RoutingStats(15, true)); err != nil {
						t.Error(err)
					}
					if _, err := e.RoutingMatch(s, name, "A", ""); err != nil {
						t.Error(err)
					}
				case 2:
					out, err := e.RoutingTest(context.Background(), "default", "primary", up.url, name, "A")
					if err != nil || !out.(*testReport).Successful() {
						t.Error(out, err)
					}
				default:
					if _, _, err := e.Resolve(context.Background(), question(name, dns.TypeA), netip.MustParseAddr("127.0.0.1")); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	r := e.RoutingStats(60, false).(routingReport)
	if r.Groups[0].Requests != 24 || r.Rows[2].Requests != 24 || up.calls.Load() != 32 || r.Pressure.Merged != 0 {
		t.Fatalf("并发测试计数错误 %+v，实际上游收到 %d", r.Groups[0], up.calls.Load())
	}
}
