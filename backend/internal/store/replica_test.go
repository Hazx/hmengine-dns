// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"hmengine-dns/backend/internal/model"
	"testing"
)

func TestReplicaSnapshotPreservesDrainedBusinessAudit(t *testing.T) {
	source, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err = source.InitReplica(); err != nil {
		t.Fatal(err)
	}
	source.Replication = true
	state := *source.State.Load()
	state.Records = []model.Record{{ID: "a", Name: "a.test.", Type: "A", Value: "192.0.2.1", TTL: 30}}
	result := source.ApplyCommand(Command{ID: "audit-survives", Actor: "admin", State: state})
	if result.Error != "" {
		t.Fatal(result.Error)
	}
	if err = source.Drain(); err != nil {
		t.Fatal(err)
	}
	snapshot, err := source.ExportReplica()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Pending) != 1 {
		t.Fatal("快照丢失已转存的业务审计")
	}
	target, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if err = target.InitReplica(); err != nil {
		t.Fatal(err)
	}
	if err = target.InstallReplica(snapshot, nil); err != nil {
		t.Fatal(err)
	}
	if err = target.Drain(); err != nil {
		t.Fatal(err)
	}
	event, err := target.GetEvent("audit-survives")
	if err != nil || event == nil || event.Actor != "admin" {
		t.Fatal(event, err)
	}
	if err = target.InstallReplica(snapshot, nil); err != nil {
		t.Fatal(err)
	}
	pending, err := target.Pending()
	if err != nil || pending != 0 {
		t.Fatal("重复快照重建审计积压", pending, err)
	}
}
