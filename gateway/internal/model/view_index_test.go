// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"fmt"
	"math/rand"
	"net/netip"
	"testing"
)

func TestViewPriorityMatchesOrderedPrefixes(t *testing.T) {
	r := rand.New(rand.NewSource(313))
	var views []View
	type rule struct {
		p    netip.Prefix
		name string
	}
	var all []rule
	for n := 0; n < 120; n++ {
		v := View{Name: fmt.Sprintf("site-%d", n)}
		for range 3 {
			var bytes [16]byte
			_, _ = r.Read(bytes[:])
			a := netip.AddrFrom16(bytes)
			if r.Intn(2) == 0 {
				a = netip.AddrFrom4([4]byte(bytes[:4]))
			}
			p := netip.PrefixFrom(a, 1+r.Intn(a.BitLen()))
			v.CIDRs = append(v.CIDRs, p.String())
			all = append(all, rule{p, v.Name})
		}
		views = append(views, v)
	}
	idx, err := CompileViews(views)
	if err != nil {
		t.Fatal(err)
	}
	for range 3000 {
		var bytes [16]byte
		_, _ = r.Read(bytes[:])
		for _, a := range []netip.Addr{netip.AddrFrom16(bytes), netip.AddrFrom4([4]byte(bytes[:4]))} {
			want := ""
			for _, entry := range all {
				if entry.p.Contains(a.Unmap()) {
					want = entry.name
					break
				}
			}
			if got := idx.Match(a); got != want {
				t.Fatal(a, want, got)
			}
		}
	}
	for _, ip := range []string{"::ffff:10.2.3.4", "10.2.3.4", "2001:db8:1::2"} {
		names := []View{{Name: "broad", CIDRs: []string{"0.0.0.0/0", "::/0"}}, {Name: "specific", CIDRs: []string{"10.2.0.0/16", "2001:db8:1::/48"}}}
		policy := BlockPolicy{Views: names, Rules: []BlockRule{{Name: "test.", View: "broad"}}}
		m, err := policy.Compile()
		if err != nil || m.View(netip.MustParseAddr(ip)) != "broad" {
			t.Fatal(ip, m, err)
		}
	}
}
func BenchmarkViewIndex(b *testing.B) {
	for _, n := range []int{10, 1000, 10000} {
		var views []View
		for i := 0; i < n; i++ {
			views = append(views, View{Name: fmt.Sprint(i), CIDRs: []string{fmt.Sprintf("10.%d.%d.0/24", i/256, i%256)}})
		}
		idx, err := CompileViews(views)
		if err != nil {
			b.Fatal(err)
		}
		target := netip.MustParsePrefix(views[n-1].CIDRs[0]).Addr()
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if idx.Match(target) != views[n-1].Name {
					b.Fatal("匹配失败")
				}
			}
		})
	}
}

func BenchmarkViewPriorScan(b *testing.B) {
	for _, size := range []int{10, 1000, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			var cidrs []string
			for i := 0; i < size; i++ {
				cidrs = append(cidrs, fmt.Sprintf("10.%d.%d.0/24", i/256, i%256))
			}
			target := netip.MustParsePrefix(cidrs[size-1]).Addr()
			b.ReportAllocs()
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				for _, s := range cidrs {
					p, _ := netip.ParsePrefix(s)
					if p.Contains(target.Unmap()) {
						break
					}
				}
			}
		})
	}
}
