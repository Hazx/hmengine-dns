// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
)

const testToken = "test-backend-token-1234567890"

func baseConfig(t *testing.T, name string) Config {
	t.Helper()
	return Config{InternalPassword: testToken, Name: name, ClusterID: "test", DataDir: t.TempDir(), HTTP: platform.HTTPConfig{Listen: "127.0.0.1:0"}}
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
		peers = append(peers, Peer{ID: name, Raft: freeAddress(t), API: "http://" + name})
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
		if _, e := b.Store.Events(100, 0); e != nil {
			t.Error(e)
		}
		b.Store.Audi.Exec("DELETE FROM events WHERE time<0")
	}
	close(stop)
	wg.Wait()
	if queries.Load() == 0 {
		t.Fatal("未执行并发查询")
	}
}
