// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import "testing"

func TestLatencyDetail(t *testing.T) {
	var m Metrics
	if m.Snapshot()["p95_ms_upper_bound"] != nil {
		t.Fatal("empty histogram")
	}
	for range 94 {
		m.observeMicros(50)
	}
	m.observeMicros(141000)
	for range 5 {
		m.observeMicros(12000000)
	}
	s := m.Snapshot()
	b := s["latency_buckets"].([]uint64)
	if len(b) != 8 || b[0] != 94 || b[6] != 1 || b[7] != 5 || s["p95_ms_upper_bound"] != float64(150) || s["p99_ms_upper_bound"] != nil {
		t.Fatal(s)
	}
}

func BenchmarkObserveParallel(b *testing.B) {
	var m Metrics
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			m.observeMicros(130000)
		}
	})
}
