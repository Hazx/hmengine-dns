// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/diagnostic"
	"hmengine-dns/backend/internal/model"
)

func scopedAnswer(t *testing.T, e *Engine, name string, typ uint16, src netip.Addr, until int64) *dns.Msg {
	t.Helper()
	var rec model.AccessReceipt
	m, _, _, _, err := e.ResolveAccess(t.Context(), question(name, typ), src, &rec)
	if err != nil || rec.Scope != 2 || rec.HardUntil != until || rec.CacheStamp == "" {
		t.Fatalf("%s %s 期限应为 %d，回执 %+v，应答 %v，错误 %v", name, dns.TypeToString[typ], until, rec, m, err)
	}
	if until > 0 && int64(TTL(m)) > until-time.Now().Unix()+1 {
		t.Fatalf("TTL 超过实际依赖期限 %s", m)
	}
	return m
}

func TestScopedAccessDeadlinesAndDiagnostics(t *testing.T) {
	now := time.Now().Unix()
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://127.0.0.1:1"}
	s.SourceDefault = "allow"
	s.SourceRules = []model.Policy{
		{ID: "mine", Match: "source", CIDR: "192.0.2.0/24", Action: "allow", ExpiresAt: now + 45},
		{ID: "other", Match: "source", CIDR: "203.0.113.0/24", Action: "refuse", ExpiresAt: now + 4},
	}
	s.Policies = []model.Policy{
		{ID: "other-type", Suffix: "host.test.", Match: "exact", Action: "refuse", Types: []string{"AAAA"}, ExpiresAt: now + 8},
		{ID: "other-name", Suffix: "other.test.", Match: "exact", Action: "allow", ExpiresAt: now + 9},
		{ID: "target", Suffix: "target.test.", Match: "exact", Action: "allow", ExpiresAt: now + 22},
	}
	s.Records = []model.Record{
		{ID: "r1", Name: "host.test.", Type: "A", Value: "192.0.2.1", TTL: 300},
		{ID: "r2", Name: "alias.test.", Type: "CNAME", Value: "target.test.", TTL: 300},
		{ID: "r3", Name: "target.test.", Type: "A", Value: "192.0.2.2", TTL: 300},
	}
	e := engine(t, s)
	defer e.Close()
	other := netip.MustParseAddr("198.51.100.10")
	if m := scopedAnswer(t, e, "host.test.", dns.TypeA, other, 0); TTL(m) != 300 {
		t.Fatal("其他网段、名称或类型的期限缩短了应答", m)
	}
	scopedAnswer(t, e, "host.test.", dns.TypeA, exampleSource, now+45)
	for _, typ := range []uint16{dns.TypeA, dns.TypeCNAME} {
		scopedAnswer(t, e, "alias.test.", typ, exampleSource, now+22)
	}
	for _, mode := range []string{"preview", "query"} {
		query := diagnostic.Request{Mode: mode, Items: []diagnostic.Question{traceItem(t, "alias.test.", dns.TypeA)}}
		rows, err := e.Diagnostics(t.Context(), query, exampleSource)
		m := new(dns.Msg)
		if err != nil || len(rows) != 1 || m.Unpack(rows[0].Wire) != nil || TTL(m) > 22 || TTL(m) < 15 {
			t.Fatalf("%s 诊断结果与依赖期限不一致 %v %v", mode, m, err)
		}
	}
}

func TestBlockExceptionChainDeadlines(t *testing.T) {
	now := time.Now().Unix()
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://127.0.0.1:1"}
	s.Blocks = []model.Block{
		{ID: "domain", Name: "*.test."},
		{ID: "blocked", Name: "deny.test.", ExpiresAt: now + 13},
		{ID: "a", Name: "a.test.", Action: "allow", ExpiresAt: now + 53},
		{ID: "b", Name: "b.test.", Action: "allow", ExpiresAt: now + 43},
		{ID: "c", Name: "c.test.", Action: "allow", ExpiresAt: now + 23},
	}
	s.Records = []model.Record{
		{ID: "a", Name: "a.test.", Type: "CNAME", Value: "b.test.", TTL: 300},
		{ID: "b", Name: "b.test.", Type: "CNAME", Value: "c.test.", TTL: 300},
		{ID: "c", Name: "c.test.", Type: "A", Value: "192.0.2.5", TTL: 300},
		{ID: "d", Name: "d.alias.", Type: "CNAME", Value: "deny.test.", TTL: 300},
	}
	e := engine(t, s)
	defer e.Close()
	if m := scopedAnswer(t, e, "a.test.", dns.TypeA, exampleSource, now+23); len(m.Answer) != 3 {
		t.Fatal("放行链未完整解析", m)
	}
	for _, name := range []string{"deny.test.", "d.alias."} {
		m := scopedAnswer(t, e, name, dns.TypeA, exampleSource, now+13)
		if m.Rcode != dns.RcodeNameError || len(m.Ns) != 1 || m.Ns[0].(*dns.SOA).Minttl > 13 {
			t.Fatal("屏蔽负应答期限错误", m)
		}
	}
}

