// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"
)

type HTTPConfig struct {
	links        *Links
	Listen       string   `yaml:"listen"`
	Cert         string   `yaml:"cert"`
	Key          string   `yaml:"key"`
	AllowedCIDRs []string `yaml:"allowed_cidrs"`
}
type Node struct {
	ExpectedName string `yaml:"expected_name" json:"expected_name,omitempty"`
	Name         string `yaml:"name" json:"name"`
	URL          string `yaml:"url" json:"url"`
}

func Load(path string, v any) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if e = d.Decode(v); e != nil {
		return e
	}
	var extra any
	if e = d.Decode(&extra); e != io.EOF {
		return errors.New("配置只允许一个 YAML 文档")
	}
	return nil
}
func IP(remote string) netip.Addr {
	h, _, e := net.SplitHostPort(remote)
	if e != nil {
		h = remote
	}
	ip, _ := netip.ParseAddr(h)
	return ip.Unmap()
}
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func Error(w http.ResponseWriter, status int, e error) {
	JSON(w, status, map[string]string{"error": e.Error(), "error_code": protocolCode(status, e)})
}
func Decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	var extra any
	if e := d.Decode(&extra); e != io.EOF {
		return errors.New("请求必须是单个 JSON 文档")
	}
	return nil
}
func (c HTTPConfig) Validate() error {
	if c.Listen == "" {
		return errors.New("HTTP 监听地址为空")
	}
	if (c.Cert == "") != (c.Key == "") {
		return errors.New("TLS 证书和私钥必须同时配置")
	}
	for _, s := range c.AllowedCIDRs {
		if _, e := netip.ParsePrefix(s); e != nil {
			return e
		}
	}
	return nil
}
func Can(role, action string) bool {
	switch role {
	case "admin":
		return true
	case "operator":
		return action == "read" || action == "control"
	case "readonly":
		return action == "read"
	case "resolver":
		return action == "resolve"
	}
	return false
}
func Serve(c HTTPConfig, h http.Handler) (*http.Server, error) {
	var certificate tls.Certificate
	if c.Cert != "" {
		var err error
		certificate, err = tls.LoadX509KeyPair(c.Cert, c.Key)
		if err != nil {
			return nil, err
		}
	}
	ln, e := net.Listen("tcp", c.Listen)
	if e != nil {
		return nil, e
	}
	s := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	if c.Cert != "" {
		s.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}
		if c.links != nil {
			s.TLSConfig = c.links.inboundTLS(s.TLSConfig)
		}

	}
	go func() {
		var e error
		if c.Cert != "" {
			e = s.ServeTLS(ln, "", "")
		} else {
			e = s.Serve(ln)
		}
		if e != nil && e != http.ErrServerClosed {
			println(e.Error())
		}
	}()
	return s, nil
}

var processStart = time.Now()

// 每个请求只更新一个细分桶。读取时合并为原有八桶，兼容已有监控。
var latencyMicros = [...]int64{
	50, 100, 250, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000, 15000, 20000, 25000, 35000, 50000, 75000, 100000,
	125000, 150000, 175000, 200000, 225000, 250000, 275000, 300000, 350000, 400000, 450000, 500000,
	600000, 750000, 800000, 1000000, 1500000, 2000000,
	2100000, 2200000, 2300000, 2400000, 2500000, 2600000, 2700000, 2800000, 2900000, 3000000,
	3100000, 3200000, 3300000, 3400000, 3500000, 4000000, 4500000, 5000000, 10000000,
}

// Latency 按固定边界累计各类请求，使用与节点总延迟相同的桶。
type Latency [len(latencyMicros) + 1]atomic.Uint64

func (h *Latency) observeMicros(elapsed int64) {
	i := sort.Search(len(latencyMicros), func(i int) bool { return latencyMicros[i] >= elapsed })
	h[i].Add(1)
}
func (h *Latency) Observe(start time.Time)         { h.ObserveDuration(time.Since(start)) }
func (h *Latency) ObserveDuration(d time.Duration) { h.observeMicros(d.Microseconds()) }
func (h *Latency) Counts() []uint64 {
	values := make([]uint64, len(h))
	for i := range h {
		values[i] = h[i].Load()
	}
	return values
}

type Metrics struct {
	Requests  atomic.Uint64
	Errors    atomic.Uint64
	Forwarded atomic.Uint64
	Hits      atomic.Uint64
	Stale     atomic.Uint64
	Inflight  atomic.Int64
	buckets   Latency
	micros    atomic.Uint64
}

func (m *Metrics) Observe(start time.Time) {
	m.observeMicros(time.Since(start).Microseconds())
}
func (m *Metrics) observeMicros(elapsed int64) {
	m.micros.Add(uint64(elapsed))
	m.buckets.observeMicros(elapsed)
}
func (m *Metrics) Snapshot() map[string]any {
	bounds := []int64{1000, 5000, 10000, 25000, 50000, 100000, 500000}
	b := make([]uint64, len(bounds)+1)
	detail := make([]uint64, len(m.buckets))
	var n uint64
	j := 0
	for i := range detail {
		detail[i] = m.buckets[i].Load()
		n += detail[i]
		b[j] += detail[i]
		if j < len(bounds) && latencyMicros[i] == bounds[j] {
			j++
		}
	}
	q := func(p float64) any {
		var sum uint64
		for i, v := range detail {
			sum += v
			if n > 0 && float64(sum) >= float64(n)*p {
				if i == len(latencyMicros) {
					return nil
				}
				return float64(latencyMicros[i]) / 1000
			}
		}
		return nil
	}
	micros := m.micros.Load()
	var average float64
	if n > 0 {
		average = float64(micros) / float64(n) / 1000
	}
	return map[string]any{
		"requests": m.Requests.Load(), "errors": m.Errors.Load(), "forwarded": m.Forwarded.Load(),
		"cache_hits": m.Hits.Load(), "stale": m.Stale.Load(), "inflight": m.Inflight.Load(),
		"latency_buckets": b, "latency_upper_bounds_ms": []any{1, 5, 10, 25, 50, 100, 500, nil},
		"latency_counts": detail, "latency_bounds_us": latencyMicros,
		"duration_us": micros, "average_ms": average, "p95_ms_upper_bound": q(.95), "p99_ms_upper_bound": q(.99),
		"started_at": processStart, "uptime_seconds": int64(time.Since(processStart) / time.Second),
	}
}
