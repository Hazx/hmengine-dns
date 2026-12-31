// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"hmengine-dns/controller/internal/platform"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type commPoint struct {
	T         int64   `json:"t"`
	RetryRate float64 `json:"retries"`
	Rate      float64 `json:"rate"`
	Fails     float64 `json:"failed"`
	Rejected  float64 `json:"rejected"`
	P95       float64 `json:"p95"`
	Offset    float64 `json:"offset"`
	HasTime   bool    `json:"clock"`
	Missing   bool    `json:"missing"`
	Break     bool    `json:"break_before,omitempty"`
	elapsed   float64
}
type commTotals struct {
	at                                    time.Time
	requests, failed, rejected, transport uint64
	retries                               uint64
	boot                                  string
}
type commStreak struct {
	active    string
	candidate string
	samples   int
}
type commSeries struct {
	At        int64           `json:"at"`
	Component string          `json:"component"`
	Name      string          `json:"name"`
	Detail    map[string]any  `json:"detail,omitempty"`
	Forward   map[string]any  `json:"forward,omitempty"`
	Pair      map[string]any  `json:"pair,omitempty"`
	Raft      map[string]any  `json:"raft,omitempty"`
	Points    []commPoint     `json:"points,omitempty"`
	Stats     *nodeTrendStats `json:"stats,omitempty"`
	Error     string          `json:"error,omitempty"`
	Issues    []string        `json:"issues,omitempty"`
	previous  commTotals
	streaks   map[string]*commStreak
}

var rpcLabels = map[string]string{
	"rpc_reload": "证书热更新失败",
	"rpc_clock":  "节点时差偏大", "rpc_clock_risk": "节点时差接近认证时限", "rpc_clock_limit": "节点时差即将影响认证",
	"rpc_replay": "认证去重容量偏高", "rpc_auth": "认证拒绝增加", "rpc_transport": "组件连接失败", "rpc_cert": "内部证书即将到期", "rpc_identity": "对端身份未通过核对",
	"rpc_renew": "Raft 证书续期异常", "rpc_rotation": "旧密码轮换窗口即将结束", "rpc_tls": "内部证书或 TLS 异常",
}

