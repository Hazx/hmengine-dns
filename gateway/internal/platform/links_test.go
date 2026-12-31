// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func localLink(t testing.TB, kind, name, key string, a AuthConfig, h HTTPConfig) *Links {
	t.Helper()
	cfg := LinkConfig{Authentication: a}
	l, e := OpenLinks(&cfg, &key, kind, name, "group", name+"-instance", &h)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(l.CloseIdleConnections)
	return l
}
func TestLinkPoolReservationAndExpiry(t *testing.T) {
	var table replayTable
	table.init(1024)
	now := time.Now()
	var id [32]byte
	for k := 0; k < table.pools[0].limit; k++ {
		id[5] = byte(k)
		if c := table.reserve("/api/resolve", id, now); c != "" {
			t.Fatal(k, c)
		}
	}
	id[5] = 200
	if c := table.reserve("/api/resolve", id, now.Add(60*time.Second)); c != "AUTH_CAPACITY" {
		t.Fatal(c)
	}
	for _, p := range []string{"/heartbeat", "/api/ha/sync", "/api/status"} {
		if c := table.reserve(p, id, now); c != "" {
			t.Fatal(c)
		}
		if c := table.reserve(p, id, now); c != "REPLAY_REJECTED" {
			t.Fatal(c)
		}
	}
	if table.describe()["shard_percent"].(int) != 100 {
		t.Fatal("容量超限未报告")
	}
	if c := table.reserve("/api/resolve", id, now.Add(61*time.Second)); c != "" {
		t.Fatal(c)
	}
	for i := 0; i < 100; i++ {
		for n := 0; n < 12; n++ {
			id[6] = byte(i)
			id[5] = byte(n)
			table.reserve("/api/resolve", id, now.Add(time.Duration(i+2)*61*time.Second))
		}
	}
	if table.pools[0].shards[0].n != 12 {
		t.Fatal("环形回收异常")
	}
}
func TestLinkConfigSecretsAndDeadlines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if e := os.WriteFile(path, []byte(authTestPassword+"\r\n"), 0600); e != nil {
		t.Fatal(e)
	}
	conf := LinkConfig{InternalPasswordFile: path}
	var key string
	if _, e := OpenLinks(&conf, &key, "controller", "local", "", "", &HTTPConfig{}); e != nil || key != authTestPassword {
		t.Fatal("读取密码文件失败", e)
	}
	if _, e := ResolveSecret(key, path); e == nil {
		t.Fatal("允许重复凭据")
	}
	for _, raw := range []string{"http://", "https://a:0", "http://a:65536", "https://a?x", "https://user@a", "http://host/path", "ftp://node", "http://a#ref"} {
		if ValidateEndpoint(raw) == nil {
			t.Fatal(raw)
		}
	}
	for _, a := range []AuthConfig{{Mode: "bad"}, {Mode: "enhanced"}, {ReplayMemory: "1MB"}, {ReplayCapacity: 1}, {SignPrevious: true}, {RotationEnabled: true}, {RequireTLS: true}, {RequireClientCert: true}, {ClientKey: path}} {
		if _, e := OpenLinks(&LinkConfig{Authentication: a}, &key, "gateway", "local", "", "", &HTTPConfig{}); e == nil {
			t.Fatal("非法配置被接受", a.Mode)
		}
	}
}
func TestLinkRoles(t *testing.T) {
	for _, v := range []struct {
		target, peer, method, path string
		allow                      bool
	}{
		{"backend", "gateway", "POST", "/api/resolve", true}, {"backend", "gateway", "GET", "/api/blocks", true}, {"backend", "gateway", "POST", "/api/control", false},
		{"backend", "controller", "POST", "/api/control", true}, {"backend", "controller", "POST", "/api/ha/probe", false}, {"backend", "backend", "POST", "/api/ha/probe", true},
		{"backend", "backend", "POST", "/api/records/apply", false}, {"backend", "backend", "GET", "/api/engine/health", true}, {"backend", "monitor", "GET", "/api/metrics", true},
		{"gateway", "monitor", "POST", "/api/cache/clear", false}, {"gateway", "controller", "POST", "/api/cache/clear", true}, {"gateway", "backend", "GET", "/api/status", false},
	} {
		if permitted(v.target, LinkIdentity{Component: v.peer}, httptest.NewRequest(v.method, v.path, nil)) != v.allow {
			t.Fatal(v)
		}
	}
}
func requestLink(l *Links, endpoint, path string) (int, []byte, error) {
	req, e := http.NewRequestWithContext(context.Background(), "GET", endpoint+path, nil)
	if e != nil {
		return 0, nil, e
	}
	Expect(req, "backend", "b", "group", "b-instance")
	resp, e := l.Transport().RoundTrip(req)
	if e != nil {
		return 0, nil, e
	}
	defer resp.Body.Close()
	raw, e := VerifiedBody(resp.Body, 8192)
	return resp.StatusCode, raw, e
}
func TestLinkRollAndLegacy(t *testing.T) {
	dir := t.TempDir()
	prev := filepath.Join(dir, "old")
	if e := os.WriteFile(prev, []byte(authTestPassword), 0600); e != nil {
		t.Fatal(e)
	}
	next := "new-local-password-for-transition"
	a := AuthConfig{RotationEnabled: true, PreviousPasswordFile: prev, SignPrevious: true, RotationStartedAt: time.Now().Add(-time.Minute).Format(time.RFC3339)}
	mixed := localLink(t, "backend", "b", next, a, HTTPConfig{})
	old := localLink(t, "gateway", "g", authTestPassword, AuthConfig{}, HTTPConfig{})
	fresh := localLink(t, "gateway", "g", next, AuthConfig{}, HTTPConfig{})
	h := func(w http.ResponseWriter, r *http.Request) {
		if from, ok := Caller(r); ok && from.Name != "g" {
			t.Error("caller")
		}
		JSON(w, 200, true)
	}
	server := httptest.NewServer(mixed.Auth(nil).Wrap(h))
	defer server.Close()
	for _, client := range []*Links{old, fresh} {
		status, _, e := requestLink(client, server.URL, "/heartbeat")
		if e != nil || status != 200 {
			t.Fatal(status, e)
		}
	}
	if mixed.runtime.auth.describe()["previous"] != uint64(1) {
		t.Fatal("旧凭据使用记录不符")
	}
	a.RotationStartedAt = time.Now().Add(-25 * time.Hour).Format(time.RFC3339)
	expired := localLink(t, "backend", "b", next, a, HTTPConfig{})
	if _, previous, use, _ := expired.Rotation(); previous != "" || use {
		t.Fatal("启动延长了旧凭据有效期")
	}
	newServer := httptest.NewServer(expired.Auth(nil).Wrap(h))
	defer newServer.Close()
	if _, _, e := requestLink(old, newServer.URL, "/heartbeat"); ErrorCode(e) != "RESPONSE_UNVERIFIED" {
		t.Fatal(e)
	}
	if code, _, e := requestLink(fresh, newServer.URL, "/heartbeat"); code != 200 || e != nil {
		t.Fatal(code, e)
	}
	legacy := httptest.NewServer(NewAuth(authTestPassword, nil).Wrap(h))
	defer legacy.Close()
	if code, _, e := requestLink(old, legacy.URL, "/heartbeat"); code != 200 || e != nil {
		t.Fatal(code, e)
	}
	required := localLink(t, "gateway", "g", authTestPassword, AuthConfig{RequireV2: true}, HTTPConfig{})
	if _, _, e := requestLink(required, legacy.URL, "/heartbeat"); ErrorCode(e) != "PROTOCOL_INCOMPATIBLE" {
		t.Fatal(e)
	}
	r, _ := http.NewRequest("GET", server.URL+"/heartbeat", nil)
	res, e := NewTransport(authTestPassword, nil).RoundTrip(r)
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	snap := old.Snapshot()
	raw, _ := json.Marshal(snap)
	if bytes.Contains(raw, []byte(authTestPassword)) || bytes.Contains(raw, []byte(next)) || bytes.Contains(raw, []byte(dir)) {
		t.Fatal("指标包含敏感内容")
	}
}
func TestLinkIdentityAndLimits(t *testing.T) {
	l := localLink(t, "backend", "b", authTestPassword, AuthConfig{}, HTTPConfig{})
	client := localLink(t, "controller", "ctl", authTestPassword, AuthConfig{}, HTTPConfig{})
	var executed atomic.Int32
	server := httptest.NewServer(l.Auth(nil).Wrap(func(w http.ResponseWriter, r *http.Request) {
		executed.Add(1)
		if _, ok := Caller(r); !ok {
			t.Error("缺少身份")
		}
		JSON(w, 200, true)
	}))
	defer server.Close()
	for _, want := range []LinkIdentity{{Component: "gateway"}, {Name: "different"}, {Cluster: "else"}, {Instance: "different"}} {
		r, _ := http.NewRequest("GET", server.URL+"/api/status", nil)
		Expect(r, want.Component, want.Name, want.Cluster, want.Instance)
		if _, e := client.Transport().RoundTrip(r); ErrorCode(e) != "IDENTITY_MISMATCH" && ErrorCode(e) != "CLUSTER_MISMATCH" {
			t.Fatal(want, e)
		}
	}
	if executed.Load() != 0 {
		t.Fatal("不匹配的目标身份进入了业务处理")
	}
	r, _ := http.NewRequest("POST", server.URL+"/api/resolve", strings.NewReader(strings.Repeat("a", 65536)))
	if _, e := client.Transport().RoundTrip(r); e == nil {
		t.Fatal("未限制 DNS 报文")
	}
	if status, _, e := requestLink(client, server.URL, "/api/status"); status != 200 || e != nil {
		t.Fatal(e)
	}
	stats := client.Snapshot()["links"].([]map[string]any)
	if len(stats) != 2 || stats[0]["time_uncertainty_ms"] == nil {
		t.Fatal(stats)
	}
	if l.pool("heartbeat", LinkIdentity{}) == l.pool("resolve", LinkIdentity{}) {
		t.Fatal("共用控制池")
	}
}

