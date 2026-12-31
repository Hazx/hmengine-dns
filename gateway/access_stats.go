// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
)

// 稀疏分钟桶有总量上限。统计只记录规则身份、动作与时间，不保存客户端或查询名称。
type accessKey struct {
	cluster, id string
	generation  uint64
}
type accessCounter struct {
	count uint64
	last  int64
}
type accessBucket struct {
	minute  int64
	rules   map[accessKey]accessCounter
	totals  map[string]map[string]uint64
	limited bool
}
type accessShard struct {
	sync.Mutex
	slots   map[int64]*accessBucket
	entries int
}
type accessStats struct {
	since  int64
	shards [32]accessShard
}

func (s *accessStats) count(cluster string, now int64, source, rule model.AccessMark, denied bool) {
	minute := now / 60
	key := source.ID + rule.ID
	var hash uint32
	for j := 0; j < len(key); j++ {
		hash = hash*31 + uint32(key[j])
	}
	h := &s.shards[hash%32]
	h.Lock()
	defer h.Unlock()
	if h.slots == nil {
		h.slots = map[int64]*accessBucket{}
	}
	pos := minute % 1440
	b := h.slots[pos]
	if b == nil || b.minute != minute {
		if b != nil {
			h.entries -= len(b.rules)
		}
		b = &accessBucket{minute: minute, rules: map[accessKey]accessCounter{}, totals: map[string]map[string]uint64{}}
		h.slots[pos] = b
	}
	totals := b.totals[cluster]
	if totals == nil {
		totals = map[string]uint64{}
		b.totals[cluster] = totals
	}
	totals["total"]++
	if denied {
		totals["source_refuse"]++
	} else if rule.Action != "" {
		totals[rule.Action]++
	}
	for _, hit := range []model.AccessMark{source, rule} {
		if hit.ID == "" {
			continue
		}
		id := accessKey{cluster, hit.ID, hit.Generation}
		x, ok := b.rules[id]
		if !ok {
			if h.entries >= 8192 {
				b.limited = true
				continue
			}
			h.entries++
		}
		x.count++
		x.last = max(x.last, now)
		b.rules[id] = x
	}
}

type policyCounter struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Hits       uint64 `json:"hits"`
	Last       int64  `json:"last"`
}

func (s *accessStats) report(cluster string, minutes int, target string, now int64) map[string]any {
	totals := map[string]uint64{}
	trend := map[int64]map[string]uint64{}
	rules := map[accessKey]*policyCounter{}
	limited := false
	end := now / 60
	start := end - int64(minutes) + 1
	width := max(1, int64(minutes)/60)
	for i := range s.shards {
		h := &s.shards[i]
		h.Lock()
		for _, b := range h.slots {
			if b.minute < start || b.minute > end {
				continue
			}
			if b.limited {
				limited = true
			}
			bucket := b.minute / width * width * 60
			if trend[bucket] == nil {
				trend[bucket] = map[string]uint64{}
			}
			for k, v := range b.totals[cluster] {
				totals[k] += v
				trend[bucket][k] += v
			}
			for id, entry := range b.rules {
				if id.cluster != cluster || target != "" && id.id != target {
					continue
				}
				item := rules[id]
				if item == nil {
					if len(rules) >= 20000 {
						limited = true
						continue
					}
					item = &policyCounter{ID: id.id, Generation: id.generation}
					rules[id] = item
				}
				item.Hits += entry.count
				item.Last = max(item.Last, entry.last)
				if target != "" {
					trend[bucket]["generation-"+strconv.FormatUint(id.generation, 10)] += entry.count
				}
			}
		}
		h.Unlock()
	}
	rows := make([]*policyCounter, 0, len(rules))
	for _, r := range rules {
		rows = append(rows, r)
	}
	return map[string]any{"schema": 1, "since": max(start*60, s.since), "now": now, "minutes": minutes, "limited": limited, "totals": totals, "rows": rows, "trend": trend}
}
func (g *Gateway) accessReport(w http.ResponseWriter, r *http.Request) {
	cluster := r.URL.Query().Get("cluster_id")
	minutes, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
	switch minutes {
	case 15, 30, 60, 180, 360, 720, 1440:
	default:
		minutes = 1440
	}
	var matched, online, pending bool
	var checked time.Time
	var snap *policySnapshot
	for _, h := range g.statuses() {
		if h.Cluster != cluster || cluster == "" {
			continue
		}
		matched = true
		if h.Healthy {
			online = true
		}
		if h.PolicyPending {
			pending = true
		}
		if checked.Before(h.Checked) {
			checked = h.Checked
		}
		if h.access != nil {
			snap = h.access
		}
	}
	summary := map[string]any{"schema": 1}
	if r.URL.Query().Get("sync") != "1" {
		summary = g.policyStats.report(cluster, minutes, r.URL.Query().Get("id"), time.Now().Unix())
	}
	summary["cluster_id"] = cluster
	summary["gateway"] = g.Config.Name
	summary["matched"] = matched
	summary["online"] = online
	summary["pending"] = pending
	summary["checked"] = checked.Unix()
	if snap != nil {
		summary["version"] = snap.applied
		summary["expected"] = snap.version
		summary["updated"] = snap.at
		summary["revision"] = snap.revision
		summary["failure"] = snap.failure
	}
	platform.JSON(w, 200, summary)
}
