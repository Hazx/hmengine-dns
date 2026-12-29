// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"slices"
	"time"
)

// 只保存每个节点上一次采集的细分直方图，不把它复制到整段历史中。
type latencyHistogram struct{ bounds, counts []float64 }

func readHistogram(m map[string]any) latencyHistogram {
	counts, ok := m["latency_counts"].([]any)
	bounds, _ := m["latency_bounds_us"].([]any)
	delete(m, "latency_counts")
	delete(m, "latency_bounds_us")
	scale := 0.001
	if !ok {
		counts, _ = m["latency_buckets"].([]any)
		bounds, _ = m["latency_upper_bounds_ms"].([]any)
		if len(bounds) > 0 && bounds[len(bounds)-1] == nil {
			bounds = bounds[:len(bounds)-1]
		}
		scale = 1
	}
	return decodeHistogram(bounds, counts, scale)
}
func decodeHistogram(bounds, counts []any, scale float64) latencyHistogram {
	if len(bounds) == 0 || len(bounds) > 128 || len(counts) != len(bounds)+1 {
		return latencyHistogram{}
	}
	h := latencyHistogram{make([]float64, len(bounds)), make([]float64, len(counts))}
	for i, b := range bounds {
		value, ok := b.(float64)
		if !ok || value <= 0 || (i > 0 && value*scale <= h.bounds[i-1]) {
			return latencyHistogram{}
		}
		h.bounds[i] = value * scale
	}
	for i, v := range counts {
		count, ok := v.(float64)
		if !ok || count < 0 {
			return latencyHistogram{}
		}
		h.counts[i] = count
	}
	return h
}
func (h latencyHistogram) percentile(prev latencyHistogram) (upper, overflow *float64) {
	total, ok := h.deltaCount(prev)
	if !ok || total == 0 {
		return nil, nil
	}
	return h.quantile(prev, total)
}
func (h latencyHistogram) deltaCount(prev latencyHistogram) (float64, bool) {
	if len(h.bounds) == 0 || !slices.Equal(h.bounds, prev.bounds) || len(h.counts) != len(prev.counts) {
		return 0, false
	}
	var total float64
	for i, v := range h.counts {
		if v < prev.counts[i] {
			return 0, false
		}
		total += v - prev.counts[i]
	}
	return total, true
}
func (h latencyHistogram) quantile(prev latencyHistogram, total float64) (upper, overflow *float64) {
	var sum float64
	for i, limit := range h.bounds {
		sum += h.counts[i] - prev.counts[i]
		if sum >= total*.95 {
			return &limit, nil
		}
	}
	limit := h.bounds[len(h.bounds)-1]
	return nil, &limit
}
func delta(s, prev Sample, key string) (float64, bool) {
	v, ok := s.Metrics[key].(float64)
	old, prior := prev.Metrics[key].(float64)
	return v - old, ok && prior && v >= old
}
func (c *Controller) measure(name string, s *Sample, hist []Sample, h latencyHistogram, paths map[pathSource]pathSample) {
	if c.histograms == nil {
		c.histograms = map[string]latencyHistogram{}
	}
	last := c.histograms[name]
	c.histograms[name] = h
	s.RateMissing = true
	s.ErrorRateMissing = true
	wrongIdentity := s.Error == "节点身份与纳管配置不一致"
	plannedOffline := false
	if s.Error != "" && !wrongIdentity {
		for i := len(hist) - 1; i >= 0; i-- {
			if hist[i].Error != "" || hist[i].Status == nil {
				continue
			}
			maintenance := haObject(hist[i].Status["maintenance"])
			until := haNumber(maintenance["until"])
			plannedOffline = hist[i].Status["paused"] == true && until > uint64(s.Time.Unix())
			break
		}
	}
	c.alert(name, "collect_error", s.Error != "" && !wrongIdentity && !plannedOffline, s.Error)
	c.alert(name, "planned_heartbeat/"+name, plannedOffline, nil)
	if s.Error == "" || wrongIdentity {
		c.alert(name, "ha_node_identity_critical", wrongIdentity, nil)
	}
	if s.Error != "" {
		return
	}
	if len(hist) > 0 {
		prev := hist[len(hist)-1]
		if prev.Status["master"] != nil && fmt.Sprint(prev.Status["master"]) != fmt.Sprint(s.Status["master"]) && s.Status["master"] != nil {
			c.event(name, "master_change", s.Status["master"])
		}
		span := s.Time.Sub(prev.Time)
		count, ok := delta(*s, prev, "requests")
		if ok && prev.Error == "" && span > 0 && (c.Config.Interval <= 0 || span < 2*c.Config.Interval) && fmt.Sprint(s.Metrics["started_at"]) == fmt.Sprint(prev.Metrics["started_at"]) {
			s.elapsed = span.Seconds()
			s.requests = count
			s.RateMissing = false
			s.QPS = count / s.elapsed
			if count > 0 {
				if failed, ok := delta(*s, prev, "errors"); ok && failed <= count {
					s.ErrorRateMissing = false
					s.ErrorRate = failed / count
				}
				if hits, ok := delta(*s, prev, "cache_hits"); ok && hits <= count && !c.isBackend(name) {
					v := 100 * hits / count
					s.HitPercent = &v
				}
			}
			s.P95, s.Overflow = h.percentile(last)
		}
	}
	if !s.RateMissing {
		c.alert(name, "dns_error_rate", s.ErrorRate > c.Config.ErrorThreshold, s.ErrorRate)
	}
	c.observePaths(name, paths, s)
	if backs, ok := s.Status["backends"].([]any); ok {
		healthy := false
		for _, raw := range backs {
			peer, _ := raw.(map[string]any)
			good, _ := peer["healthy"].(bool)
			target, _ := peer["name"].(string)
			healthy = healthy || good
			planned := !good && peer["reason"] == "计划维护"
			c.alert(name, "planned_heartbeat/"+target, planned, nil)
			c.haObserve(c.haObserver(name, "gateway"), name, "ha_identity_critical/"+target, haText(peer["identity_error"]) != "", nil)
			c.alert(name, "backend_unhealthy/"+target, !good && !planned, peer["error"])
		}
		c.alert(name, "stale_cache_mode", len(backs) > 0 && !healthy, "所有后端心跳不健康")
	}
	issue := s.Status["audit_error"]
	if issue == nil {
		issue = s.Status["audit_cleanup_error"]
	}
	c.alert(name, "audit_transfer", issue != nil, issue)
	c.alert(name, "storage_error", s.Status["storage_healthy"] == false, nil)
	if s.Error == "" && c.isBackend(name) {
		expiry, _ := s.Metrics["certificate_expiry"].(float64)
		c.alert(name, "engine_certificate", expiry > 0 && int64(expiry) <= s.Time.Unix()+int64(c.Config.CertWarnDays)*86400, int64(expiry))
		c.alert(name, "engine_index", s.Status["load_error"] != nil && s.Status["load_error"] != "", nil)
		service, _ := s.Status["service_health"].(map[string]any)
		down, _ := service["down"].(float64)
		failures, _ := service["failed"].(float64)
		c.alert(name, "engine_down", down > 0, down)
		c.alert(name, "engine_checks", service["leader"] != "" && failures > 0 && down == 0 && service["unauthorized"] == true, nil)
	}
	planned := s.Status["maintenance"] != nil && s.Status["paused"] == true
	c.alert(name, "maintenance", planned, nil)
	c.alert(name, "maintenance_error", s.Status["maintenance_error"] != nil && s.Status["maintenance_error"] != "", s.Status["maintenance_error"])
	c.alert(name, "paused", s.Status["paused"] == true && !planned, nil)
}

