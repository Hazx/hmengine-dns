// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"fmt"
	"net/netip"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

// 直接构造不可变内存快照，覆盖超出管理提交大小的规模。所有业务查询均由本地权威区回答。
func benchState(n, views, forwards int) model.State {
	s := model.Default()
	s.Groups[0].Servers = []string{"udp://127.0.0.1:1"}
	s.Zones = []model.Zone{{Name: "test."}}
	s.Records = []model.Record{
		{ID: "a", Name: "a.test.", Type: "A", Value: "192.0.2.1", TTL: 60},
		{ID: "v6", Name: "a.test.", Type: "AAAA", Value: "2001:db8::1", TTL: 60},
		{ID: "alias", Name: "alias.test.", Type: "CNAME", Value: "mid.test.", TTL: 60},
		{ID: "mid", Name: "mid.test.", Type: "CNAME", Value: "a.test.", TTL: 60},
		{ID: "wild", Name: "*.wild.test.", Type: "A", Value: "192.0.2.3", TTL: 60},
	}
	for i := range n {
		id := fmt.Sprint(i)
		s.Records = append(s.Records, model.Record{ID: id, Name: "h" + id + ".test.", Type: "A", TTL: 60, Value: "192.0.2.10"})
		s.Blocks = append(s.Blocks, model.Block{ID: id, Name: "block" + id + ".test."})
	}
	for i := range views {
		s.Views = append(s.Views, model.View{Name: fmt.Sprintf("v%d", i), CIDRs: []string{fmt.Sprintf("10.%d.%d.0/24", i/256, i%256)}})
	}
	for i := range forwards {
		name := fmt.Sprintf("n%d.test.", i)
		s.Forwards = append(s.Forwards, model.Forward{Suffix: name, Group: "default"})
		s.Policies = append(s.Policies, model.Policy{ID: fmt.Sprint(i), Suffix: name, Match: "exact", Action: "refuse"})
	}
	return s
}
func BenchmarkEngineScale(b *testing.B) {
	for _, args := range [][3]int{{10000, 10, 100}, {10000, 100, 1000}, {100000, 1000, 10000}} {
		b.Run(fmt.Sprintf("rows%d-views%d-routing%d", args[0], args[1], args[2]), func(b *testing.B) {
			e := New()
			defer e.Close()
			e.Set(benchState(args[0], args[1], args[2]))
			if e.LoadError() != "" {
				b.Fatal(e.LoadError())
			}
			for _, tc := range []struct {
				name string
				t    uint16
			}{{"a.test.", 1}, {"a.test.", 28}, {"alias.test.", 1}, {"x.wild.test.", 1}, {"block0.test.", 1}, {"n0.test.", 1}} {
				b.Run(fmt.Sprintf("%s-%d", tc.name, tc.t), func(b *testing.B) {
					src := netip.MustParseAddr("10.0.1.3")
					q := question(tc.name, tc.t)
					b.ReportAllocs()
					b.ResetTimer()
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							if _, _, err := e.Resolve(b.Context(), q, src); err != nil {
								b.Error(err)
								return
							}
						}
					})
				})
			}
			b.Run("forward-match", func(b *testing.B) {
				idx := e.index.Load()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if idx.forwardGroup("x.n51.test.", "") != "default" {
						b.Fatal("转发异常")
					}
				}
			})
		})
	}
}
func TestEngineConcurrentWorkload(t *testing.T) {
	if testing.Short() {
		return
	}
	e := New()
	defer e.Close()
	s := benchState(1000, 10, 100)
	e.Set(s)
	if e.LoadError() != "" {
		t.Fatal(e.LoadError())
	}
	queries := []*dns.Msg{question("a.test.", 1), question("alias.test.", 1), question("x.wild.test.", 1), question("a.test.", 28)}
	src := netip.MustParseAddr("10.0.1.3")
	for _, n := range []int{100, 1000, 5000, 10000} {
		gate := make(chan struct{})
		var wg, ready sync.WaitGroup
		samples := make([]time.Duration, n)
		var failed atomic.Int32
		for i := range n {
			wg.Add(1)
			ready.Add(1)
			go func() {
				defer wg.Done()
				ready.Done()
				<-gate
				start := time.Now()
				m, _, err := e.Resolve(t.Context(), queries[i%len(queries)], src)
				samples[i] = time.Since(start)
				if err != nil || m == nil || m.Rcode != 0 || len(m.Answer) == 0 {
					failed.Add(1)
				}
			}()
		}
		ready.Wait()
		start := time.Now()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		close(gate)
		s.Revision++
		s.Records = append([]model.Record(nil), s.Records...)
		s.Records[0].Owner = fmt.Sprint(n)
		e.Set(s)
		wg.Wait()
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		t.Logf("burst=%d elapsed=%v p50=%v p95=%v p99=%v errors=%d goroutines=%d bytesPerQuery=%d gc=%d pauses_ns=%d", n, elapsed, samples[n/2], samples[n*95/100], samples[n*99/100], failed.Load(), runtime.NumGoroutine(), (after.TotalAlloc-before.TotalAlloc)/uint64(n), after.NumGC-before.NumGC, after.PauseTotalNs-before.PauseTotalNs)
		if failed.Load() != 0 {
			t.Fatal("并发重载影响解析")
		}
	}
}
