// Copyright (c) 2026-2027 Hazx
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
		if input.Action != "" && input.Action != "block" || input.ExpiresAt != 0 || input.Category != "" || input.Source != "" || input.OtherSources != "" || input.Owner != "" || input.SourceID != "" {
			return RecordImportPreview{}, errors.New("此文件包含扩展规则字段，请使用域名屏蔽页面的规则导入")
		}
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
			// v1 的零值在旧导出中常被省略。兼容入口只补充非空备注、显式停用，
			// 重新启用或清空字段须通过带有逐行差异的规则导入操作确认。
			before := *b
			if input.Disabled {
				b.Disabled = true
			}
			if input.Remark != "" {
				b.Remark = input.Remark
			}
			if *b != before {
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