func TestWildcardShadowDeadlines(t *testing.T) {
	now := time.Now().Unix()
	s := model.Default()
	s.Groups[0].Servers = []string{localExchange(t, "udp", func(q *dns.Msg) *dns.Msg {
		m := new(dns.Msg).SetReply(q)
		rr, _ := dns.NewRR(q.Question[0].Name + " 300 IN A 192.0.2.99")
		m.Answer = []dns.RR{rr}
		return m
	})}
	s.Zones = []model.Zone{{Name: "example."}}
	s.Views = []model.View{{Name: "office", CIDRs: []string{"192.0.2.0/24"}}}
	s.Records = []model.Record{
		{ID: "wild", Name: "*.example.", Type: "A", Value: "192.0.2.1", TTL: 300},
		{ID: "short", Name: "x.team.example.", Type: "TXT", Value: "short", TTL: 300, ExpiresAt: now + 11},
		{ID: "long", Name: "z.team.example.", Type: "TXT", Value: "long", TTL: 300, ExpiresAt: now + 19},
		{ID: "alias", Name: "alias.example.", Type: "CNAME", Value: "y.team.example.", TTL: 300},
		{ID: "wild2", Name: "*.external.", Type: "A", Value: "192.0.2.2", TTL: 300},
		{ID: "hide", Name: "app.external.", Type: "TXT", Value: "external", TTL: 300, ExpiresAt: now + 12},
		{ID: "default", Name: "app.example.", Type: "A", Value: "192.0.2.3", TTL: 300},
		{ID: "office", Name: "app.example.", View: "office", Type: "TXT", Value: "office", TTL: 300, ExpiresAt: now + 15},
	}
	e := engine(t, s)
	defer e.Close()
	for _, name := range []string{"y.team.example.", "alias.example."} {
		if m := scopedAnswer(t, e, name, dns.TypeA, exampleSource, now+19); m.Rcode != dns.RcodeNameError {
			t.Fatal("最近祖先应遮挡通配", m)
		}
	}
	if m := scopedAnswer(t, e, "team.example.", dns.TypeA, exampleSource, now+19); m.Rcode != 0 || len(m.Answer) != 0 {
		t.Fatal("空非终结点应为 NODATA", m)
	}
	if m := scopedAnswer(t, e, "app.external.", dns.TypeA, exampleSource, now+12); len(m.Answer) != 1 || m.Answer[0].(*dns.A).A.String() != "192.0.2.99" {
		t.Fatal("临时 TXT 应遮挡通配 A 并转发", m)
	}
	scopedAnswer(t, e, "app.example.", dns.TypeA, exampleSource, now+15)
	scopedAnswer(t, e, "app.example.", dns.TypeA, netip.MustParseAddr("198.51.100.1"), 0)
	for n, want := range map[string]string{"app.example.": "app.example.", "y.team.example.": "*.example.", "app.external.": "*.external."} {
		rows, ok := e.index.Load().lookupAt("office", n, now+19, nil)
		if !ok || len(rows) != 1 || rows[0].rr.Header().Name != want || rows[0].rr.Header().Rrtype != dns.TypeA {
			t.Fatalf("到期后 %s 没有恢复 %s", n, want)
		}
	}
}

func TestManualSOAExpiryAndDelta(t *testing.T) {
	now := time.Now().Unix()
	s := model.Default()
	s.Zones = []model.Zone{{Name: "example."}}
	s.Records = []model.Record{
		{ID: "a", Name: "example.", Type: "A", Value: "192.0.2.10", TTL: 300},
		{ID: "soa", Name: "example.", Type: "SOA", Value: "ns.example. admin.example. 1 3600 600 86400 60", TTL: 300, ExpiresAt: now + 21},
	}
	e := engine(t, s)
	defer e.Close()
	scopedAnswer(t, e, "example.", dns.TypeA, exampleSource, 0)
	scopedAnswer(t, e, "missing.example.", dns.TypeA, exampleSource, now+21)
	old := e.index.Load().CacheVersion
	s.Records = slices.Clone(s.Records)
	s.Records[1].Value = "ns.example. admin.example. 2 3600 600 86400 90"
	s.DNSRevision++
	e.Set(s)
	changes := e.Changes(old, e.index.Load().CacheVersion)
	if changes == nil || !slices.Contains(changes.Zones, "example.") {
		t.Fatalf("非首条 SOA 的修改须使区域负缓存失效 %+v", changes)
	}
}

