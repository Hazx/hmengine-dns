// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import "testing"

func TestBlockImportIdentity(t *testing.T) {
	existing := Default()
	existing.Views = []View{{Name: "office", CIDRs: []string{"10.0.0.0/8"}}}
	existing.Blocks = []Block{{ID: "original", Name: "example.test.", CreatedBy: "admin"}, {ID: "other", Name: "other.test."}}
	data := BlockImport{Format: "hmengine-dns-blocks/1", Blocks: []Block{
		{ID: "other", Name: "EXAMPLE.TEST", Remark: "replaced", CreatedBy: "fake"},
		{Name: "example.test", View: "office"}, {Name: "*.example.test"}, {Name: "**.example.test"},
	}}
	preview, err := data.Preview(existing)
	if err != nil || preview.Added != 3 || preview.Overwritten != 1 || len(preview.State.Blocks) != 5 {
		t.Fatal(preview, err)
	}
	b := preview.State.Blocks[0]
	if b.ID != "original" || b.CreatedBy != "admin" || b.Remark != "replaced" || existing.Blocks[0].Remark != "" {
		t.Fatal(b)
	}
	data.Blocks = append(data.Blocks, Block{Name: "example.test."})
	if _, err = data.Preview(existing); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestLegacyBlockImportPreservesMissingStatusAndRemark(t *testing.T) {
	existing := Default()
	existing.Blocks = []Block{{ID: "local", Name: "a.test.", Disabled: true, Remark: "保留"}}
	data := BlockImport{Format: "hmengine-dns-blocks/1", Blocks: []Block{{Name: "a.test"}}}
	preview, err := data.Preview(existing)
	if err != nil || preview.Changed || preview.State.Blocks[0] != existing.Blocks[0] {
		t.Fatal(preview, err)
	}
	data.Blocks[0].Action = "allow"
	if _, err = data.Preview(existing); err == nil {
		t.Fatal("legacy reader must not turn an exception into a block")
	}
}
