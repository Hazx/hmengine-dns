// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/miekg/dns"
)

type CommonRecord struct {
	Name      string `json:"name,omitempty"`
	ID        string `json:"id"`
	Type      string `json:"type"`
	Value     string `json:"value"`
	Owner     string `json:"owner,omitempty"`
	Project   string `json:"project,omitempty"`
	Remark    string `json:"remark,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

func CommonImpact(old, next State) int {
	if len(old.CommonRecords) == 0 {
		return 0
	}
	previous := make(map[string]string, len(old.CommonRecords))
	for _, c := range old.CommonRecords {
		previous[c.ID] = c.Value
	}
	changed := make(map[string]bool)
	for _, c := range next.CommonRecords {
		if v, ok := previous[c.ID]; ok && v != c.Value {
			changed[c.ID] = true
		}
	}
	count := 0
	for _, r := range next.Records {
		if changed[r.CommonRecordID] {
			count++
		}
	}
	return count
}

func supportedType(kind string) bool {
	switch kind {
	case "A", "AAAA", "CNAME", "TXT", "MX", "SRV", "PTR", "SOA", "NS":
		return true
	}
	return false
}

// 常用记录只在装载或提交时展开。查询索引直接使用 Record.Value。
func expandCommon(s *State) error {
	if len(s.CommonRecords) > 100000 {
		return errors.New("常用记录数量超过 100000")
	}
	byID := make(map[string]*CommonRecord, len(s.CommonRecords))
	s.CommonRecords = slices.Clone(s.CommonRecords)
	for i := range s.CommonRecords {
		c := &s.CommonRecords[i]
		c.Type = strings.ToUpper(c.Type)
		if strings.TrimSpace(c.ID) == "" || len(c.ID) > 128 || byID[c.ID] != nil {
			return fmt.Errorf("第 %d 条常用记录 ID 无效或重复", i+1)
		}
		if len(c.Name) > 4096 || strings.ContainsAny(c.Name, "\r\n") || len(c.Owner) > 4096 || len(c.Project) > 4096 || len(c.Remark) > 4096 || c.CreatedAt < 0 || c.UpdatedAt < 0 {
			return fmt.Errorf("第 %d 条常用记录的名称或管理信息无效", i+1)
		}
		if !supportedType(c.Type) || strings.TrimSpace(c.Value) == "" || strings.ContainsAny(c.Value, "\r\n") {
			return fmt.Errorf("第 %d 条常用记录的类型或记录值无效", i+1)
		}
		rr, err := RR(Record{Name: "example.test.", Type: c.Type, Value: c.Value, TTL: 300})
		if err != nil || rr == nil || rr.Header().Rrtype != dns.StringToType[c.Type] {
			return fmt.Errorf("第 %d 条常用记录的值不符合 %s 类型", i+1, c.Type)
		}
		byID[c.ID] = c
	}
	cloned := false
	expandedBytes := 0
	for i, r := range s.Records {
		if r.CommonRecordID == "" {
			continue
		}
		c := byID[r.CommonRecordID]
		if c == nil {
			return fmt.Errorf("域名 %s 关联的常用记录不存在，请先解除关联", r.Name)
		}
		if !strings.EqualFold(r.Type, c.Type) {
			return fmt.Errorf("域名 %s 与常用记录类型不一致，请先解除关联", r.Name)
		}
		expandedBytes += len(c.Value)
		if expandedBytes > 8<<20 {
			return errors.New("关联记录展开后超过管理接口容量限制")
		}
		if r.Value != c.Value {
			if !cloned {
				s.Records = slices.Clone(s.Records)
				cloned = true
			}
			s.Records[i].Value = c.Value
		}
	}
	return nil
}

// 校验管理变更，历史快照和完整恢复仅校验各自的最终状态。
func ValidateCommonChange(old, next State) error {
	if len(old.CommonRecords)+len(next.CommonRecords) == 0 {
		return nil
	}
	current := make(map[string]CommonRecord, len(next.CommonRecords))
	for _, c := range next.CommonRecords {
		current[c.ID] = c
	}
	links := make(map[string]string)
	counts := make(map[string]int)
	for _, r := range old.Records {
		if r.CommonRecordID != "" {
			links[r.ID] = r.CommonRecordID
			counts[r.CommonRecordID]++
		}
	}
	for _, c := range old.CommonRecords {
		if n := counts[c.ID]; n > 0 {
			v, ok := current[c.ID]
			if !ok || !strings.EqualFold(c.Type, v.Type) {
				return fmt.Errorf("常用记录 %s 已关联 %d 条域名记录，请先解除关联后再删除或修改类型", c.Value, n)
			}
		}
	}
	for _, r := range next.Records {
		if id := r.CommonRecordID; id != "" && current[id].Disabled && links[r.ID] != id {
			return fmt.Errorf("域名 %s 不能新增对已停用常用记录的关联", r.Name)
		}
	}
	return nil
}

// 比较同一记录集的实际 DNS 数据，避免等价的 IPv6 写法和目标域名大小写绕过重复检查。
func canonicalRRValue(rr dns.RR) string {
	switch v := rr.(type) {
	case *dns.CNAME:
		v.Target = dns.CanonicalName(v.Target)
	case *dns.PTR:
		v.Ptr = dns.CanonicalName(v.Ptr)
	case *dns.NS:
		v.Ns = dns.CanonicalName(v.Ns)
	case *dns.MX:
		v.Mx = dns.CanonicalName(v.Mx)
	case *dns.SRV:
		v.Target = dns.CanonicalName(v.Target)
	case *dns.SOA:
		v.Ns = dns.CanonicalName(v.Ns)
		v.Mbox = dns.CanonicalName(v.Mbox)
	}
	return rr.String()
}
