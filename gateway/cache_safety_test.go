// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const cacheTestSecret = "cache-testing-internal-password"

var cachePeer = netip.MustParseAddr("192.0.2.71")

func newPairCache(t *testing.T) (*Gateway, *dns.Msg) {
	t.Helper()
	g, err := New(Config{InternalPassword: cacheTestSecret, Name: "gateway", Backends: []platform.Node{{Name: "alpha", URL: "http://127.0.0.1:1"}, {Name: "beta", URL: "http://127.0.0.1:2"}}, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range g.Config.Backends {
		g.health[i] = health{Name: n.Name, Cluster: "team", CacheSchema: 2, Version: "5:expiry", CacheVersion: "first", reportedBlockRevision: 5, acl: &queryACL{}}
	}
	return g, new(dns.Msg).SetQuestion("svc.example.", dns.TypeA)
}
func seedCache(t *testing.T, g *Gateway, q *dns.Msg, n int, addr string, age time.Duration, rec model.AccessReceipt) *cachedReply {
	t.Helper()
	h := g.health[n]
	ip := cachePeer
	key := h.Name + "/" + h.accessKey() + ip.String() + "/" + resolver.Key(q, "")
	m := new(dns.Msg).SetReply(q)
	row, e := dns.NewRR(q.Question[0].Name + " 60 IN A " + addr)
	if e != nil {
		t.Fatal(e)
	}
	m.Answer = []dns.RR{row}
	now := time.Now().Add(-age)
	rec.Scope = 2
	rec.CacheStamp = h.CacheVersion
	rec.Version = h.PolicyApplied
	g.Cache.publish(key, m, cacheEntry{now, now.Add(time.Minute), h.Name, q.Question[0].Name, "A", h.Version}, ip, h.clientView(ip), rec, g.prepareWrite(h, ip, q, m, rec, cacheGuard{}))
	v := g.Cache.peek(key)
	if v == nil {
		t.Fatal("未写入")
	}
	return v
}
func TestOutagePriorityAndSignedPeerChanges(t *testing.T) {
	g, q := newPairCache(t)
	old := seedCache(t, g, q, 0, "192.0.2.1", time.Hour, model.AccessReceipt{})
	fresh := seedCache(t, g, q, 1, "192.0.2.2", time.Second, model.AccessReceipt{})
	inspect := g.inspect(t.Context(), q, cachePeer)
	if inspect.Origin != "网关缓存" || inspect.Gateway.(*gatewayTrace).Backend != "beta" {
		t.Fatal(inspect)
	}
	got, e := g.Query(t.Context(), q, cachePeer.String())
	if e != nil || got.Answer[0].(*dns.A).A.String() != "192.0.2.2" || old.hits != 0 || fresh.hits != 1 {
		t.Fatal(got, e)
	}
	other := new(dns.Msg).SetQuestion("other.example.", dns.TypeA)
	seedCache(t, g, other, 0, "192.0.2.11", time.Hour, model.AccessReceipt{})
	h := &g.health[1]
	h.Healthy = true
	h.CacheVersion = "changed"
	h.Version = "6:expiry"
	h.reportedBlockRevision++
	g.reconcile(1, &model.CacheChange{From: "first", To: "changed", Names: []string{"svc.example."}})
	h.Healthy = false
	g.publishHealth()
	g.Cache.Clear("beta", "", "", "")
	if r, _ := g.Query(t.Context(), q, cachePeer.String()); r.Rcode != dns.RcodeServerFailure {
		t.Fatal("重新使用旧副本", r)
	}
	if r, e := g.Query(t.Context(), other, cachePeer.String()); e != nil || r.Answer[0].Header().Ttl != 30 {
		t.Fatal("不相关缓存被丢弃", r, e)
	}
	if got := g.cacheDetail(); got["miss_changed"] != uint64(1) || got["stale_misses"] != uint64(1) || got["hits"] != uint64(2) {
		t.Fatal(got)
	}
	h.Healthy = true
	h.reportedBlockRevision++
	h.Version = "7:expiry"
	h.CacheVersion = "again"
	g.reconcile(1, &model.CacheChange{From: "changed", To: "again", Names: []string{"third.example."}})
	if !g.health[0].superseded(old) || g.health[0].superseded(g.Cache.peek("alpha/"+cachePeer.String()+"/"+resolver.Key(other, ""))) {
		t.Fatal("离线期间多次变更未保留无关项")
	}
	if !h.rejectResponse(health{Version: "5:expiry", CacheVersion: "first"}, forwardedReply{version: "5:expiry", receipt: model.AccessReceipt{CacheStamp: "first"}}) {
		t.Fatal("接受已确认失效的回源")
	}
}
func TestCachedDeadlineAndPolicyScope(t *testing.T) {
	g, q := newPairCache(t)
	now := time.Now().Unix()
	rules := model.AccessSnapshot{Schema: 1, Default: "allow", Rules: []model.Policy{{ID: "unrelated", Suffix: "other.example.", Action: "allow", ExpiresAt: now - 3}}}
	install := func() {
		idx, e := rules.Compile()
		if e != nil {
			t.Fatal(e)
		}
		h := &g.health[0]
		h.PolicyVersion = rules.Version()
		h.assignAccess(&policySnapshot{index: idx, version: h.PolicyVersion, applied: h.PolicyVersion})
		g.publishHealth()
	}
	install()
	x := seedCache(t, g, q, 0, "192.0.2.4", time.Hour, model.AccessReceipt{Epoch: 0})
	if m, e := g.Query(t.Context(), q, cachePeer.String()); e != nil || m.Answer[0].Header().Ttl != 30 {
		t.Fatal(m, e)
	}
	rules.Rules = append(rules.Rules, model.Policy{ID: "new", Suffix: q.Question[0].Name, Action: "forward", Value: "corp"})
	install()
	if cacheState(x, g.health[0], time.Now()) != "changed" {
		t.Fatal("实际命中规则变更未失效")
	}
	m, _ := g.Query(t.Context(), q, cachePeer.String())
	if m.Rcode != dns.RcodeServerFailure {
		t.Fatal(m)
	}
	x = seedCache(t, g, q, 0, "192.0.2.3", time.Hour, model.AccessReceipt{Epoch: 1, HardUntil: now - 2})
	d := g.inspect(t.Context(), q, cachePeer)
	if d.Origin != "无可用后端" || !strings.Contains(strings.Join(d.Steps, ""), "业务有效期") || x.hits != 0 {
		t.Fatal(d)
	}
	if m, _ = g.Query(t.Context(), q, cachePeer.String()); m.Rcode != dns.RcodeServerFailure || x.hits != 0 {
		t.Fatal(m)
	}
	x = seedCache(t, g, q, 0, "192.0.2.3", time.Hour, model.AccessReceipt{Epoch: 1, HardUntil: now + 9})
	m, e := g.Query(t.Context(), q, cachePeer.String())
	if e != nil || m.Answer[0].Header().Ttl > 9 {
		t.Fatal(m, e)
	}
	g.health[0].pendingChange = compileChange(&model.CacheChange{From: "other", To: "first", Names: []string{x.Name}}, health{Cluster: "team", CacheVersion: "other"}, g.health[0], g.Cache.watermark())
	if d := g.inspect(t.Context(), q, cachePeer); d.Origin != "无可用后端" {
		t.Fatal(d)
	}
}
func TestBlockDeadlineAndAliasAccounting(t *testing.T) {
	g, q := newPairCache(t)
	deadline := time.Now().Unix() + 9
	set := func(rules ...model.BlockRule) {
		idx, e := (model.BlockPolicy{Rules: rules}).Compile()
		if e != nil {
			t.Fatal(e)
		}
		for n := range g.health {
			g.health[n].blocks = &blockSnapshot{index: idx}
		}
		g.publishHealth()
	}
	allowed := model.BlockRule{ID: "ok", Action: "allow", Name: q.Question[0].Name, ExpiresAt: deadline}
	set(allowed)
	x := seedCache(t, g, q, 0, "192.0.2.15", time.Second, model.AccessReceipt{})
	if m, e := g.Query(t.Context(), q, cachePeer.String()); e != nil || resolver.TTL(m) > 9 {
		t.Fatal(e, m)
	}
	set(model.BlockRule{ID: "deny", Action: "block", Name: q.Question[0].Name, ExpiresAt: deadline})
	if m, e := g.Query(t.Context(), q, cachePeer.String()); e != nil || m.Rcode != dns.RcodeNameError || m.Ns[0].(*dns.SOA).Minttl > 9 {
		t.Fatal(m, e)
	}
	m := new(dns.Msg).SetReply(q)
	for _, rr := range []string{"svc.example. 60 IN CNAME alias.example.", "alias.example. 60 IN A 192.0.2.15"} {
		r, _ := dns.NewRR(rr)
		m.Answer = append(m.Answer, r)
	}
	set(allowed, model.BlockRule{ID: "alias", Action: "block", Name: "alias.example.", ExpiresAt: deadline})
	g.Cache.putEngine(x.key, m, x.cacheEntry, x.source, x.view, x.receipt)
	x = g.Cache.peek(x.key)
	result, e := g.Query(t.Context(), q, cachePeer.String())
	if e != nil || result.Rcode != dns.RcodeNameError || resolver.TTL(result) > 9 || x.hits != 0 || g.Metrics.Hits.Load() != 1 {
		t.Fatal(result, x.hits, e)
	}
}
func TestGuardAndShortPrefetch(t *testing.T) {
	g, q := newPairCache(t)
	g.Config.Prefetch = 5 * time.Second
	now := time.Now()
	x := seedCache(t, g, q, 0, "192.0.2.10", time.Second, model.AccessReceipt{})
	x.Created = now
	x.Expires = now.Add(5 * time.Second)
	for range 2 {
		g.Cache.touch(x, now, false)
	}
	if g.due(x, now.Add(4900*time.Millisecond)) {
		t.Fatal("未到热点阈值")
	}
	g.Cache.touch(x, now, false)
	if g.due(x, now.Add(time.Second)) || !g.due(x, now.Add(4900*time.Millisecond)) {
		t.Fatal("短 TTL 刷新窗口不正确")
	}
	g.prefetchFailed(x)
	if g.due(x, now.Add(time.Second)) || x.nextRetry.Before(now.Add(2*time.Second)) {
		t.Fatal("退避未生效")
	}
	for range 40 {
		g.prefetchFailed(x)
	}
	if x.nextRetry.After(time.Now().Add(30 * time.Second)) {
		t.Fatal("重试超过上限")
	}
	guard := cacheGuard{guarded: true, original: x}
	y := seedCache(t, g, q, 0, "192.0.2.11", time.Second, model.AccessReceipt{})
	if g.Cache.publish(x.key, x.unpack(now, false), x.cacheEntry, x.source, x.view, x.receipt, guard) || g.Cache.peek(x.key) != y {
		t.Fatal("慢刷新覆盖了新值")
	}
	g.Cache.discardPrevious(x.key, guard)
	if g.Cache.peek(x.key) != y {
		t.Fatal("旧结果误删新值")
	}
	zero := y.unpack(now, false)
	zero.Answer[0].Header().Ttl = 0
	g.commitAnswer(q, y.source, 0, y.key, zero, y.Version, y.receipt, g.health[0], 0, cacheGuard{before: g.Cache.watermark()})
	if g.Cache.peek(y.key) != nil {
		t.Fatal("TTL 0 后旧值仍存在")
	}
	if g.Cache.publish(y.key, zero, y.cacheEntry, y.source, y.view, y.receipt, cacheGuard{original: y}) {
		t.Fatal("复活旧值")
	}
}

func TestShareForegroundRefreshAndReserveSlots(t *testing.T) {
	var requests atomic.Int64
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(platform.NewAuth(cacheTestSecret, nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if q.Unpack(raw) != nil {
			t.Error("invalid query")
			return
		}
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		m := new(dns.Msg).SetReply(q)
		a, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.22")
		m.Answer = []dns.RR{a}
		wire, _ := m.Pack()
		w.Header().Set("X-DNS-Version", "1")
		w.Header().Set("X-DNS-Cluster", "t")
		w.Write(wire)
	}))
	defer srv.Close()
	g, err := New(Config{Name: "gw", InternalPassword: cacheTestSecret, MaxInflight: 4, WaitPerKey: 8, WaitTotal: 12, HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}, Backends: []platform.Node{{Name: "a", URL: srv.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	g.health[0] = health{Name: "a", Cluster: "t", Healthy: true, Version: "1", acl: &queryACL{}}
	q := new(dns.Msg).SetQuestion("svc.example.", dns.TypeA)
	key := "a/" + cachePeer.String() + "/" + resolver.Key(q, "")
	done := make(chan error, 10)
	go func() {
		_, err := g.exchange(t.Context(), 0, q.Copy(), cachePeer.String(), key, g.health[0], true)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("超时")
	}
	for range 7 {
		go func() { _, err := g.Query(t.Context(), q.Copy(), cachePeer.String()); done <- err }()
	}
	deadline := time.Now().Add(time.Second)
	for g.counters.eligible.Load() < 7 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	m, e := g.Query(context.Background(), new(dns.Msg).SetQuestion("second.example.", dns.TypeA), cachePeer.String())
	close(release)
	for range 8 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if e != nil || m.Rcode != 0 || requests.Load() != 2 || g.engine.merged.Load() < 1 || len(g.slots) > 0 {
		t.Fatal(e, m, requests.Load())
	}
}

func TestSameRevisionHealthChangeAndZeroTTL(t *testing.T) {
	g, q := newPairCache(t)
	x := seedCache(t, g, q, 0, "192.0.2.10", time.Hour, model.AccessReceipt{})
	other := seedCache(t, g, new(dns.Msg).SetQuestion("other.example.", dns.TypeA), 0, "192.0.2.33", time.Hour, model.AccessReceipt{})
	h := &g.health[1]
	h.Healthy = true
	h.CacheVersion = "first:down"
	g.reconcile(1, &model.CacheChange{From: "first", To: h.CacheVersion, Names: []string{x.Name}})
	g.reconcile(1, nil)
	if !g.health[0].superseded(x) || g.health[0].superseded(other) {
		t.Fatal("相同修订的健康变更未准确传播")
	}
	h.CacheVersion = "first"
	g.reconcile(1, &model.CacheChange{From: "first:down", To: "first", Names: []string{x.Name}})
	if g.health[0].outdated() {
		t.Fatal("健康恢复后仍被隔离")
	}
	y := seedCache(t, g, q, 1, "192.0.2.12", time.Hour, model.AccessReceipt{})
	zero := y.unpack(time.Now(), true)
	zero.Answer[0].Header().Ttl = 0
	g.commitAnswer(q, y.source, 1, y.key, zero, y.Version, y.receipt, *h, 0, cacheGuard{before: g.Cache.watermark()})
	if g.Cache.peek(x.key) != nil || g.Cache.peek(y.key) != nil || g.Cache.peek(other.key) != other {
		t.Fatal("零 TTL 更新清理范围错误")
	}
}

func TestPrefetchConfigAndCeilings(t *testing.T) {
	g, _ := newPairCache(t)
	c := g.Config
	if c.PrefetchRatio != .1 || c.RetryMin != 2*time.Second || c.RetryMax != 30*time.Second || c.PrefetchMinHits != 3 || c.WaitTotal != 8192 || c.WaitPerKey != 256 {
		t.Fatal("旧配置的默认值不正确")
	}
	for _, change := range []func(*Config){
		func(v *Config) { v.PrefetchRatio = 1.2 },
		func(v *Config) { v.PrefetchMinHits = -1 },
		func(v *Config) { v.RetryMax = v.RetryMin / 2 },
		func(v *Config) { v.WaitTotal = -5 },
		func(v *Config) { v.WaitPerKey = 1 << 24 },
	} {
		v := c
		change(&v)
		if _, err := New(v); err == nil {
			t.Fatal("无效配置应被拒绝")
		}
	}
}
