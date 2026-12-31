// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"testing"
	"time"

	"hmengine-dns/controller/internal/platform"
)

func TestWindowAggregatesBeforeQuantiles(t *testing.T) {
	c := &Controller{history: map[string][]Sample{}, Config: Config{Interval: 10 * time.Second, Retention: 6 * time.Hour,
		Gateways: []platform.Node{{Name: "gw-a"}, {Name: "gw-b"}}, Backends: []platform.Node{{Name: "a"}, {Name: "b"}}}}
	now := time.Now().Truncate(time.Minute).Add(40 * time.Second)
	src := pathSource{Path: "upstream", Address: "resolver.test", Protocol: "https", Tier: "primary"}
	for _, name := range []string{"gw-a", "gw-b", "a", "b"} {
		for i := 0; i < 2; i++ {
			count, slow, fail, us := 100., 0., 0., 100000.
			if name == "gw-b" || name == "b" {
				count, slow, fail, us = 2, 1, 1, 6000
			}
			if i == 0 {
				count, slow, fail, us = 0, 0, 0, 0
			}
			paths := map[pathSource]pathSample{}
			if c.isBackend(name) {
				paths[src] = pathSample{latencyHistogram: latencyHistogram{[]float64{1, 5}, []float64{count - slow - fail, slow, 0}}, timed: true, duration: us, failures: fail, failedCounts: []float64{0, fail, 0}}
			}
			hist := c.history[name]
			s := Sample{Status: map[string]any{"mode": "pair", "cluster_id": "local-test"}, Time: now.Add(time.Duration(i) * time.Second), Metrics: map[string]any{"requests": count, "errors": fail, "cache_hits": count / 2, "duration_us": us}}
			h := latencyHistogram{[]float64{1, 5}, []float64{count - slow - fail, slow + fail, 0}}
			last := c.histograms[name]
			c.measure(name, &s, hist, h, paths)
			c.recordMinute(name, s, hist, h, last)
			c.history[name] = append(hist, s)
		}
	}
	r, charts, minutes := c.windowStats(now.Add(-12*time.Hour), now.Add(2*time.Second), 600)
	if len(r.Upstreams) != 1 || len(minutes["a"]) != 1 {
		t.Fatal(r)
	}
	for _, v := range []*totals{&r.Clients, &r.Upstreams[0].totals} {
		if v.Requests != 102 || v.Failures != 1 || v.Completed != 102 || v.Average == nil || *v.Average != 106./102 || v.P95 == nil || *v.P95 != 1 {
			t.Fatalf("%+v", v)
		}
	}
	if r.Clients.Hits != 51 || charts["上游平均"].Current == nil || *charts["客户端 P95 上界"].Current != 1 {
		t.Fatal(r, charts)
	}
	// 不同管理对象共享相同地址时不得把一次失败归给另一个对象。
	for _, name := range []string{"a", "b"} {
		c.history[name][1].Status = map[string]any{"mode": "standalone"}
	}
	isolated, _, _ := c.windowStats(now.Add(-12*time.Hour), now.Add(2*time.Second), 600)
	if len(isolated.Upstreams) != 2 || isolated.Upstreams[0].Requests != 100 || isolated.Upstreams[1].Failures != 1 {
		t.Fatal(isolated.Upstreams)
	}
	// 已读快照不随下一次采样变化。
	c.recordMinute("gw-a", Sample{Time: now.Add(2 * time.Second), RateMissing: true}, nil, latencyHistogram{}, latencyHistogram{})
	c.recordMinute("gw-a", Sample{Time: now.Add(25 * time.Hour), RateMissing: true}, nil, latencyHistogram{}, latencyHistogram{})
	if len(c.rollups["gw-a"]) != 1 || r.Clients.Requests != 102 {
		t.Fatal(c.rollups)
	}
}
func TestWindowRejectsResetsAndSkipsBootstrap(t *testing.T) {
	c := &Controller{Config: Config{Backends: []platform.Node{{Name: "node"}}}, history: map[string][]Sample{}}
	now := time.Now()
	c.observePaths("node", map[pathSource]pathSample{{Path: "upstream", Tier: "bootstrap"}: {}}, &Sample{RateMissing: true})
	c.recordMinute("node", Sample{Time: now, RateMissing: true}, nil, latencyHistogram{}, latencyHistogram{})
	r, _, _ := c.windowStats(now.Add(-time.Hour), now, 100)
	if len(r.Upstreams) != 0 || r.Nodes["node"].Samples != 0 || r.Nodes["node"].Average != nil {
		t.Fatal(r)
	}
}

func TestOverviewSelectedWindowCoverage(t *testing.T) {
	cfg := Config{Interval: 10 * time.Second, Retention: 6 * time.Hour, Gateways: []platform.Node{{Name: "gw"}}, Backends: []platform.Node{{Name: "be"}}}
	c := &Controller{Config: cfg, history: map[string][]Sample{}}
	end := time.Now().Truncate(time.Minute).Add(42 * time.Second)
	sample := func(n string, off int, v float64, boot int, missing bool) {
		hist := c.history[n]
		metrics := map[string]any{"requests": v * 3, "started_at": boot}
		if !missing {
			metrics["blocked"] = v
			metrics["engine"] = map[string]any{"local": v, "authority": v * 2, "wildcard": v, "cname": v, "nxdomain": v, "nodata": float64(0)}
		}
		s := Sample{Time: end.Add(time.Duration(off) * time.Second), Metrics: metrics}
		c.measure(n, &s, hist, latencyHistogram{}, nil)
		c.recordMinute(n, s, hist, latencyHistogram{}, latencyHistogram{})
		c.history[n] = append(hist, s)
	}
	for _, n := range []string{"be", "gw"} {
		sample(n, -1810, 100, 1, false)
		sample(n, -1800, 110, 1, false)
		sample(n, -40, 120, 1, false)
		sample(n, -30, 125, 1, false)
		sample(n, -20, 140, 2, false)
		sample(n, -10, 140, 2, false)
		sample(n, 0, 143, 2, true)
	}
	for _, q := range []struct {
		span           time.Duration
		count, seconds float64
	}{{15 * time.Minute, 5, 20}, {time.Hour, 15, 30}, {24 * time.Hour, 15, 30}} {
		r, _, _ := c.windowStats(end.Add(-q.span), end, 600)
		e := r.Engine["be"]
		if len(r.Engine) != 1 || e.Seconds != q.seconds || e.Local != q.count || e.Authority != 2*q.count || e.NoData != 0 || r.Clients.Blocked != q.count || r.Clients.BlockedSeconds != q.seconds {
			t.Fatalf("%v %+v %+v", q, e, r.Clients)
		}
	}
	r, _, _ := c.windowStats(end.Add(-time.Hour), end, 600)
	sample("be", 3, 150, 2, false)
	sample("be", 5, 152, 2, false)
	if r.Engine["be"].Local != 15 {
		t.Fatal("历史快照被修改")
	}
}
