// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"fmt"
	"net/netip"
	"testing"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

func BenchmarkCommonRecordLookup(b *testing.B) {
	for _, n := range []int{0, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := model.Default()
			s.Records = []model.Record{{ID: "r", Name: "app.test.", Value: "192.0.2.5", TTL: 300, Type: "A"}}
			for i := 0; i < n; i++ {
				s.CommonRecords = append(s.CommonRecords, model.CommonRecord{ID: fmt.Sprint(i), Type: "A", Value: "192.0.2.5"})
			}
			if n > 0 {
				s.Records[0].CommonRecordID = "0"
			}
			if err := model.Normalize(&s); err != nil {
				b.Fatal(err)
			}
			e := New()
			e.Set(s)
			if len(e.State().CommonRecords) > 0 {
				b.Fatal("解析索引包含常用记录目录")
			}
			q := new(dns.Msg)
			q.SetQuestion("app.test.", dns.TypeA)
			from := netip.MustParseAddr("127.0.0.1")
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m, _, err := e.Resolve(context.Background(), q, from)
				if err != nil || len(m.Answer) != 1 {
					b.Fatal(err)
				}
			}
		})
	}
}
