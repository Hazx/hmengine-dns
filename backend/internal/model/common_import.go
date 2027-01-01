// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"strings"
)

type CommonImport struct {
	Format        string         `json:"format"`
	CommonRecords []CommonRecord `json:"common_records"`
}

// Merge 在调用方独立的候选状态中按 ID 合并。无 ID 的行依赖操作标识而非随机数，
// 因而预览和提交的 ID 一致；即使类型和值相同也保留为独立的常用记录。
func (f CommonImport) Merge(s *State, operation string) error {
	if f.Format != "hmengine-dns-common-records/1" || len(f.CommonRecords) == 0 || len(f.CommonRecords) > 100000 {
		return errors.New("请选择有效的常用记录 JSON 文件")
	}
	byID := make(map[string]int, len(s.CommonRecords))
	for i, r := range s.CommonRecords {
		byID[r.ID] = i
	}
	reserved := make(map[string]int, len(f.CommonRecords))
	for i, r := range f.CommonRecords {
		if r.ID == "" {
			continue
		}
		if previous := reserved[r.ID]; previous > 0 {
			return fmt.Errorf("第 %d 条与第 %d 条的常用记录 ID 重复，请保留一条或为新增项移除 ID", i+1, previous)
		}
		reserved[r.ID] = i + 1
	}
	for i, r := range f.CommonRecords {
		r.Type = strings.ToUpper(r.Type)
		if r.ID == "" {
			for attempt := 0; ; attempt++ {
				id := Hash([]any{"common-import", operation, i, attempt})[:32]
				if _, exists := byID[id]; !exists && reserved[id] == 0 {
					r.ID = id
					reserved[id] = i + 1
					break
				}
			}
		}
		if pos, exists := byID[r.ID]; exists {
			previous := s.CommonRecords[pos]
			r.CreatedBy, r.CreatedAt, r.UpdatedAt = previous.CreatedBy, previous.CreatedAt, previous.UpdatedAt
			s.CommonRecords[pos] = r
		} else {
			r.CreatedBy, r.CreatedAt, r.UpdatedAt = "", 0, 0
			s.CommonRecords = append(s.CommonRecords, r)
		}
	}
	return nil
}
