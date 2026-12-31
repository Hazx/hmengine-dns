// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

func signedRestore(t *testing.T, b *Backend) func(restoreRequest, any) int {
	t.Helper()
	h := b.Handler()
	return func(q restoreRequest, out any) int {
		body, _ := json.Marshal(q)
		r := httptest.NewRequest("POST", "/api/backup/restore", bytes.NewReader(body))
		if e := platform.NewAuth(b.Config.InternalPassword, nil).SignRequest(r); e != nil {
			t.Fatal(e)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == 200 && out != nil {
			if e := json.Unmarshal(w.Body.Bytes(), out); e != nil {
				t.Fatal(e)
			}
		} else if w.Code != 200 {
			t.Log(w.Body.String())
		}
		return w.Code
	}
}
func exerciseBackup(t *testing.T, b *Backend, backup model.Backup, call func(restoreRequest, any) int) {
	t.Helper()
	baseline := *b.Store.State.Load()
	baseline.BootstrapDNS = baseline.EffectiveBootstrap()
	data, e := json.Marshal(model.RecoveryInput{Backup: backup, Scope: model.RecoveryScope{Mode: "full"}})
	if e != nil {
		t.Fatal(e)
	}
	q := restoreRequest{Actor: "admin", ID: "restore", Expected: baseline.Revision, Hash: backupDigest(data), Original: model.Hash(baseline), Mode: "chunk"}
	for off := 0; off < len(data); {
		end := min(off+512*1024, len(data))
		q.Offset = off
		q.Data = data[off:end]
		if call(q, nil) != 200 {
			t.Fatal("上传失败")
		}
		off = end
	}
	q.Data = nil
	q.Mode = "preview"
	var view struct{ Fingerprint, Token, Target string }
	if call(q, &view) != 200 || view.Target == "" {
		t.Fatal(view)
	}
	q.Mode = "apply"
	q.Token = view.Token
	q.Fingerprint = view.Fingerprint
	q.Confirm = view.Target
	q.Pre = q.Original
	if call(q, nil) != 409 {
		t.Fatal("跳过确认等待")
	}
	time.Sleep(3050 * time.Millisecond)
	incorrect := q
	incorrect.Pre = "wrong"
	if call(incorrect, nil) != 409 {
		t.Fatal("未校验安全备份")
	}
	if call(q, nil) != 200 || call(q, nil) != 200 {
		t.Fatal("提交或回执失败")
	}
	q.Mode = "result"
	var result struct{ Committed bool }
	if call(q, &result) != 200 || !result.Committed || b.Store.State.Load().Revision != baseline.Revision+1 {
		t.Fatal("回执与版本不符")
	}
}
func TestLargeBackupLogTransfer(t *testing.T) {
	f := newPairFixture(t)
	s := model.Default()
	for i := range 1200 {
		s.Records = append(s.Records, model.Record{ID: fmt.Sprint(i), Type: "A", Name: fmt.Sprintf("h%d.example.", i), Value: "192.0.2.1", TTL: 60, Remark: strings.Repeat("x", 3820)})
	}
	b := model.Backup{Format: "hmengine-dns/1", State: s, SHA256: model.Hash(s)}
	eventually(t, 6*time.Second, func() bool { _, e := f.b[0].restoreEpoch(); return e == nil })
	exerciseBackup(t, f.b[0], b, signedRestore(t, f.b[0]))
	eventually(t, 30*time.Second, func() bool { return f.b[1].Store.State.Load().Revision == 1 })
	if len(f.b[1].Store.State.Load().Records) != 1200 || model.Hash(*f.b[0].Store.State.Load()) != model.Hash(*f.b[1].Store.State.Load()) {
		t.Fatal("分块复制不一致")
	}
}

func TestRaftBackupRestore(t *testing.T) {
	var peers []Peer
	for _, name := range []string{"a", "b", "c"} {
		peers = append(peers, Peer{ID: name, Raft: freeAddress(t), API: "http://" + freeAddress(t)})
	}
	var nodes []*Backend
	for _, peer := range peers {
		cfg := baseConfig(t, peer.ID)
		cfg.Cluster = ClusterConfig{Enabled: true, Bootstrap: true, Listen: peer.Raft, Advertise: peer.Raft, Peers: peers}
		b, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, b)
		defer b.Close()
	}
	var primary *Backend
	eventually(t, 10*time.Second, func() bool {
		for _, b := range nodes {
			if b.Raft.State() == raft.Leader {
				primary = b
				return true
			}
		}
		return false
	})
	s := model.Default()
	s.Records = []model.Record{{ID: "test", Name: "restore.example.", Type: "A", Value: "192.0.2.123", TTL: 30, RRSet: model.RRSetOptions{Order: "source"}}}
	b := model.Backup{State: s}
	b.Seal(model.BackupMeta{Created: 1, Group: "test", Kind: "manual"})
	exerciseBackup(t, primary, b, signedRestore(t, primary))
	eventually(t, 8*time.Second, func() bool {
		for _, n := range nodes {
			if st := n.Store.State.Load(); st.Revision != 1 || len(st.Records) != 1 || st.Records[0].Value != "192.0.2.123" || st.Records[0].RRSet.Order != "source" {
				return false
			}
		}
		return true
	})
}