func commLabel(kind string) string { return rpcLabels[strings.TrimSuffix(kind, "_critical")] }
func commNum(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case uint64:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}
func commData(m map[string]any, keys string) map[string]any {
	if m == nil {
		return nil
	}
	v := map[string]any{}
	for _, k := range strings.Fields(keys) {
		if x, ok := m[k]; ok {
			v[k] = x
		}
	}
	return v
}
func commMap(m map[string]any) map[string]any {
	// 本机采集器可能直接提供类型化切片；转成与远程采样一致的表示。
	raw, e := json.Marshal(m)
	if e != nil {
		return nil
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	return result
}
func (c *Controller) sampleCommunication(name string, at time.Time, full map[string]any, sample *Sample, problem string) {
	category := "controller"
	if sample == nil {
		full = commMap(full)
	} else {
		category = c.component(name)
	}
	cfg := c.Config.RPC
	frame := commSeries{At: at.UnixMilli(), Component: category, Name: name, Error: problem}
	if sample != nil {
		frame.Pair = commData(haObject(sample.Status["pair_security"]), "require_identity peer_instance pinned transfer_retries transfer_timeouts transfer_rate transfer_concurrency active_receivers active_senders")
		frame.Raft = commData(haObject(sample.Status["raft_security"]), "require_identity independent_trust trust_count signing_previous previous_until expires_at renew_at renewals renew_failed last_renew_error handshakes handshake_failures identity_failures legacy_handshakes previous_handshakes active_connections previous_connections")
		frame.Forward = haObject(sample.Metrics["backend_forward"])
	}
	point := commPoint{T: at.UnixMilli(), Missing: true}
	next := commTotals{at: at, boot: haText(full["boot_id"])}
	for _, forward := range frame.Forward {
		next.retries += haNumber(haObject(forward)["retried"])
	}
	if frame.Pair != nil {
		next.retries += haNumber(frame.Pair["transfer_retries"])
	}
	levels := map[string]string{}
	add := func(id string, critical bool) {
		if critical {
			levels[id] = id + "_critical"
		} else if levels[id] == "" {
			levels[id] = id
		}
	}
	checkCert := func(value any) {
		expires := int64(commNum(value))
		if expires > 0 && expires-at.Unix() <= int64(cfg.CertDays)*86400 {
			add("rpc_cert", expires <= at.Unix()+86400)
		}
	}
	if full != nil {
		frame.Detail = commData(full, "protocol_version minimum_version component name instance_id cluster_id boot_id mode require_tls mutual_tls reload_error rotation_enabled sign_previous rotation_expires cert_expires auth")
		checkCert(full["cert_expires"])
		if full["reload_error"] == true {
			add("rpc_reload", true)
		}
		if full["rotation_enabled"] == true && full["sign_previous"] == true && commNum(full["rotation_expires"]) > 0 && int64(commNum(full["rotation_expires"])) < at.Unix()+3600 {
			add("rpc_rotation", int64(commNum(full["rotation_expires"])) <= at.Unix()+300)
		}
		auth := haObject(full["auth"])
		next.rejected = haNumber(auth["rejected"])
		frame.Detail["auth"] = commData(auth, "accepted rejected failures previous occupancy capacity shard_percent pools")
		usage := commNum(auth["shard_percent"])
		if cap := commNum(auth["capacity"]); cap > 0 {
			usage = max(usage, commNum(auth["occupancy"])*100/cap)
		}
		if usage >= float64(cfg.ReplayWarning) {
			add("rpc_replay", usage >= float64(cfg.ReplayCritical))
		}
		if frame.Raft != nil {
			checkCert(frame.Raft["expires_at"])
			if haText(frame.Raft["last_renew_error"]) != "" {
				add("rpc_renew", true)
			}
		}
		links, _ := full["links"].([]any)
		safe := make([]map[string]any, 0, len(links))
		for _, raw := range links {
			row := haObject(raw)
			if row == nil {
				continue
			}
			safe = append(safe, commData(row, "target host component name instance_id cluster_id boot_id purpose protocol_version tls mutual_tls cert_expires time_offset_ms time_uncertainty_ms requests success failed sent_bytes received_bytes p50_ms p95_ms p99_ms active connections idle reused queue_ms handshake_ms old_key last_success last_failure last_error failures identity_verified"))
			next.requests += haNumber(row["requests"])
			next.failed += haNumber(row["failed"])
			for reason, n := range haObject(row["failures"]) {
				switch reason {
				case "NETWORK_ERROR", "TRANSPORT_ERROR", "DEADLINE_EXCEEDED", "RESPONSE_UNVERIFIED", "TLS_VERIFY", "PROTOCOL_INCOMPATIBLE", "CLOCK_SKEW", "CLUSTER_MISMATCH", "IDENTITY_MISMATCH", "AUTH_FAILED":
					next.transport += haNumber(n)
				}
			}
			checkCert(row["cert_expires"])
			point.P95 = max(point.P95, commNum(row["p95_ms"]))
			if row["time_offset_ms"] != nil && commNum(row["last_success"]) > 0 && at.Unix()-int64(commNum(row["last_success"])) <= max(60, int64(c.Config.Interval.Seconds()*3)) {
				point.HasTime = true
				offset := math.Abs(commNum(row["time_offset_ms"]))
				point.Offset = max(point.Offset, offset)
				minOffset := max(0, offset-math.Abs(commNum(row["time_uncertainty_ms"])))
				switch {
				case minOffset >= float64(cfg.ClockLimit.Milliseconds()):
					add("rpc_clock_limit", true)
				case minOffset >= float64(cfg.ClockCritical.Milliseconds()):
					add("rpc_clock_risk", true)
				case minOffset >= float64(cfg.ClockWarning.Milliseconds()):
					add("rpc_clock", false)
				}
			}
			if commNum(row["last_failure"]) > commNum(row["last_success"]) {
				reason := haText(row["last_error"])
				switch {
				case strings.Contains(reason, "IDENTITY") || strings.Contains(reason, "CLUSTER"):
					add("rpc_identity", true)
				case strings.Contains(reason, "TLS") || strings.Contains(reason, "CERT"):
					add("rpc_tls", true)
				}
			}
		}
		frame.Detail["links"] = safe
	}
	c.metricsMu.Lock()
	defer c.metricsMu.Unlock()
	if c.communications == nil {
		c.communications = map[string]*commSeries{}
	}
	prev := c.communications[name]
	frame.streaks = map[string]*commStreak{}
	if prev != nil {
		if prev.At >= frame.At {
			return
		}
		frame.streaks = prev.streaks
		frame.Points = prev.Points
		p := prev.previous
		if problem == "" && next.boot != "" && next.boot == p.boot && at.After(p.at) && next.requests >= p.requests && next.failed >= p.failed && next.rejected >= p.rejected {
			gap := at.Sub(p.at)
			if gap <= 3*c.Config.Interval {
				point.Missing = false
				point.elapsed = gap.Seconds()
				point.Rate = float64(next.requests-p.requests) / gap.Seconds()
				if next.retries >= p.retries {
					point.RetryRate = float64(next.retries-p.retries) / gap.Seconds()
				}
				point.Fails = float64(next.failed-p.failed) / gap.Seconds()
				point.Rejected = float64(next.rejected-p.rejected) / gap.Seconds()
				if point.Rejected > 0 {
					add("rpc_auth", false)
				}
				if next.transport > p.transport && next.transport-p.transport >= max(1, (next.requests-p.requests+9)/10) {
					add("rpc_transport", false)
				}
			}
		}
	}
	if problem == "" && full != nil {
		frame.previous = next
		if levels["rpc_clock_limit"] != "" {
			delete(levels, "rpc_clock")
			delete(levels, "rpc_clock_risk")
		} else if levels["rpc_clock_risk"] != "" {
			delete(levels, "rpc_clock")
		}
		c.updateCommAlerts(&frame, levels, point.HasTime)
	}
	frame.Points = append(frame.Points, point)
	// 保留节点级速率和延迟，链路与认证明细只保存最新样本。
	threshold := at.Add(-min(24*time.Hour, c.Config.Retention)).UnixMilli()
	for len(frame.Points) > 0 && (len(frame.Points) > 3600 || frame.Points[0].T < threshold) {
		frame.Points = frame.Points[1:]
	}
	for k, v := range c.alerts {
		if k.Node == name && commLabel(k.Kind) != "" {
			frame.Issues = append(frame.Issues, fmt.Sprint(v))
		}
	}
	sort.Strings(frame.Issues)
	c.communications[name] = &frame
}

func (c *Controller) updateCommAlerts(frame *commSeries, levels map[string]string, clockValid bool) {
	cfg := c.Config.RPC
	for id, title := range rpcLabels {
		s := frame.streaks[id]
		if s == nil {
			s = &commStreak{}
			frame.streaks[id] = s
			for _, k := range []string{id, id + "_critical"} {
				if _, ok := c.alerts[alertKey{Node: frame.Name, Kind: k}]; ok {
					s.active = k
				}
			}
		}
		if strings.HasPrefix(id, "rpc_clock") {
			if !clockValid {
				continue
			}
			if levels[id] == "" && (levels["rpc_clock"] != "" || levels["rpc_clock_limit"] != "" || levels["rpc_clock_risk"] != "") {
				if s.active != "" {
					key := alertKey{Node: frame.Name, Kind: s.active}
					c.endMonitoring(key)
					delete(c.alerts, key)
					delete(c.console.starts, key)
					delete(c.console.repeats, key)
					s.active = ""
				}
				s.samples = 0
				s.candidate = ""
				continue
			}
		}
		desired := levels[id]
		if desired != s.candidate {
			s.samples = 0
			s.candidate = desired
		}
		s.samples++
		threshold := cfg.AlertAfter
		if desired == "" {
			threshold = cfg.RecoverAfter
		}
		if strings.HasSuffix(desired, "_critical") {
			threshold = 1
		}
		if s.samples < threshold {
			continue
		}
		if s.active != "" && s.active != desired {
			c.alert(frame.Name, s.active, false, nil)
		}
		if desired != "" {
			c.alert(frame.Name, desired, true, title)
		}
		s.active = desired
	}
}

// 仅处理接口的副本。每秒速率按原始计数区间的时长加权，时差与延迟按有效样本平均。
func (s *commSeries) compactTrend(metric string, now, interval int64) {
	switch metric {
	case "rate", "failed", "rejected", "retries", "p95", "offset":
	default:
		metric = "rate"
	}
	points := make([]nodeReading, len(s.Points))
	for i, p := range s.Points {
		v := &points[i]
		v.at = p.T
		if p.Missing || metric == "offset" && !p.HasTime {
			continue
		}
		v.weight = p.elapsed
		if v.weight <= 0 {
			v.weight = 1
		}
		switch metric {
		case "rate":
			v.value = p.Rate
		case "failed":
			v.value = p.Fails
		case "rejected":
			v.value = p.Rejected
		case "retries":
			v.value = p.RetryRate
		case "p95":
			v.value, v.weight = p.P95, 1
		case "offset":
			v.value, v.weight = p.Offset, 1
		}
	}
	stats := summarizeNodeTrend(metric, points, now, interval)
	s.Stats = &stats
	rows := s.Points[:0]
	for i, p := range points {
		if p.keep {
			s.Points[i].Break = p.gap
			rows = append(rows, s.Points[i])
		}
	}
	s.Points = rows
}

func (c *Controller) communicationPage(w http.ResponseWriter, r *http.Request, s session) {
	name := r.URL.Query().Get("node")
	minutes, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
	if minutes <= 0 || minutes > 1440 {
		minutes = 60
	}
	if name != "" && name != c.Config.Name {
		if _, ok := c.node(name); !ok {
			http.Error(w, "请选择已纳管的节点", 400)
			return
		}
	}
	now := time.Now()
	cut := now.Add(-time.Duration(minutes) * time.Minute).UnixMilli()
	c.metricsMu.RLock()
	result := []commSeries{}
	for k, series := range c.communications {
		if name != "" && k != name {
			continue
		}
		copy := *series
		copy.Points = nil
		if name != "" {
			start := sort.Search(len(series.Points), func(i int) bool { return series.Points[i].T >= cut })
			copy.Points = slices.Clone(series.Points[start:])
		} else {
			copy.Detail = commData(series.Detail, "protocol_version minimum_version mode require_tls boot_id name")
			copy.Forward = nil
			copy.Pair = nil
			copy.Raft = nil
		}
		result = append(result, copy)
	}
	c.metricsMu.RUnlock()
	if name != "" && len(result) > 0 {
		result[0].compactTrend(r.URL.Query().Get("metric"), now.UnixMilli(), c.Config.Interval.Milliseconds())
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	platform.JSON(w, 200, map[string]any{"schema": 1, "nodes": result, "controller": c.Config.Name, "interval_ms": c.Config.Interval.Milliseconds(), "retention_ms": c.Config.Retention.Milliseconds(), "now": now.UnixMilli()})
}
