// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"hmengine-dns/backend/internal/model"
	"testing"
)

func TestExpiryImpactAndStableAnchor(t *testing.T) {
	s := recordFixture()
	s.Records[0].ExpiresAt = 50
	s.Records[2].ExpiresAt = 400
	cmd := recordRequest{Action: "expiry", IDs: []string{"a", "b", "v6"}, Anchor: 100, ExtendSeconds: daySeconds}
	next, p, e := recordPlan(s, cmd, 100)
	if e != nil || p.Changed != 2 || p.Expiry == nil || *p.Expiry != (expiryImpact{Extended: 2, Unchanged: 1}) || next.Records[0].ExpiresAt != 100+daySeconds || next.Records[1].ExpiresAt != 0 || next.Records[2].ExpiresAt != 400+daySeconds {
		t.Fatal(e, p.Expiry, next.Records)
	}
	_, recheck, e := recordPlan(s, cmd, 103)
	if e != nil || p.Token != recheck.Token {
		t.Fatal("预览基准在确认期间漂移", e)
	}
	cmd.IDs = []string{"b"}
	if _, p, e := recordPlan(s, cmd, 100); e != nil || p.Changed != 0 || p.Expiry.Unchanged != 1 || p.Token != "" {
		t.Fatal(e, p)
	}
	cmd.IDs = []string{"a", "b", "v6"}
	until := int64(250)
	cmd.Expires = &until
	if _, _, e := recordPlan(s, cmd, 100); e == nil {
		t.Fatal("同时指定绝对时间和延期")
	}
	cmd.ExtendSeconds = 0
	cmd.Anchor = 0
	_, p, e = recordPlan(s, cmd, 100)
	if e != nil || *p.Expiry != (expiryImpact{Extended: 1, Shortened: 1, ToTemporary: 1}) {
		t.Fatal(e, p.Expiry)
	}
	until = 0
	_, p, e = recordPlan(s, cmd, 100)
	if e != nil || *p.Expiry != (expiryImpact{ToPermanent: 2, Unchanged: 1}) {
		t.Fatal(e, p.Expiry)
	}
}
func TestExpirySharedAcrossPoliciesAndBlocks(t *testing.T) {
	s := model.Default()
	s.Blocks = []model.Block{{ID: "a", Name: "a.test.", Category: "其他", Source: "企业内部"}, {ID: "b", Name: "b.test.", Category: "其他", Source: "企业内部", ExpiresAt: 300}}
	ids := []string{"a", "b"}
	goal := expiryImpact{Unchanged: 1, Extended: 1}
	next, p, e := blockPlan(s, blockCommand{ID: "job", Actor: "admin", Action: "expire", IDs: ids, ExpiresAt: 100, Days: 2}, 100)
	if e != nil || p.Blocked || p.Expiry == nil || *p.Expiry != goal || next.Blocks[0].ExpiresAt != 0 || next.Blocks[1].ExpiresAt != 300+2*daySeconds {
		t.Fatal(e, p)
	}
	base := model.Default()
	base.SourceRules = []model.Policy{{ID: "a", CIDR: "192.0.2.1/32", Action: "allow"}, {ID: "b", CIDR: "192.0.2.2/32", Action: "allow", ExpiresAt: 300}}
	base.SourceDefault = "allow"
	for i := range base.SourceRules {
		if _, err := base.SourceRules[i].NormalizeAccess(true); err != nil {
			t.Fatal(err)
		}
	}
	if err := model.Normalize(&base); err != nil {
		t.Fatal(err)
	}
	q := policyRequest{Action: "expire", Kind: "source", IDs: ids, Anchor: 100, ExtendSeconds: 2 * daySeconds}
	next, r, e := policyPlan(base, q, 100)
	if e != nil || r.Expiry == nil || *r.Expiry != goal || next.SourceRules[0].ExpiresAt != 0 || next.SourceRules[1].ExpiresAt != 300+2*daySeconds {
		t.Fatal(e, r)
	}
	for _, cmd := range []policyRequest{
		{Anchor: 20, ExtendSeconds: daySeconds},
		{Anchor: 4000, ExtendSeconds: -1},
		{Anchor: 4000, ExtendSeconds: 3651 * daySeconds},
	} {
		cmd.Action = "expire"
		cmd.Kind = "source"
		cmd.IDs = ids
		if _, _, err := policyPlan(base, cmd, 4000); err == nil {
			t.Fatal(cmd)
		}
	}
}
func TestReplacementMustHaveOneScope(t *testing.T) {
	s := recordFixture()
	for _, x := range []struct {
		ids []string
		all bool
	}{{nil, false}, {[]string{"a"}, true}, {[]string{"a", "a"}, false}, {[]string{""}, false}} {
		q := recordRequest{Action: "replace", IDs: x.ids, All: x.all, Type: "A", From: "192.0.2.1", To: "192.0.2.10"}
		if _, _, e := recordPlan(s, q, 100); e == nil {
			t.Fatal(x)
		}
	}
}
