// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"slices"
	"strings"
)

// CommonValueKey 使用与记录导入一致的 DNS 编码，忽略 TTL、名称和管理字段。
// 返回的二进制串只用作内存中的比较键。
func CommonValueKey(c CommonRecord) string {
	k, err := recordImportKey(Record{Name: "example.test.", Type: strings.ToUpper(c.Type), Value: c.Value})
	if err != nil {
		return ""
	}
	return k.wire
}

// 只有专用合并命令可以在一次事务中迁移引用并删除来源。其他写入沿用原始校验。
func ValidateCommonMerge(old, next State) error {
	if len(old.Records) != len(next.Records) || len(old.CommonRecords) <= len(next.CommonRecords) {
		return errors.New("合并必须保留全部域名记录并移除被合并项")
	}
	before := map[string]CommonRecord{}
	kept := map[string]CommonRecord{}
	for _, c := range old.CommonRecords {
		before[c.ID] = c
	}
	for _, c := range next.CommonRecords {
		if original, found := before[c.ID]; !found || original != c {
			return errors.New("合并不能改写保留项或增加其他常用记录")
		}
		kept[c.ID] = c
	}
	target, key := "", ""
	for _, c := range old.CommonRecords {
		if _, ok := kept[c.ID]; ok {
			continue
		}
		value := CommonValueKey(c)
		if value == "" || key != "" && key != value {
			return errors.New("仅能合并类型及规范化记录值相同的常用记录")
		}
		key = value
	}
	for i, r := range old.Records {
		current := next.Records[i]
		if _, exists := kept[r.CommonRecordID]; r.CommonRecordID != "" && !exists {
			dest, ok := kept[current.CommonRecordID]
			if target == "" {
				if !ok || dest.Disabled || CommonValueKey(dest) != key {
					return errors.New("保留项必须是已启用的同值记录")
				}
				target = current.CommonRecordID
			}
			if target != current.CommonRecordID {
				return errors.New("所有关联必须迁移到同一个已启用的同值保留项")
			}
			r.CommonRecordID = dest.ID
			r.Value = dest.Value
		}
		if r != current {
			return errors.New("合并只能变更所选记录的关联")
		}
	}
	if target == "" {
		for _, c := range kept {
			if !c.Disabled && CommonValueKey(c) == key {
				return nil
			}
		}
		return errors.New("未找到有效的保留项")
	}
	return nil
}

// 旧指令在 Raft 日志重放时保留原语义。仅为常用记录操作比较变更值的等价写法。
func DNSChanged(old, next State, common bool) bool {
	if common && len(old.Records) == len(next.Records) {
		// 多条引用通常具有相同的类型和值，避免为每个域名重复编码。
		keys := make(map[[2]string]string)
		valueKey := func(r Record) string {
			k := [2]string{r.Type, r.Value}
			if value, ok := keys[k]; ok {
				return value
			}
			value := CommonValueKey(CommonRecord{Type: r.Type, Value: r.Value})
			keys[k] = value
			return value
		}
		cloned := false
		for i, r := range next.Records {
			prior := old.Records[i]
			if prior.ID != r.ID || prior.Type != r.Type || prior.Value == r.Value {
				continue
			}
			a := valueKey(r)
			if a != "" && a == valueKey(prior) {
				if !cloned {
					next.Records = slices.Clone(next.Records)
					cloned = true
				}
				next.Records[i].Value = prior.Value
			}
		}
	}
	return DNSHash(old) != DNSHash(next)
}