func (c *Controller) clusterAlerts() {
	var view synchronizationView
	if c.observedClusters == nil {
		c.observedClusters = make(map[string]string)
	}
	offline := make(map[string]bool)
	var sampled time.Time
	for _, node := range c.Config.Backends {
		samples := c.history[node.Name]
		if len(samples) == 0 {
			continue
		}
		s := samples[len(samples)-1]
		if sampled.Before(s.Time) {
			sampled = s.Time
		}
		c.haNodeAlert(node.Name, s)
		view.Nodes = append(view.Nodes, syncNode{Name: node.Name, Status: s.Status, Error: s.Error})
		if s.Error != "" {
			if id := c.observedClusters[node.Name]; id != "" {
				offline[id] = true
			}
			continue
		}
		if s.Status["mode"] == "pair" || s.Status["mode"] == "raft" {
			c.observedClusters[node.Name], _ = s.Status["cluster_id"].(string)
		} else {
			delete(c.observedClusters, node.Name)
		}
		ha, _ := s.Status["ha"].(map[string]any)
		if haModern(s.Status) {
			w := c.haObserver(node.Name, "node")
			c.haObserve(w, node.Name, "peer_offline", ha["connected"] == false || ha["sync"] == "offline", nil)
			c.haObserve(w, node.Name, "replication_conflict", ha["sync"] == "conflict", nil)
			c.haObserve(w, node.Name, "replication_error", ha["sync"] == "error" || haText(ha["replication_error"]) != "", nil)
			c.haObserve(w, node.Name, "replication_lag", ha["warning"] == true, ha["pending"])
		} else {
			c.alert(node.Name, "peer_offline", ha["connected"] == false || ha["sync"] == "offline", nil)
			c.alert(node.Name, "replication_conflict", ha["sync"] == "conflict", nil)
			c.alert(node.Name, "replication_error", ha["sync"] == "error", nil)
			pending, _ := ha["pending"].(float64)
			c.alert(node.Name, "replication_lag", pending > 0 || ha["sync"] == "syncing", pending)
		}
	}
	index := haStatusIndex(view.Nodes)
	for _, group := range groupSynchronization(view.Nodes) {
		if group.Mode != "pair" && group.Mode != "raft" {
			continue
		}
		delete(offline, group.ID)
		c.haGroupAlert(group, index, sampled)
	}
	for id := range offline {
		c.alert(id, "no_master", true, nil)
	}
}

type alertKey struct {
	Node   string     `json:"node"`
	Kind   string     `json:"kind"`
	Source pathSource `json:"source,omitzero"`
}
type activeAlert struct {
	alertKey
	Value    any    `json:"value,omitempty"`
	Incident string `json:"incident,omitempty"`
}

func (c *Controller) alert(node, kind string, on bool, value any) {
	c.setAlert(alertKey{Node: node, Kind: kind}, on, value)
}
func (c *Controller) setAlert(key alertKey, on bool, value any) {
	if c.alerts == nil {
		c.alerts = make(map[alertKey]any)
	}
	_, active := c.alerts[key]
	if on {
		if c.console.repeats == nil {
			c.console.repeats = map[alertKey]int{}
		}
		if !active {
			c.console.repeats[key] = 0
		}
		c.console.repeats[key]++
	} else {
		delete(c.console.repeats, key)
		delete(c.console.starts, key)
	}
	if on && !active {
		c.signalEvent(key, value)
		c.alertStart(key, c.events[len(c.events)-1]["time"].(time.Time))
	}
	if !on && active {
		recovery := key
		recovery.Kind += "_recovered"
		c.signalEvent(recovery, nil)
		if incident := c.incidents[key]; incident != "" {
			c.events[len(c.events)-1]["incident"] = incident
			delete(c.incidents, key)
		}
	}
	if on {
		c.alerts[key] = value
	} else {
		delete(c.alerts, key)
	}
}