func TestForwardRechecksChangedSource(t *testing.T) {
	s := model.Default()
	ready := make(chan *Engine, 1)
	var once sync.Once
	s.Groups[0].Servers = []string{localExchange(t, "udp", func(q *dns.Msg) *dns.Msg {
		once.Do(func() {
			e := <-ready
			next := e.State()
			next.DNSRevision++
			next.SourceDefault = "refuse"
			e.Set(next)
		})
		m := new(dns.Msg).SetReply(q)
		rr, _ := dns.NewRR("host.test. 300 IN A 192.0.2.99")
		m.Answer = []dns.RR{rr}
		return m
	})}
	e := engine(t, s)
	ready <- e
	defer e.Close()
	m := scopedAnswer(t, e, "host.test.", dns.TypeA, exampleSource, 0)
	if m.Rcode != dns.RcodeRefused || len(m.Answer) != 0 || e.Metrics.Requests.Load() != 1 {
		t.Fatal("回源中途撤销访问权限后仍下发了旧结果或重复计数", m)
	}
}

func TestScopeDeltaForClosestEncloser(t *testing.T) {
	s := model.Default()
	s.Records = []model.Record{{ID: "wild", Name: "*.example.", Type: "A", TTL: 300, Value: "192.0.2.1"}}
	e := engine(t, s)
	defer e.Close()
	from := e.index.Load().CacheVersion
	s.Records = append(slices.Clone(s.Records), model.Record{ID: "child", Name: "app.team.example.", Type: "A", TTL: 60, Value: "192.0.2.2", ExpiresAt: time.Now().Unix() + 600})
	for range 50 {
		s.DNSRevision++
		s.Records = slices.Clone(s.Records)
		s.Records[1].ExpiresAt++
		e.Set(s)
	}
	d := e.Changes(from, e.index.Load().CacheVersion)
	if d == nil || !slices.Contains(d.Zones, "team.example.") || slices.Contains(d.Zones, "example.") || len(d.Names) != 2 {
		t.Fatalf("应合并重复变更且仅失效被遮挡的通配范围 %+v", d)
	}
	from = d.To
	s.Records = append(slices.Clone(s.Records), model.Record{ID: "unrelated", Name: "host.external.", Type: "A", TTL: 60, Value: "192.0.2.3"})
	s.DNSRevision++
	e.Set(s)
	d = e.Changes(from, e.index.Load().CacheVersion)
	if d == nil || len(d.Zones) != 0 || !slices.Contains(d.Names, "external.") {
		t.Fatalf("无关名称不应引起区域失效 %+v", d)
	}
}

func TestScopedForceAndNegativeTTLs(t *testing.T) {
	now := time.Now().Unix()
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://127.0.0.1:1"}
	s.Records = []model.Record{
		{ID: "a", Name: "host.test.", Type: "A", Value: "192.0.2.10", TTL: 300},
		{ID: "force", Name: "host.test.", Type: "TXT", Value: "txt", ForceResolve: true, ExpiresAt: now + 20, TTL: 300},
	}
	e := engine(t, s)
	defer e.Close()
	m := scopedAnswer(t, e, "host.test.", dns.TypeA, exampleSource, 0)
	if TTL(m) != 300 {
		t.Fatal("强制解析不应缩短已有本地类型的 TTL", m)
	}
	scopedAnswer(t, e, "host.test.", dns.TypeAAAA, exampleSource, now+20)
	m = new(dns.Msg).SetReply(question("alias.example.", dns.TypeA))
	alias, _ := dns.NewRR("alias.example. 300 IN CNAME host.example.")
	soa, _ := dns.NewRR("example. 300 IN SOA ns.example. admin.example. 1 3600 600 86400 22")
	m.Answer = []dns.RR{alias}
	m.Ns = []dns.RR{soa}
	UniformTTL(m)
	if m.Ns[0].Header().Ttl != 22 {
		t.Fatal("别名指向 NODATA 时应对 SOA 采用负缓存 TTL", m)
	}
}
