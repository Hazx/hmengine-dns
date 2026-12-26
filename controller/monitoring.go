package main

import (
	"fmt"
	"slices"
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
	if len(h.bounds) == 0 || !slices.Equal(h.bounds, prev.bounds) {
		return nil, nil
	}
	var total, sum float64
	for i, v := range h.counts {
		if v < prev.counts[i] {
			return nil, nil
		}
		total += v - prev.counts[i]
	}
	if total == 0 {
		return nil, nil
	}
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
func (c *Controller) measure(name string, s *Sample, hist []Sample, h latencyHistogram) {
	if c.histograms == nil {
		c.histograms = map[string]latencyHistogram{}
	}
	last := c.histograms[name]
	c.histograms[name] = h
	s.RateMissing = true
	s.ErrorRateMissing = true
	c.alert(name, "collect_error", s.Error != "", s.Error)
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
	c.updateLatency(name, s.P95, s.Overflow)
	if backs, ok := s.Status["backends"].([]any); ok {
		healthy := false
		for _, raw := range backs {
			peer, _ := raw.(map[string]any)
			good, _ := peer["healthy"].(bool)
			target, _ := peer["name"].(string)
			healthy = healthy || good
			c.alert(name, "backend_unhealthy/"+target, !good, peer["error"])
		}
		c.alert(name, "stale_cache_mode", len(backs) > 0 && !healthy, "所有后端心跳不健康")
	}
	c.alert(name, "audit_transfer", s.Status["audit_error"] != nil, s.Status["audit_error"])
	c.alert(name, "storage_error", s.Status["storage_healthy"] == false, nil)
	c.alert(name, "paused", s.Status["paused"] == true, nil)
}

type latencyState struct {
	high, normal int
	active       string
}

// 普通和严重告警共用一个状态。无有效样本时不推进触发或恢复计数。
func (c *Controller) updateLatency(node string, p95, overflow *float64) {
	if p95 == nil && overflow == nil {
		return
	}
	if c.latencyStates == nil {
		c.latencyStates = make(map[string]latencyState)
	}
	s := c.latencyStates[node]
	exceeds := func(threshold float64) bool {
		return p95 != nil && *p95 > threshold || overflow != nil && *overflow >= threshold
	}
	var value any = p95
	if overflow != nil {
		value = map[string]float64{"over_ms": *overflow}
	}
	if exceeds(c.Config.LatencyThreshold) {
		s.normal = 0
		s.high = min(s.high+1, c.Config.LatencyConsecutive)
		if exceeds(c.Config.LatencyCritical) {
			if s.active == "dns_latency" {
				delete(c.alerts, alertKey{node, s.active})
			}
			s.active = "dns_latency_critical"
		} else if s.active == "" && s.high >= c.Config.LatencyConsecutive {
			s.active = "dns_latency"
		}
		if s.active != "" && (s.active == "dns_latency" || exceeds(c.Config.LatencyCritical)) {
			c.alert(node, s.active, true, value)
		}
	} else {
		s.high = 0
		if s.active != "" {
			s.normal++
			if s.normal >= c.Config.LatencyRecovery {
				c.alert(node, s.active, false, nil)
				s = latencyState{}
			}
		}
	}
	c.latencyStates[node] = s
}

func (c *Controller) clusterAlerts() {
	var view synchronizationView
	if c.observedClusters == nil {
		c.observedClusters = make(map[string]string)
	}
	offline := make(map[string]bool)
	for _, node := range c.Config.Backends {
		samples := c.history[node.Name]
		if len(samples) == 0 {
			continue
		}
		s := samples[len(samples)-1]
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
		c.alert(node.Name, "peer_offline", ha["connected"] == false || ha["sync"] == "offline", nil)
		c.alert(node.Name, "replication_conflict", ha["sync"] == "conflict", nil)
		c.alert(node.Name, "replication_error", ha["sync"] == "error", nil)
		pending, _ := ha["pending"].(float64)
		c.alert(node.Name, "replication_lag", pending > 0 || ha["sync"] == "syncing", pending)
	}
	for _, group := range groupSynchronization(view.Nodes) {
		if group.Mode != "pair" && group.Mode != "raft" {
			continue
		}
		delete(offline, group.ID)
		// 主节点必须实际可写，不能把失联后临时接管的只读节点当作可写主节点。
		writable := 0
		for _, n := range view.Nodes {
			if n.Error != "" || !slices.Contains(group.Nodes, n.Name) {
				continue
			}
			ha, _ := n.Status["ha"].(map[string]any)
			if n.Status["master"] == n.Name && n.Status["storage_healthy"] != false && (group.Mode == "raft" || ha["read_only"] == false) {
				writable++
			}
		}
		c.alert(group.ID, "no_master", writable != 1, nil)
		c.alert(group.ID, "cluster_sync", group.State == "syncing", nil)
	}
	for id := range offline {
		c.alert(id, "no_master", true, nil)
	}
}

type alertKey struct {
	Node string `json:"node"`
	Kind string `json:"kind"`
}
type activeAlert struct {
	alertKey
	Value any `json:"value,omitempty"`
}

func (c *Controller) alert(node, kind string, on bool, value any) {
	if c.alerts == nil {
		c.alerts = make(map[alertKey]any)
	}
	key := alertKey{node, kind}
	_, active := c.alerts[key]
	if on && !active {
		c.event(node, kind, value)
	}
	if !on && active {
		c.event(node, kind+"_recovered", nil)
	}
	if on {
		c.alerts[key] = value
	} else {
		delete(c.alerts, key)
	}
}
