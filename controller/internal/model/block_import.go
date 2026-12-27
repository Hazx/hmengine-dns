// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
)

type BlockImport struct {
	Format string  `json:"format"`
	Blocks []Block `json:"blocks"`
}

func (f BlockImport) Preview(existing State) (RecordImportPreview, error) {
	if f.Format != "hmengine-dns-blocks/1" || len(f.Blocks) == 0 || len(f.Blocks) > 100000 {
		return RecordImportPreview{}, errors.New("请选择有效的域名屏蔽 JSON 文件")
	}
	out := RecordImportPreview{State: existing, TTLChanges: []ImportTTLChange{}}
	out.State.Blocks = slices.Clone(existing.Blocks)
	byKey := make(map[[2]string]int, len(existing.Blocks))
	for i, b := range existing.Blocks {
		byKey[[2]string{b.Name, b.View}] = i
	}
	seen := make(map[[2]string]bool, len(f.Blocks))
	for _, input := range f.Blocks {
		name, err := BlockName(input.Name)
		if err != nil {
			return RecordImportPreview{}, err
		}
		key := [2]string{name, input.View}
		if seen[key] {
			return RecordImportPreview{}, fmt.Errorf("导入文件中存在重复屏蔽规则 %s", name)
		}
		seen[key] = true
		// 外部 ID、操作员和时间不参与匹配，也不能覆盖已有记录的历史。
		if index, ok := byKey[key]; ok {
			b := &out.State.Blocks[index]
			if b.Disabled != input.Disabled || b.Remark != input.Remark {
				b.Disabled, b.Remark = input.Disabled, input.Remark
				out.Overwritten++
			}
			continue
		}
		var id [16]byte
		if _, err = rand.Read(id[:]); err != nil {
			return RecordImportPreview{}, err
		}
		out.State.Blocks = append(out.State.Blocks, Block{ID: hex.EncodeToString(id[:]), Name: name, View: input.View, Disabled: input.Disabled, Remark: input.Remark})
		out.Added++
	}
	views := map[string]bool{"": true}
	for _, v := range existing.Views {
		views[v.Name] = true
	}
	if err := normalizeBlocks(out.State.Blocks, views); err != nil {
		return RecordImportPreview{}, err
	}
	out.Changed = out.Added+out.Overwritten > 0
	return out, nil
}
