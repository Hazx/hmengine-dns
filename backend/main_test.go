// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/audit"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/resolver"
	"hmengine-dns/backend/internal/store"
)

const testToken = "test-backend-token-1234567890"

func baseConfig(t *testing.T, name string) Config {
	t.Helper()
	return Config{InternalPassword: testToken, Name: name, ClusterID: "test", DataDir: t.TempDir(), HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}}
}

func TestCacheScopeNegotiation(t *testing.T) {
	b := &Backend{Config: baseConfig(t, "scope"), Store: &store.Store{}, Engine: resolver.New()}
	defer b.Engine.Close()
	b.Store.Healthy.Store(true)
	s := model.Default()
	s.Records = []model.Record{{ID: "a", Name: "a.example.", Type: "A", TTL: 300, Value: "192.0.2.1"}}
	b.Engine.Set(s)
	_, _, _, old, _ := b.Engine.AccessHeartbeat(true)
	s.Policies = []model.Policy{{ID: "local", Match: "exact", Suffix: "a.example.", Action: "allow", ExpiresAt: time.Now().Unix() + 55}}
	s.DNSRevision++
	b.Engine.Set(s)
	_, _, _, current, _ := b.Engine.AccessHeartbeat(true)
	server := httptest.NewServer(b.Handler())
	defer server.Close()
	client := http.Client{Transport: platform.NewTransport(testToken, &http.Transport{}), Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	for _, schema := range []string{"", "&cache_schema=1", "&cache_schema=2"} {
		r, err := client.Get(server.URL + "/heartbeat?blocks=2&since=" + old + schema)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Schema int                `json:"cache_schema"`
			Change *model.CacheChange `json:"changes"`
		}
		err = json.NewDecoder(r.Body).Decode(&reply)
		r.Body.Close()
		if err != nil || r.StatusCode != 200 || reply.Schema != 2 {
			t.Fatal(r.StatusCode, err, reply)
		}
		if schema == "&cache_schema=2" {
			if reply.Change == nil || !reply.Change.Policies || reply.Change.From != old || reply.Change.To != current || reply.Change.Views {
				t.Fatalf("新网关缺少策略变化提示 %+v", reply.Change)
			}
		} else if reply.Change != nil {
			t.Fatalf("旧网关不应收到需要逐项复核的策略增量 %+v", reply.Change)
		}
	}
	wire, err := new(dns.Msg).SetQuestion("a.example.", dns.TypeA).Pack()
	if err != nil {
		t.Fatal(err)
	}
	q, err := http.NewRequest(http.MethodPost, server.URL+"/api/resolve?policies=1&blocks=2&details=1", bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	q.Header.Set("X-DNS-Client-IP", "192.0.2.8")
	q.Header.Set("Content-Type", "application/dns-message")
	r, err := client.Do(q)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	_, token, ok := strings.Cut(r.Header.Get("Content-Type"), "; access=")
	data, err := base64.RawURLEncoding.DecodeString(token)
	var receipt model.AccessReceipt
	if r.StatusCode != 200 || !ok || err != nil || json.Unmarshal(data, &receipt) != nil || receipt.Scope != 2 || receipt.HardUntil != s.Policies[0].ExpiresAt || receipt.CacheStamp != current {
		t.Fatalf("签名回执缺少依赖范围 %d %v %+v", r.StatusCode, err, receipt)
	}
}
func TestBackendControlAndResolve(t *testing.T) {
	b, e := Open(baseConfig(t, "one"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	server := httptest.NewServer(b.Handler())
	defer server.Close()
	request := func(method, path string, v any) (int, []byte) {
		t.Helper()
		raw, _ := json.Marshal(v)
		r, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(raw))
		if err := platform.NewAuth(testToken, nil).SignRequest(r); err != nil {
			t.Fatal(err)
		}
		resp, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	s := *b.Store.State.Load()
	s.Zones = []model.Zone{{Name: "example."}}
	s.Records = []model.Record{{ID: "a", Name: "a.example.", Type: "A", Value: "192.0.2.1", TTL: 60}}
	if code, body := request("PUT", "/api/state", store.Command{ID: "create", Actor: "admin", State: s}); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	q := new(dns.Msg)
	q.SetQuestion("a.example.", dns.TypeA)
	r, _, e := b.Engine.Resolve(context.Background(), q, netip.MustParseAddr("127.0.0.1"))
	if e != nil || len(r.Answer) != 1 {
		t.Fatalf("%v %s", e, r)
	}
	for _, action := range []string{"pause", "resume"} {
		if code, raw := request("POST", "/api/control", map[string]string{"id": action, "actor": "admin", "action": action}); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		code, _ := request("GET", "/heartbeat", nil)
		if (code == 503) != (action == "pause") {
			t.Fatal(action, code)
		}
	}
	if code, _ := request("POST", "/api/control", map[string]string{"id": "pause", "actor": "admin", "action": "pause"}); code != 200 || b.paused.Load() {
		t.Fatal("已完成指令重试导致状态回退")
	}
	backup := model.Backup{Format: "hmengine-dns/1", State: *b.Store.State.Load(), SHA256: "invalid"}
	if code, _ := request("POST", "/api/backup/preview", backup); code != 400 {
		t.Fatal("未拒绝错误备份校验和")
	}
}
func freeAddress(t *testing.T) string {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}
func eventually(t *testing.T, d time.Duration, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}
func TestThreeNodeRaftFailoverAndQuorum(t *testing.T) {
	peers := []Peer{}
	for _, name := range []string{"a", "b", "c"} {
		peers = append(peers, Peer{ID: name, Raft: freeAddress(t), API: "http://" + freeAddress(t)})
	}
	backends := []*Backend{}
	for _, p := range peers {
		cfg := baseConfig(t, p.ID)
		cfg.Cluster = ClusterConfig{Enabled: true, Bootstrap: true, Listen: p.Raft, Advertise: p.Raft, Peers: peers}
		b, e := Open(cfg)
		if e != nil {
			t.Fatal(e)
		}
		backends = append(backends, b)
		defer b.Close()
	}
	leader := -1
	eventually(t, 10*time.Second, func() bool {
		count := 0
		for n, b := range backends {
			if b.Raft.State() == raft.Leader {
				leader = n
				count++
			}
		}
		return count == 1
	})
	apply := func(b *Backend, c store.Command) error {
		raw, _ := json.Marshal(c)
		f := b.Raft.Apply(raw, 2*time.Second)
		if e := f.Error(); e != nil {
			return e
		}
		r := f.Response().(store.Result)
		if r.Error != "" {
			t.Fatal(r)
		}
		return nil
	}
	s := *backends[leader].Store.State.Load()
	s.BootstrapDNS = model.BootstrapList{"tcp://127.0.0.1:5354"}
	s.Domains = []model.Domain{{Name: "a.example.", Remark: "已同步"}}
	s.Blocks = []model.Block{{ID: "deny", Name: "**.deny.test."}}
	s.CommonRecords = []model.CommonRecord{{ID: "pool", Type: "A", Value: "192.0.2.15"}}
	s.Records = []model.Record{{ID: "linked", Name: "app.test.", Type: "A", CommonRecordID: "pool", TTL: 300}}
	if e := apply(backends[leader], store.Command{ID: "first", Actor: "test", Time: 1, State: s}); e != nil {
		t.Fatal(e)
	}
	eventually(t, 5*time.Second, func() bool {
		for _, b := range backends {
			if state := b.Store.State.Load(); state.Revision != 1 || len(state.BootstrapDNS) != 1 || state.BootstrapDNS[0] != "tcp://127.0.0.1:5354" || len(state.Blocks) != 1 || state.Blocks[0].Name != "**.deny.test." ||
				len(state.CommonRecords) != 1 || len(state.Records) != 1 || state.Records[0].CommonRecordID != "pool" || state.Records[0].Value != "192.0.2.15" {
				return false
			}
		}
		return true
	})
	backends[leader].Close()
	old := leader
	leader = -1
	eventually(t, 10*time.Second, func() bool {
		for n, b := range backends {
			if n != old && b.Raft.State() == raft.Leader {
				leader = n
				return true
			}
		}
		return false
	})
	s = *backends[leader].Store.State.Load()
	if len(s.Blocks) != 1 {
		t.Fatal("切主后屏蔽规则丢失")
	}
	s.Domains[0].Remark = "切主后"
	s.CommonRecords = []model.CommonRecord{{ID: "pool", Type: "A", Value: "192.0.2.16"}}
	if e := apply(backends[leader], store.Command{ID: "second", Actor: "test", Time: 2, Expected: 1, State: s}); e != nil {
		t.Fatal(e)
	}
	eventually(t, 5*time.Second, func() bool {
		for n, b := range backends {
			if n != old && b.Store.State.Load().Records[0].Value != "192.0.2.16" {
				return false
			}
		}
		return true
	})
	for n, b := range backends {
		if n != old && n != leader {
			b.Close()
		}
	}
	raw, _ := json.Marshal(store.Command{ID: "no-quorum", Actor: "test", Expected: 2, State: *backends[leader].Store.State.Load()})
	if e := backends[leader].Raft.Apply(raw, time.Second).Error(); e == nil {
		t.Fatal("失去多数派仍接受了管理写入")
	}
}

func TestConcurrentDNSConfigurationAndAudit(t *testing.T) {
	b, e := Open(baseConfig(t, "concurrent"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	s := *b.Store.State.Load()
	s.Zones = []model.Zone{{Name: "example."}}
	s.Records = []model.Record{{ID: "app", Name: "app.example.", Type: "A", Value: "192.0.2.1", TTL: 60}}
	if r := b.Store.ApplyCommand(store.Command{ID: "initial", Actor: "test", State: s}); r.Error != "" {
		t.Fatal(r)
	}
	b.Engine.Set(*b.Store.State.Load())
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var queries atomic.Uint64
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := new(dns.Msg)
			q.SetQuestion("app.example.", dns.TypeA)
			for {
				select {
				case <-stop:
					return
				default:
				}
				m, _, err := b.Engine.Resolve(context.Background(), q, netip.MustParseAddr("127.0.0.1"))
				if err != nil || len(m.Answer) != 1 {
					t.Error("并发解析失败")
					return
				}
				ip := m.Answer[0].(*dns.A).A.String()
				if ip != "192.0.2.1" && ip != "192.0.2.2" {
					t.Error("读到了部分更新的数据", ip)
					return
				}
				queries.Add(1)
			}
		}()
	}
	for n := 0; n < 20; n++ {
		raw, _ := json.Marshal(b.Store.State.Load())
		var next model.State
		json.Unmarshal(raw, &next)
		next.Records[0].Value = []string{"192.0.2.1", "192.0.2.2"}[n%2]
		result := b.Store.ApplyCommand(store.Command{ID: fmt.Sprintf("change-%d", n), Actor: "test", Expected: next.Revision, State: next})
		if result.Error != "" {
			close(stop)
			wg.Wait()
			t.Fatal(result)
		}
		b.Engine.Set(*b.Store.State.Load())
		if e := b.Store.Drain(); e != nil {
			t.Error(e)
		}
		if result, err := b.Store.AuditRows(context.Background(), audit.Query{Limit: 25}); err != nil || len(result.Rows) != n+2 {
			t.Error("并发读取操作审计失败", len(result.Rows), err)
		}
		if _, e := b.Store.Events(100, 0); e != nil {
			t.Error(e)
		}
		b.Store.Audi.Exec("DELETE FROM events WHERE time<0")
	}
	close(stop)
	wg.Wait()
	t.Logf("并发处理 %d 次内网查询", queries.Load())
	if queries.Load() == 0 {
		t.Fatal("未执行并发查询")
	}
}

func TestRecycleIsolationAndBackup(t *testing.T) {
	b, err := Open(baseConfig(t, "record-settings"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	h := b.Handler()
	call := func(method, path string, body any) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if err := platform.NewAuth(testToken, nil).SignRequest(req); err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, out.Code, out.Body.String())
		}
		return out.Body.Bytes()
	}
	st := *b.Store.State.Load()
	deleted := model.DeletedRecord{Record: model.Record{ID: "snapshot", Name: "removed.example.", Type: "A", TTL: 30, Value: "192.0.2.10"}, DeletedBy: "admin", DeletedAt: time.Now().Unix()}
	st.RecycleBin = []model.DeletedRecord{deleted}
	st.RetentionDays = 60
	if code, result := b.commitCommand(context.Background(), store.Command{ID: "config", Actor: "admin", Expected: st.Revision, State: st}); code != 200 {
		t.Fatal(code, result)
	}
	public := call("GET", "/api/state", nil)
	if bytes.Contains(public, []byte("recycle_bin")) || bytes.Contains(public, []byte("removed.example.")) {
		t.Fatal("常规配置返回了回收站详情")
	}
	var next model.State
	if err = json.Unmarshal(public, &next); err != nil {
		t.Fatal(err)
	}
	next.RetentionDays = 0
	preview := call("POST", "/api/preview", next)
	if bytes.Contains(preview, []byte("recycle_bin")) || bytes.Contains(preview, []byte("record_retention_days")) {
		t.Fatal("普通配置预览不应覆盖回收站设置")
	}
	next.Zones = []model.Zone{{Name: "example."}}
	call("PUT", "/api/state", store.Command{ID: "zone", Actor: "admin", Expected: next.Revision, State: next})
	var backup model.Backup
	if err = json.Unmarshal(call("GET", "/api/backup", nil), &backup); err != nil {
		t.Fatal(err)
	}
	if err = backup.Validate(); err != nil {
		t.Fatal(err)
	}
	if backup.State.RetentionDays != 60 || len(backup.State.RecycleBin) != 1 || backup.State.RecycleBin[0] != deleted {
		t.Fatal("备份未保留回收站")
	}
	changed := *b.Store.State.Load()
	changed.RetentionDays = 45
	changed.RecycleBin = nil
	if code, result := b.commitCommand(context.Background(), store.Command{ID: "change", Actor: "admin", Expected: changed.Revision, State: changed}); code != 200 {
		t.Fatal(code, result)
	}
	exerciseBackup(t, b, backup, signedRestore(t, b))
	got := b.Store.State.Load()
	if got.RetentionDays != 60 || len(got.RecycleBin) != 1 || got.RecycleBin[0] != deleted || got.DNSRevision != changed.DNSRevision {
		t.Fatal("备份恢复丢失回收站或修改了解析版本")
	}
}
