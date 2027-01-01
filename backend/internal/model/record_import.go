// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/miekg/dns"
)

type RecordImport struct {
	Format   string         `json:"format"`
	Records  []Record       `json:"records"`
	Domains  []ImportDomain `json:"domains,omitempty"`
	TagTypes []string       `json:"tag_types,omitempty"`
}

type ImportDomain struct {
	Name   string            `json:"name"`
	Remark *string           `json:"remark,omitempty"`
	Tags   map[string]string `json:"tags,omitempty"`
}

type RecordImportPreview struct {
	State       State             `json:"state"`
	Added       int               `json:"added"`
	Overwritten int               `json:"overwritten"`
	Disabled    int               `json:"disabled"`
	TTLChanges  []ImportTTLChange `json:"ttl_changes"`
	Changed     bool              `json:"changed"`
	// 对应合并后的记录下标，区分文件中明确指定的记录与被冲突或 TTL 连带调整的记录。
	Touched map[int]bool `json:"-"`
}

type ImportTTLChange struct {
	Name   string `json:"name"`
	View   string `json:"view"`
	Type   string `json:"type"`
	Before uint32 `json:"before"`
	After  uint32 `json:"after"`
}

type importOwner struct{ name, view string }
type importRRSet struct {
	importOwner
	kind string
}
type importRecordKey struct {
	importRRSet
	wire string
}
type importMatches struct {
	enabled  []int
	disabled []int
}

func (m *importMatches) next(disabled bool, touched map[int]bool) int {
	indices := &m.enabled
	if disabled {
		indices = &m.disabled
	}
	for len(*indices) > 0 {
		index := (*indices)[0]
		*indices = (*indices)[1:]
		if !touched[index] {
			return index
		}
	}
	return -1
}

func canonicalImportName(name string) string {
	var wire [255]byte
	end, err := dns.PackDomainName(name, wire[:], 0, nil, false)
	if err == nil {
		if decoded, _, err := dns.UnpackDomainName(wire[:end], 0); err == nil {
			name = decoded
		}
	}
	return dns.CanonicalName(name)
}

func recordImportKey(r Record) (importRecordKey, error) {
	rr, err := RR(r)
	if err != nil {
		return importRecordKey{}, err
	}
	switch value := rr.(type) {
	case *dns.CNAME:
		value.Target = canonicalImportName(value.Target)
	case *dns.NS:
		value.Ns = canonicalImportName(value.Ns)
	case *dns.PTR:
		value.Ptr = canonicalImportName(value.Ptr)
	case *dns.MX:
		value.Mx = canonicalImportName(value.Mx)
	case *dns.SRV:
		value.Target = canonicalImportName(value.Target)
	case *dns.SOA:
		value.Ns = canonicalImportName(value.Ns)
		value.Mbox = canonicalImportName(value.Mbox)
	case *dns.A, *dns.AAAA, *dns.TXT:
	default:
		return importRecordKey{}, fmt.Errorf("不支持的记录类型 %s", r.Type)
	}
	// 固定报文头，比较标准化后的 DNS 记录值，不把 TTL 算作记录标识。
	rr.Header().Name = "."
	rr.Header().Ttl = 0
	wire := make([]byte, dns.Len(rr))
	end, err := dns.PackRR(rr, wire, 0, nil, false)
	if err != nil {
		return importRecordKey{}, err
	}
	return importRecordKey{
		importRRSet: importRRSet{importOwner{canonicalImportName(r.Name), r.View}, r.Type},
		wire:        string(wire[:end]),
	}, nil
}

