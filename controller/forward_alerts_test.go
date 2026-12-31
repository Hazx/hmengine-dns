// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

// 每轮输入为快速、普通慢、严重慢、快速失败、严重慢失败的完成数。
func forwardFixture(t *testing.T) (*Controller, func(int, int, int, int, int)) {
	t.Helper()
	c := new(Controller)
	if err := c.Config.latencyDefaults(); err != nil {
		t.Fatal(err)
	}
	src := pathSource{Path: "forward"}
	var counts, failed [6]float64
	step := func(fast, warn, slow, quickErr, slowErr int) {
		counts[0] += float64(fast + quickErr)
		counts[2] += float64(warn)
		counts[4] += float64(slow + slowErr)
		failed[0] += float64(quickErr)
		failed[4] += float64(slowErr)
		c.observePaths("g", map[pathSource]pathSample{src: {
			latencyHistogram: latencyHistogram{bounds: []float64{100, 2000, 2200, 2500, 2600}, counts: append([]float64(nil), counts[:]...)},
			failedCounts:     append([]float64(nil), failed[:]...),
		}}, &Sample{})
	}
	step(0, 0, 0, 0, 0)
	return c, step
}

func TestForwardSampleAndDebounce(t *testing.T) {
	c, step := forwardFixture(t)
	step(0, 0, 1, 0, 0)
	step(1, 0, 0, 0, 0)
	if len(c.events) != 0 {
		t.Fatal("one slow success", c.events)
	}
	step(0, 0, 9, 0, 0)
	step(0, 0, 9, 0, 0)
	if len(c.events) != 0 {
		t.Fatal("insufficient samples", c.events)
	}
	step(0, 0, 9, 0, 0)
	if len(c.events) != 1 || c.events[0]["kind"] != "forward_latency" {
		t.Fatal("ordinary", c.events)
	}
	step(0, 0, 10, 0, 0)
	step(0, 0, 9, 0, 0)
	step(0, 0, 10, 0, 0)
	if len(c.events) != 1 {
		t.Fatal("nonconsecutive critical", c.events)
	}
	step(0, 0, 0, 0, 0)
	step(0, 0, 10, 0, 0)
	if len(c.alerts) != 1 || len(c.events) != 2 || c.events[1]["kind"] != "forward_latency_critical" {
		t.Fatal("escalation", c.events)
	}
	step(1, 0, 0, 0, 0)
	step(0, 0, 0, 0, 0)
	if len(c.alerts) != 1 {
		t.Fatal("idle recovery")
	}
	step(1, 0, 0, 0, 0)
	if len(c.alerts) != 0 || len(c.events) != 3 || c.events[2]["kind"] != "forward_latency_critical_recovered" {
		t.Fatal("recovery", c.events)
	}
}

func TestForwardTrueSlowFailure(t *testing.T) {
	c, step := forwardFixture(t)
	// 同轮不同请求分别慢和失败，不能合并成一次严重失败。
	step(0, 0, 1, 1, 0)
	step(1, 0, 0, 0, 0)
	if len(c.alerts) != 0 {
		t.Fatal(c.alerts)
	}
	// 有一条真实失败超过严重阈值，即使 P95 落在正常区间也应立即告警。
	step(99, 0, 0, 0, 1)
	if len(c.events) != 1 {
		t.Fatal(c.events)
	}
	value := c.events[0]["value"].(forwardAlert)
	if *value.P95 != 100 || value.SlowFailures != 1 || value.Samples != 100 || value.CriticalMS != 2500 {
		t.Fatal(value)
	}
	step(0, 0, 0, 0, 1)
	if len(c.events) != 1 {
		t.Fatal("repeat", c.events)
	}
	c, step = forwardFixture(t)
	step(0, 0, 0, 0, 1)
	if len(c.alerts) != 1 {
		t.Fatal("one slow failure", c.alerts)
	}
}

func TestForwardTailAndBoundaries(t *testing.T) {
	c, step := forwardFixture(t)
	for range 4 {
		step(19, 0, 1, 0, 0)
	}
	if len(c.events) != 0 {
		t.Fatal("exactly five percent", c.events)
	}
	for range 3 {
		step(0, 1, 0, 0, 0)
	}
	if len(c.events) != 1 || c.events[0]["kind"] != "forward_latency" {
		t.Fatal(c.events)
	}
	c, step = forwardFixture(t)
	c.Config.ForwardCriticalConsecutive = 1
	c.Config.ForwardMinSamples = 1
	step(0, 0, 1, 0, 0)
	if len(c.alerts) != 1 {
		t.Fatal("configuration ignored")
	}
	if aboveLimit([]float64{2000, 3000}, []float64{0, 1, 0}, nil, 2500) != 0 {
		t.Fatal("ambiguous legacy bucket")
	}
	if aboveLimit([]float64{2000, 2500, 3000}, []float64{1, 1, 1, 1}, nil, 2500) != 2 {
		t.Fatal("upper boundary")
	}
}

func TestForwardIncidentEvidence(t *testing.T) {
	c := new(Controller)
	if err := c.Config.latencyDefaults(); err != nil {
		t.Fatal(err)
	}
	sample := func(v int) {
		t.Helper()
		payload := map[string]any{"latency_bounds_us": []int{2000000, 2500000, 3000000}, "latency_paths": []any{map[string]any{
			"path": "forward", "counts": []int{0, 0, v, 0}, "failed_counts": []int{0, 0, v, 0},
			"servfail_counts": map[string]any{"a": []int{0, 0, v, 0}, "b": []int{0, 0, v, 0}},
		}}}
		raw, _ := json.Marshal(payload)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		c.observePaths("g", readPaths(m), &Sample{})
	}
	sample(0)
	c.alert("older", "dns_error_rate", true, 1.)
	start := time.Now()
	c.alert("a", "dns_error_rate", true, 1.)
	c.alert("unrelated", "dns_error_rate", true, 1.)
	c.alert("g", "dns_error_rate", true, .1)
	sample(1)
	c.alert("b", "dns_error_rate", true, .5)
	c.linkForwardEvents(start)
	if len(c.incidents) != 4 || len(c.alerts) != 6 {
		t.Fatal(c.alerts, c.incidents)
	}
	recorder := httptest.NewRecorder()
	c.summaryResponse(recorder, httptest.NewRequest("GET", "/api/summary", nil), session{})
	var result struct {
		Alerts []activeAlert
		Events []map[string]any
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	id := result.Events[1]["incident"]
	if id == nil || len(result.Events) != 6 {
		t.Fatal(result)
	}
	for _, event := range result.Events {
		want := event["node"] != "unrelated" && event["node"] != "older"
		if (event["incident"] == id) != want {
			t.Fatal(event)
		}
	}
	for _, alert := range result.Alerts {
		if (alert.Incident == id) != (alert.Node != "unrelated" && alert.Node != "older") {
			t.Fatal(alert)
		}
	}
	for key := range c.alerts {
		c.setAlert(key, false, nil)
	}
	if len(c.incidents) != 0 {
		t.Fatal("incident retained")
	}
	related := 0
	for _, event := range c.events[6:] {
		if event["incident"] == id {
			related++
		}
	}
	if related != 4 {
		t.Fatal("recovery association", c.events)
	}
}