type linkCA struct {
	root      *x509.Certificate
	key       ed25519.PrivateKey
	file, dir string
}

func makeCA(t *testing.T) *linkCA {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: "Local testing"}, SerialNumber: big.NewInt(7), IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ca.pem")
	if err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &linkCA{root, key, path, dir}
}
func (c *linkCA) issue(t *testing.T, kind, name string, serial int64) (AuthConfig, HTTPConfig) {
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	id, _ := url.Parse("spiffe://hmengine-dns/" + kind + "/" + name)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), KeyUsage: x509.KeyUsageDigitalSignature, URIs: []*url.URL{id}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(40 * time.Minute)}
	der, e := x509.CreateCertificate(rand.Reader, leaf, c.root, pub, c.key)
	if e != nil {
		t.Fatal(e)
	}
	priv, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	a := AuthConfig{Mode: "enhanced", CAFile: c.file, ClientCert: filepath.Join(c.dir, name+".crt"), ClientKey: filepath.Join(c.dir, name+".key")}
	if e = os.WriteFile(a.ClientCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(a.ClientKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}), 0600); e != nil {
		t.Fatal(e)
	}
	return a, HTTPConfig{Cert: a.ClientCert, Key: a.ClientKey}
}
func TestLinkMutualTLS(t *testing.T) {
	ca := makeCA(t)
	a, h := ca.issue(t, "backend", "b", 9)
	b := localLink(t, "backend", "b", authTestPassword, a, h)
	g, gh := ca.issue(t, "gateway", "g", 10)
	gateway := localLink(t, "gateway", "g", authTestPassword, g, gh)
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(b.Auth(nil).Wrap(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); JSON(w, 200, true) }))
	srv.TLS = b.inboundTLS(&tls.Config{Certificates: []tls.Certificate{*b.trust().server}, MinVersion: tls.VersionTLS12})
	srv.StartTLS()
	defer srv.Close()
	status, _, err := requestLink(gateway, srv.URL, "/heartbeat")
	if status != 200 || err != nil {
		t.Fatal(status, err)
	}
	status, body, err := requestLink(gateway, srv.URL, "/api/control")
	if err != nil || status != 403 || hits.Load() != 1 {
		t.Fatal(status, err, string(body))
	}
	if _, _, err = requestLink(gateway, "http://127.0.0.1:1", "/heartbeat"); ErrorCode(err) != "TLS_REQUIRED" {
		t.Fatal(err)
	}
	r, _ := http.NewRequest("GET", srv.URL+"/heartbeat", nil)
	Expect(r, "backend", "wrong", "", "")
	if _, err = gateway.Transport().RoundTrip(r); err == nil || hits.Load() != 1 {
		t.Fatal("目标不符")
	}
	if err = os.WriteFile(h.Cert, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	b.runtime.certs.due.Store(1)
	if b.trust().server.Leaf.SerialNumber.Int64() != 9 || !b.runtime.certs.failed.Load() {
		t.Fatal("未保留有效证书")
	}
	ca.issue(t, "backend", "b", 11)
	b.runtime.certs.due.Store(1)
	if b.trust().server.Leaf.SerialNumber.Int64() != 11 || b.runtime.certs.failed.Load() {
		t.Fatal("证书未轮换")
	}
	gateway.CloseIdleConnections()
	if code, _, err := requestLink(gateway, srv.URL, "/heartbeat"); code != 200 || err != nil {
		t.Fatal(err)
	}
}
func BenchmarkSignedHTTP(b *testing.B) {
	for _, parallel := range []int{1, 8} {
		for _, v2 := range []bool{false, true} {
			b.Run(fmt.Sprintf("HTTP%d-pool%d", map[bool]int{false: 1, true: 2}[v2], parallel), func(b *testing.B) {
				handler := NewAuth(authTestPassword, nil).Wrap(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "local") })
				s := httptest.NewUnstartedServer(handler)
				s.EnableHTTP2 = v2
				s.StartTLS()
				defer s.Close()
				roots := x509.NewCertPool()
				roots.AddCert(s.Certificate())
				tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: v2, MaxConnsPerHost: parallel, MaxIdleConnsPerHost: parallel}
				client := NewTransport(authTestPassword, tr)
				defer tr.CloseIdleConnections()
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						req, _ := http.NewRequest("GET", s.URL+"/heartbeat", nil)
						res, e := client.RoundTrip(req)
						if e != nil {
							b.Error(e)
							return
						}
						res.Body.Close()
						if res.StatusCode != 200 || v2 != (res.ProtoMajor == 2) {
							b.Error(errors.New("基准通信失败"))
							return
						}
					}
				})
			})
		}
	}
}