func (f RecordImport) Preview(existing State, operation string) (RecordImportPreview, error) {
	legacy := f.Format == "hmengine-dns-records/1"
	if (!legacy && f.Format != "hmengine-dns-records/2") || f.Records == nil {
		return RecordImportPreview{}, errors.New("记录文件格式无效")
	}
	if len(f.Records) > 100000 || len(f.Domains) > 100000 {
		return RecordImportPreview{}, errors.New("导入文件的记录或域名数量超过 100000")
	}
	result := RecordImportPreview{State: existing, TTLChanges: []ImportTTLChange{}}
	result.State.Records = slices.Clone(existing.Records)
	result.State.Zones = slices.Clone(existing.Zones)
	result.State.Forwards = slices.Clone(existing.Forwards)
	result.State.Policies = slices.Clone(existing.Policies)

	keys := make([]importRecordKey, len(f.Records))
	incoming := slices.Clone(f.Records)
	remarks := make(map[string]*string, len(f.Domains))
	if legacy {
		for _, domain := range f.Domains {
			name := Name(domain.Name)
			if _, exists := remarks[name]; exists {
				return RecordImportPreview{}, fmt.Errorf("导入文件中 %s 的域名备注重复", name)
			}
			remarks[name] = domain.Remark
		}
	}
	// 保存文件下标，冲突时能同时指出两条输入记录，不改变规范化匹配方式。
	importedOwners := make(map[importOwner]int)
	importedTTLs := make(map[importRRSet]int)
	seenActive := make(map[importRecordKey]int)
	for i := range incoming {
		r := &incoming[i]
		r.CommonRecordID = ""
		r.Name, r.Type = Name(r.Name), strings.ToUpper(r.Type)
		r.CreatedBy, r.CreatedAt, r.UpdatedAt = "", 0, 0
		r.ReverseOf = ""
		if remark := remarks[r.Name]; remark != nil && r.Remark == "" {
			r.Remark = *remark
		}
		key, err := recordImportKey(*r)
		if err != nil {
			return RecordImportPreview{}, fmt.Errorf("第 %d 条（%s）的类型或记录值无效，%w", i+1, r.Name, err)
		}
		keys[i] = key
		if r.Disabled {
			continue
		}
		if previous, exists := seenActive[key]; exists {
			return RecordImportPreview{}, fmt.Errorf("第 %d 条与第 %d 条的启用记录重复（%s %s），请核对视图和记录值", i+1, previous+1, r.Name, r.Type)
		}
		seenActive[key] = i
		isCNAME := r.Type == "CNAME"
		if previous, ok := importedOwners[key.importOwner]; ok && (isCNAME || incoming[previous].Type == "CNAME") {
			return RecordImportPreview{}, fmt.Errorf("第 %d 条与第 %d 条的启用记录在 %s 存在 CNAME 冲突", i+1, previous+1, r.Name)
		}
		importedOwners[key.importOwner] = i
		if previous, ok := importedTTLs[key.importRRSet]; ok && incoming[previous].TTL != r.TTL {
			return RecordImportPreview{}, fmt.Errorf("第 %d 条与第 %d 条的记录集 TTL 不一致（%s %s），请统一 TTL", i+1, previous+1, r.Name, r.Type)
		}
		importedTTLs[key.importRRSet] = i
	}

	// 同一记录的历史停用副本仍可存在。每条导入记录最多覆盖一条现有记录。
	byKey := make(map[importRecordKey]*importMatches, len(existing.Records))
	byID := make(map[string]int, len(existing.Records))
	// 导入与已删除的记录 ID 冲突时生成新的 ID，保留原回收站快照。
	for _, item := range existing.RecycleBin {
		byID[item.Record.ID] = -1
	}
	oldTTLs := make(map[importRRSet]uint32)
	existingKeys := make([]importRecordKey, 0, len(existing.Records)+len(incoming))
	for i, r := range existing.Records {
		key, err := recordImportKey(r)
		if err != nil {
			return RecordImportPreview{}, fmt.Errorf("现有记录 %s: %w", r.Name, err)
		}
		existingKeys = append(existingKeys, key)
		matches := byKey[key]
		if matches == nil {
			matches = &importMatches{}
			byKey[key] = matches
		}
		byID[r.ID] = i
		if r.Disabled {
			matches.disabled = append(matches.disabled, i)
		} else {
			matches.enabled = append(matches.enabled, i)
			oldTTLs[key.importRRSet] = r.TTL
		}
	}
	touched := make(map[int]bool, len(incoming))
	for _, disabled := range []bool{false, true} {
		for i, r := range incoming {
			if r.Disabled != disabled {
				continue
			}
			key := keys[i]
			sameID, idExists := byID[r.ID]
			if !idExists || sameID < 0 || touched[sameID] || existingKeys[sameID] != key {
				sameID = -1
			}
			index := sameID
			if matches := byKey[key]; matches != nil && (sameID < 0 || result.State.Records[sameID].Disabled != r.Disabled) {
				if sameStatus := matches.next(r.Disabled, touched); sameStatus >= 0 {
					index = sameStatus
				} else if index < 0 {
					index = matches.next(!r.Disabled, touched)
				}
			}
			if index >= 0 {
				old := result.State.Records[index]
				r.ID, r.Name, r.Value = old.ID, old.Name, old.Value
				r.CommonRecordID = old.CommonRecordID
				r.RRSet = old.RRSet
				r.ReverseOf = old.ReverseOf
				r.CreatedBy, r.CreatedAt, r.UpdatedAt = old.CreatedBy, old.CreatedAt, old.UpdatedAt
				if legacy {
					if r.Owner == "" {
						r.Owner = old.Owner
					}
					if r.Project == "" {
						r.Project = old.Project
					}
					if r.Remark == "" && remarks[r.Name] == nil {
						r.Remark = old.Remark
					}
				}
				if r != old {
					result.Overwritten++
					result.State.Records[index] = r
				}
				touched[index] = true
				continue
			}
			// 同一批次的预览和提交必须生成相同的记录 ID。
			for attempt := 0; idExists || r.ID == ""; attempt++ {
				id := sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%d", operation, i, attempt)))
				r.ID = hex.EncodeToString(id[:16])
				_, idExists = byID[r.ID]
			}
			byID[r.ID] = len(result.State.Records)
			touched[len(result.State.Records)] = true
			result.State.Records = append(result.State.Records, r)
			existingKeys = append(existingKeys, key)
			result.Added++
		}
	}
	for i := range result.State.Records {
		r := &result.State.Records[i]
		if r.Disabled {
			continue
		}
		key := existingKeys[i]
		if row, imported := importedOwners[key.importOwner]; imported && !touched[i] && (incoming[row].Type == "CNAME" || r.Type == "CNAME") {
			r.Disabled = true
			result.Disabled++
			continue
		}
		if row, imported := importedTTLs[key.importRRSet]; imported {
			r.TTL = incoming[row].TTL
		}
	}
	for set, row := range importedTTLs {
		ttl := incoming[row].TTL
		if old, ok := oldTTLs[set]; ok && old != ttl {
			result.TTLChanges = append(result.TTLChanges, ImportTTLChange{
				Name: set.name, View: set.view, Type: set.kind, Before: old, After: ttl,
			})
		}
	}
	sort.Slice(result.TTLChanges, func(i, j int) bool {
		a, b := result.TTLChanges[i], result.TTLChanges[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.View != b.View {
			return a.View < b.View
		}
		return a.Type < b.Type
	})
	result.State.Domains = slices.Clone(existing.Domains)
	MigrateLegacyRemarks(&result.State)
	if err := Normalize(&result.State); err != nil {
		return RecordImportPreview{}, err
	}
	result.Changed = Hash(existing) != Hash(result.State)
	result.Touched = touched
	return result, nil
}

// 只校验本次涉及的记录集，不因历史停用副本阻止其他集合的修改。
func ValidateRecordChanges(records []Record, changed map[string]bool) error {
	sets := map[[3]string]bool{}
	for _, r := range records {
		if changed[r.ID] && !r.Disabled {
			sets[[3]string{r.Name, r.View, r.Type}] = true
		}
	}
	seen := map[importRecordKey]bool{}
	for _, r := range records {
		if r.Disabled || !sets[[3]string{r.Name, r.View, r.Type}] {
			continue
		}
		k, err := recordImportKey(r)
		if err != nil {
			return err
		}
		if seen[k] {
			return fmt.Errorf("重复 DNS 记录：%s %s %s", r.Name, r.Type, r.Value)
		}
		seen[k] = true
	}
	return nil
}

// ExpiredConflicts 使用与导入一致的 DNS 记录规范化规则，不把同名多地址误判为冲突。
func ExpiredConflicts(records []Record, next Record, now int64) []Record {
	if next.Disabled {
		return nil
	}
	next.Name = Name(strings.TrimSpace(next.Name))
	next.Type = strings.ToUpper(next.Type)
	target, err := recordImportKey(next)
	if err != nil {
		return nil
	}
	var conflicts []Record
	for _, old := range records {
		if old.Disabled || old.ExpiresAt <= 0 || old.ExpiresAt > now || old.ID == next.ID || old.View != next.View || old.Name != next.Name {
			continue
		}
		key, err := recordImportKey(old)
		if err != nil {
			continue
		}
		if old.Type == "CNAME" || next.Type == "CNAME" || key == target || old.Type == next.Type && old.TTL != next.TTL {
			conflicts = append(conflicts, old)
		}
	}
	return conflicts
}
