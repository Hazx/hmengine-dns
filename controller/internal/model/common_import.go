// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type CommonImport struct {
	Format        string         `json:"format"`
	CommonRecords []CommonRecord `json:"common_records"`
}

func (f CommonImport) Preview(existing State) (RecordImportPreview, error) {
	if f.Format != "hmengine-dns-common-records/1" || len(f.CommonRecords) == 0 || len(f.CommonRecords) > 100000 {
		return RecordImportPreview{}, errors.New("请选择有效的常用记录 JSON 文件")
	}
	out := RecordImportPreview{State: existing, TTLChanges: []ImportTTLChange{}}
	out.State.CommonRecords = slices.Clone(existing.CommonRecords)
	out.State.Records = slices.Clone(existing.Records)
	byID := make(map[string]int, len(existing.CommonRecords))
	for i, c := range existing.CommonRecords {
		byID[c.ID] = i
	}
	seen := map[string]bool{}
	for _, c := range f.CommonRecords {
		c.Type = strings.ToUpper(c.Type)
		if c.ID == "" {
			var id [16]byte
			rand.Read(id[:])
			c.ID = hex.EncodeToString(id[:])
		}
		if seen[c.ID] {
			return RecordImportPreview{}, fmt.Errorf("导入文件中常用记录 ID 重复：%s", c.ID)
		}
		seen[c.ID] = true
		if i, ok := byID[c.ID]; ok {
			old := existing.CommonRecords[i]
			c.CreatedBy, c.CreatedAt, c.UpdatedAt = old.CreatedBy, old.CreatedAt, old.UpdatedAt
			if c != old {
				out.Overwritten++
				out.State.CommonRecords[i] = c
			}
		} else {
			c.CreatedBy, c.CreatedAt, c.UpdatedAt = "", 0, 0
			out.State.CommonRecords = append(out.State.CommonRecords, c)
			out.Added++
		}
	}
	if err := ValidateCommonChange(existing, out.State); err != nil {
		return RecordImportPreview{}, err
	}
	if err := Normalize(&out.State); err != nil {
		return RecordImportPreview{}, err
	}
	out.Changed = out.Added+out.Overwritten > 0
	return out, nil
}
