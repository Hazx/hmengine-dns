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
	Name string `yaml:"name" json:"name"`
	URL  string `yaml:"url" json:"url"`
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

type Metrics struct {
	Requests  atomic.Uint64
	Errors    atomic.Uint64
	Forwarded atomic.Uint64
	Hits      atomic.Uint64
	Stale     atomic.Uint64
	Inflight  atomic.Int64
	buckets   [8]atomic.Uint64
	micros    atomic.Uint64
}

func (m *Metrics) Observe(start time.Time) {
	elapsed := time.Since(start).Microseconds()
	m.micros.Add(uint64(elapsed))
	i := 0
	for i < 7 && elapsed > int64([]int{1, 5, 10, 25, 50, 100, 500}[i])*1000 {
		i++
	}
	m.buckets[i].Add(1)
}
func (m *Metrics) Snapshot() map[string]any {
	b := make([]uint64, 8)
	var n uint64
	for i := range b {
		b[i] = m.buckets[i].Load()
		n += b[i]
	}
	q := func(p float64) any {
		var s uint64
		for i, v := range b {
			s += v
			if n > 0 && float64(s) >= float64(n)*p {
				if i == 7 {
					return nil
				}
				return []int{1, 5, 10, 25, 50, 100, 500}[i]
			}
		}
		return 0
	}
	var average float64
	if n > 0 {
		average = float64(m.micros.Load()) / float64(n) / 1000
	}
	return map[string]any{"requests": m.Requests.Load(), "errors": m.Errors.Load(), "forwarded": m.Forwarded.Load(), "cache_hits": m.Hits.Load(), "stale": m.Stale.Load(), "inflight": m.Inflight.Load(), "latency_buckets": b, "latency_upper_bounds_ms": []any{1, 5, 10, 25, 50, 100, 500, nil}, "average_ms": average, "p95_ms_upper_bound": q(.95), "p99_ms_upper_bound": q(.99)}
}
