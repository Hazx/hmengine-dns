// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

func TestLocalAndUpstreamPaths(t *testing.T) {
	p, f := testUDP(t), testUDP(t)
	state := model.Default()
	state.Groups[0].Servers = []string{p.url}
	state.Groups[0].FallbackServers = []string{f.url}
	state.Records = []model.Record{
		{ID: "a", Name: "local.test.", Type: "A", Value: "192.0.2.22", TTL: 60, ForceResolve: true},
		{ID: "b", Name: "alias.test.", Type: "CNAME", Value: "remote.test.", TTL: 60},
	}
	e := engine(t, state)
	src := netip.MustParseAddr("127.0.0.1")
	for _, q := range []*dns.Msg{question("local.test.", dns.TypeA), question("local.test.", dns.TypeAAAA), question("alias.test.", dns.TypeA)} {
		if _, _, err := e.Resolve(context.Background(), q, src); err != nil {
			t.Fatal(err)
		}
	}
	p.mode.Store(1)
	if _, _, err := e.Resolve(context.Background(), question("fallback.test.", dns.TypeA), src); err != nil {
		t.Fatal(err)
	}
	e.Set(e.State())
	data, err := json.Marshal(e.MetricsSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	var metrics struct {
		Requests int `json:"requests"`
		Rows     []struct {
			Path, Tier, Protocol string
			Counts               []uint64
			Failures, Timeouts   int
		} `json:"latency_paths"`
	}
	if err = json.Unmarshal(data, &metrics); err != nil {
		t.Fatal(err)
	}
	totals := map[string]uint64{}
	for _, row := range metrics.Rows {
		for _, v := range row.Counts {
			totals[row.Path+row.Tier] += v
		}
		if row.Tier == "primary" && (row.Failures != 1 || row.Timeouts != 0 || row.Protocol != "udp") {
			t.Fatal(row)
		}
	}
	if metrics.Requests != 4 || totals["local"] != 2 || totals["upstreamprimary"] != 1 || totals["upstreamfallback"] != 1 || totals["upstreambootstrap"] != 0 {
		t.Fatal(totals)
	}
}

func TestUpstreamPathCountersDoNotRollOff(t *testing.T) {
	st := model.Default()
	st.Groups[0].Servers = []string{"https://resolver.test/dns-query?private=secret"}
	e := engine(t, st)
	idx := e.index.Load()
	c := idx.upstreams["default"].primaryStats[0]
	now := time.Now()
	c.record(now.Add(-25*time.Hour), 800*time.Millisecond, nil, false, upstreamPeer{})
	c.record(now, 801*time.Millisecond, nil, false, upstreamPeer{})
	c.record(now, time.Second, context.DeadlineExceeded, false, upstreamPeer{})
	if c.interval.DurationUS != 2601000 {
		t.Fatal("累计耗时没有包含失败请求")
	}
	for i, b := range upstreamBounds {
		if b == 1000 && c.interval.FailedCounts[i] != 1 {
			t.Fatal("超时请求未独立计入失败直方图")
		}
	}
	if c.snapshot(now).Requests != 2 || c.interval.Timeouts != 1 || c.interval.Failures != 1 {
		t.Fatal("window / lifetime counters")
	}
	var found bool
	for i, b := range upstreamBounds {
		if b == 800 {
			found = c.interval.Counts[i] == 1 && c.interval.Counts[i+1] == 1
		}
	}
	if !found {
		t.Fatal("800ms boundary or failed request included in success samples")
	}
	data, err := json.Marshal(e.MetricsSnapshot())
	if err != nil || strings.Contains(string(data), "private") || !strings.Contains(string(data), "resolver.test") {
		t.Fatal("endpoint labels", err)
	}
}
