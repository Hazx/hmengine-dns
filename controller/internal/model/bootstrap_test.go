// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func TestBootstrapCompatibility(t *testing.T) {
	st := Default()
	if !slices.Equal(st.BootstrapDNS, BootstrapList{"udp://223.5.5.5:53", "udp://119.29.29.29:53"}) {
		t.Fatal(st.BootstrapDNS)
	}
	old := st
	old.BootstrapDNS = nil
	raw, _ := json.Marshal(old)
	if bytes.Contains(raw, []byte("bootstrap_dns")) || DNSHash(old) != DNSHash(st) || len(Diff(old, st)) != 0 {
		t.Fatal(string(raw))
	}
	backup := Backup{Format: "hmengine-dns/1", State: old, SHA256: Hash(old)}
	if err := backup.Validate(); err != nil || !slices.Equal(backup.State.EffectiveBootstrap(), st.BootstrapDNS) {
		t.Fatal(err)
	}
	st.BootstrapDNS = BootstrapList{"tcp://[2001:db8::1]", "udp://192.0.2.1"}
	if err := Normalize(&st); err != nil || st.BootstrapDNS[0] != "tcp://[2001:db8::1]:53" || st.BootstrapDNS[1] != "udp://192.0.2.1:53" {
		t.Fatal(st.BootstrapDNS, err)
	}
	if changes := Diff(old, st); len(changes) != 1 || changes[0].Kind != "bootstrap_dns" {
		t.Fatal(changes)
	}
	for _, bad := range []BootstrapList{{}, {"udp://dns.test"}, {"tcp://1.2.3.4:"}, {"udp://127.0.0.1:0"}, {"udp://1.2.3.4:65536"}, {"https://127.0.0.1"}, {"tls://127.0.0.1:853"}, {"udp://127.0.0.1/x"}, {"udp://127.0.0.1", "udp://127.0.0.1:53"}} {
		st.BootstrapDNS = bad
		if Normalize(&st) == nil {
			t.Fatal("accepted", bad)
		}
	}
	for _, bad := range []string{"null", "[]"} {
		if json.Unmarshal([]byte(`{"bootstrap_dns":`+bad+"}"), &st) == nil {
			t.Fatal(bad)
		}
	}
}
