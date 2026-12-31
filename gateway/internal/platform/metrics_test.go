// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import "testing"

func TestFineLatencyBuckets(t *testing.T) {
	for _, us := range []int64{2000000, 2100000, 2200000, 2300000, 2400000, 2500000, 2600000, 2700000, 2800000, 2900000, 3000000, 3100000} {
		var m Metrics
		m.observeMicros(us)
		s := m.Snapshot()
		if s["p95_ms_upper_bound"] != float64(us)/1000 || s["latency_buckets"].([]uint64)[7] != 1 {
			t.Fatal(us, s)
		}
	}
	var m Metrics
	m.observeMicros(3000001)
	if m.Snapshot()["p95_ms_upper_bound"] != float64(3100) {
		t.Fatal("bucket above 3s")
	}
}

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
