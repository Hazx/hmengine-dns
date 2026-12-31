// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/store"
)

func TestBootstrapPairBackupRestore(t *testing.T) {
	f := newPairFixture(t)
	write := func(id string, servers model.BootstrapList, want int) {
		t.Helper()
		state := *f.b[0].Store.State.Load()
		state.BootstrapDNS = servers
		raw, _ := json.Marshal(store.Command{ID: id, Actor: "admin", Expected: state.Revision, State: state})
		req, _ := http.NewRequest("PUT", f.server[0].URL+"/api/state", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatal(id, resp.Status)
		}
	}
	write("empty", model.BootstrapList{}, 400)
	write("bootstrap", model.BootstrapList{"tcp://127.0.0.1"}, 200)
	wanted := model.BootstrapList{"tcp://127.0.0.1:53"}
	synced := func(revision uint64) {
		eventually(t, 5*time.Second, func() bool {
			for _, b := range f.b {
				if s := b.Engine.State(); s.Revision != revision || !slices.Equal(s.BootstrapDNS, wanted) {
					return false
				}
			}
			return true
		})
	}
	synced(1)
	res, err := f.client.Get(f.server[0].URL + "/api/backup")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var backup model.Backup
	if json.NewDecoder(res.Body).Decode(&backup) != nil || backup.Validate() != nil || !slices.Equal(backup.State.BootstrapDNS, wanted) {
		t.Fatal("backup")
	}
	write("second", model.DefaultBootstrap(), 200)
	eventually(t, 5*time.Second, func() bool { _, err := f.b[0].restoreEpoch(); return err == nil })
	exerciseBackup(t, f.b[0], backup, func(q restoreRequest, out any) int { return f.request(t, 0, "/api/backup/restore", q, out) })
	synced(3)
	eventually(t, 4*time.Second, func() bool {
		events, _ := f.b[0].Store.Events(20, 0)
		for _, event := range events {
			if event.ID == "bootstrap" && len(event.Changes) == 1 && event.Changes[0].Kind == "bootstrap_dns" {
				return true
			}
		}
		return false
	})
	f.holder[1].Store(nil)
	f.b[1].Close()
	reopened, err := Open(f.config[1])
	if err != nil {
		t.Fatal(err)
	}
	f.b[1] = reopened
	f.holder[1].Store(reopened)
	if !slices.Equal(reopened.Engine.State().BootstrapDNS, wanted) {
		t.Fatal("restart")
	}
}