// 并行填满最小解析池，验证心跳、管理和复制仍有独立配额。
func TestAuthPoolIsolationUnderLoad(t *testing.T) {
	cfg := AuthConfig{ReplayCapacity: 1024, ReplayMemory: "1MB"}
	node := localLink(t, "backend", "b", authTestPassword, cfg, HTTPConfig{})
	client := localLink(t, "gateway", "g", authTestPassword, cfg, HTTPConfig{})
	auth := node.Auth(nil)
	handler := auth.Wrap(func(w http.ResponseWriter, r *http.Request) { JSON(w, 200, true) })
	send := func(method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		if e := auth.SignRequest(req); e != nil {
			t.Error(e)
			return 0
		}
		w := httptest.NewRecorder()
		handler(w, req)
		return w.Code
	}
	var busy atomic.Int64
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for j := 0; j < 192; j++ {
				switch result := send("POST", "/api/resolve"); result {
				case 429:
					busy.Add(1)
				case 200:
				default:
					t.Error(result)
					return
				}
			}
		}()
	}
	group.Wait()
	if busy.Load() < 768 {
		t.Fatal("容量限制失效", busy.Load())
	}
	for _, path := range []string{"/heartbeat", "/api/metrics", "/api/ha/sync"} {
		if got := send("GET", path); got != 200 {
			t.Fatal(path, got)
		}
	}
	if auth.describe()["failures"].(map[string]uint64)["AUTH_CAPACITY"] != uint64(busy.Load()) {
		t.Fatal("容量统计异常")
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	if status, _, e := requestLink(client, srv.URL, "/heartbeat"); e != nil || status != 200 {
		t.Fatal(status, e)
	}
}
func TestLinkMetadataIntegrityAndReadBudget(t *testing.T) {
	a := localLink(t, "gateway", "gw", authTestPassword, AuthConfig{}, HTTPConfig{})
	b := localLink(t, "backend", "be", authTestPassword, AuthConfig{RequireV2: true}, HTTPConfig{})
	var hits int
	handler := b.Auth(nil).Wrap(func(w http.ResponseWriter, r *http.Request) { hits++ })
	req := httptest.NewRequest("GET", "/heartbeat", nil)
	if e := a.Auth(nil).SignRequest(req); e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	handler(w, req)
	if hits != 0 || ClassifyResponse(w.Body.Bytes(), w.Code) != "PROTOCOL_INCOMPATIBLE" {
		t.Fatal(w.Code)
	}
	body := verified([]byte("1234"))
	if _, err := VerifiedBody(body, 3); err == nil {
		t.Fatal("读取上限")
	}
	if raw, err := VerifiedBody(body, 4); err != nil || string(raw) != "1234" {
		t.Fatal(err)
	}
}
