// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/miekg/dns"
	"slices"
	"sort"
	"strings"
)

type BackupMeta struct {
	Project           string         `json:"project"`
	Group             string         `json:"group"`
	Label             string         `json:"label"`
	Backend           string         `json:"backend"`
	BackendVersion    string         `json:"backend_version"`
	ControllerVersion string         `json:"controller_version"`
	Kind              string         `json:"kind"`
	Created           int64          `json:"created"`
	Beijing           string         `json:"beijing"`
	Actor             string         `json:"actor"`
	Revision          uint64         `json:"revision"`
	DNSRevision       uint64         `json:"dns_revision"`
	Counts            map[string]int `json:"counts"`
}

func BackupCounts(s State) map[string]int {
	return map[string]int{"records": len(s.Records), "common": len(s.CommonRecords), "blocks": len(s.Blocks), "groups": len(s.Groups), "forwards": len(s.Forwards), "zones": len(s.Zones), "views": len(s.Views), "sources": len(s.Sources()), "policies": len(s.Policies), "bins": len(s.RecycleBin) + len(s.CommonRecycleBin) + len(s.BlockRecycleBin)}
}
func (b *Backup) Seal(m BackupMeta) {
	m.Project = "HMengine-DNS"
	m.Revision = b.State.Revision
	m.DNSRevision = b.State.DNSRevision
	m.Counts = BackupCounts(b.State)
	b.Format = "hmengine-dns/2"
	b.Meta = &m
	b.SHA256 = Hash([]any{b.Format, m, b.State})
}
func (b Backup) validBackupDigest() bool {
	if b.Format == "hmengine-dns/1" {
		return b.Meta == nil && Hash(b.State) == b.SHA256
	}
	m := b.Meta
	return b.Format == "hmengine-dns/2" && m != nil && m.Project == "HMengine-DNS" && m.Created > 0 && m.Group != "" && m.Revision == b.State.Revision && m.DNSRevision == b.State.DNSRevision && Hash(m.Counts) == Hash(BackupCounts(b.State)) && b.SHA256 == Hash([]any{b.Format, m, b.State})
}

type RecoveryScope struct {
	Mode    string   `json:"mode"`
	Modules []string `json:"modules,omitempty"`
	Keys    []string `json:"keys,omitempty"`
}
type RecoveryInput struct {
	Backup Backup        `json:"backup"`
	Scope  RecoveryScope `json:"scope"`
}
type BackupItem struct {
	Key      string          `json:"key"`
	Module   string          `json:"module"`
	Field    string          `json:"field"`
	Label    string          `json:"label"`
	Data     json.RawMessage `json:"data"`
	Rank     int             `json:"rank,omitempty"`
	identity string
}
type BackupChange struct {
	Key     string          `json:"key"`
	Module  string          `json:"module"`
	Field   string          `json:"field"`
	Label   string          `json:"label"`
	Op      string          `json:"op"`
	Before  json.RawMessage `json:"before,omitempty"`
	After   json.RawMessage `json:"after,omitempty"`
	OldRank int             `json:"old_rank,omitempty"`
	NewRank int             `json:"new_rank,omitempty"`
}
type BackupDiff struct {
	Changes  []BackupChange            `json:"-"`
	Stats    map[string]map[string]int `json:"stats"`
	Counts   map[string]int            `json:"counts"`
	Warnings []string                  `json:"warnings"`
	Risk     string                    `json:"risk"`
	DNS      bool                      `json:"dns_changed"`
	Cross    bool                      `json:"cross"`
}
type section struct {
	field, module   string
	scalar, ordered bool
}

var sections = []section{
	{"records", "records", false, false}, {"domains", "records", false, false}, {"tag_types", "records", true, false},
	{"common_records", "common", false, false}, {"blocks", "blocks", false, false}, {"block_categories", "blocks", false, false}, {"block_sources", "blocks", false, false}, {"block_batches", "blocks", false, false},
	{"groups", "routing", false, false}, {"forwards", "routing", false, true}, {"bootstrap_dns", "routing", true, false},
	{"zones", "zones", false, false}, {"views", "views", false, true}, {"source_default", "policies", true, false}, {"source_rules", "policies", false, false}, {"policies", "policies", false, true},
	{"recycle_bin", "bins", false, false}, {"common_recycle_bin", "bins", false, false}, {"block_recycle_bin", "bins", false, false}, {"record_retention_days", "bins", true, false}, {"common_retention_days", "bins", true, false}, {"block_retention_days", "bins", true, false},
}

func backupParts(s State) (map[string]json.RawMessage, []BackupItem) {
	type subject struct {
		ID, Name, Suffix, Type, View, CIDR, Value, Project, Match string
		Types                                                     []string
		Record, Rule                                              *struct{ ID, Name string }
	}
	raw, _ := json.Marshal(s)
	parts := map[string]json.RawMessage{}
	_ = json.Unmarshal(raw, &parts)
	put := func(k string, v any) { parts[k], _ = json.Marshal(v) }
	put("bootstrap_dns", s.EffectiveBootstrap())
	put("source_default", s.SourceAction())
	put("source_rules", s.Sources())
	put("record_retention_days", s.RecordRetention())
	put("common_retention_days", s.CommonRetention())
	put("block_retention_days", s.BlockRetention())
	put("block_categories", s.EffectiveBlockCategories())
	put("block_sources", s.EffectiveBlockSources())
	var items []BackupItem
	for _, sec := range sections {
		key := sec.field
		if sec.scalar {
			data := parts[key]
			if len(data) == 0 {
				data = json.RawMessage("null")
			}
			items = append(items, BackupItem{Key: key, Module: sec.module, Field: key, Label: key, Data: data, identity: key})
			continue
		}
		var rows []json.RawMessage
		_ = json.Unmarshal(parts[key], &rows)
		duplicates := map[string]int{}
		for pos, v := range rows {
			var x subject
			_ = json.Unmarshal(v, &x)
			if x.Record != nil {
				x.ID, x.Name = x.Record.ID, x.Record.Name
			}
			if x.Rule != nil {
				x.ID, x.Name = x.Rule.ID, x.Rule.Name
			}
			label := x.Name
			if label == "" {
				label = x.Suffix
			}
			if label == "" {
				label = x.CIDR
			}
			if label == "" {
				label = x.Value
			}
			if label == "" {
				label = x.ID
			}
			identity := []string{x.Name, x.Suffix, x.View, x.CIDR, x.Type, x.Match}
			if key == "records" || key == "common_records" {
				identity = append(identity, x.Value)
			}
			if key == "common_records" {
				identity = append(identity, x.Project)
			}
			if key == "policies" {
				identity = append(identity, x.Types...)
			}
			if key == "block_batches" {
				identity = []string{x.ID}
			}
			if x.Type != "" {
				label += " · " + x.Type
			}
			if x.View != "" {
				label += " · " + x.View
			}
			business := Hash(identity)
			id := x.ID
			if id == "" {
				duplicates[business]++
				id = fmt.Sprintf("@%s-%d", business, duplicates[business])
			}
			it := BackupItem{Key: key + "/" + id, Field: key, Module: sec.module, Label: label, Data: v, identity: business}
			if sec.ordered {
				it.Rank = pos + 1
			}
			items = append(items, it)
		}
	}
	return parts, items
}
func BackupItems(s State) []BackupItem { _, r := backupParts(s); return r }
func itemMap(items []BackupItem) map[string]BackupItem {
	out := map[string]BackupItem{}
	for _, i := range items {
		out[i.Key] = i
	}
	return out
}
func CompareBackups(before, after State) BackupDiff {
	a := itemMap(BackupItems(before))
	b := itemMap(BackupItems(after))
	out := BackupDiff{Stats: map[string]map[string]int{}, Counts: map[string]int{}, Risk: "normal", DNS: DNSHash(before) != DNSHash(after)}
	for k := range a {
		if _, ok := b[k]; !ok {
			b[k] = BackupItem{Key: k}
		}
	}
	for k, y := range b {
		x := a[k]
		if bytes.Equal(x.Data, y.Data) && x.Rank == y.Rank {
			continue
		}
		item, op := y, "edit"
		if len(y.Data) == 0 {
			item = x
			op = "delete"
		} else if len(x.Data) == 0 {
			op = "create"
		}
		out.Changes = append(out.Changes, BackupChange{k, item.Module, item.Field, item.Label, op, x.Data, y.Data, x.Rank, y.Rank})
		if out.Stats[item.Module] == nil {
			out.Stats[item.Module] = map[string]int{}
		}
		out.Stats[item.Module][op]++
		out.Counts[op]++
	}
	sort.Slice(out.Changes, func(i, j int) bool { return out.Changes[i].Key < out.Changes[j].Key })
	return out
}
func (d *BackupDiff) assess(prior, next State, full, cross bool, now int64) {
	d.Cross = cross
	warn := func(s string) { d.Warnings = append(d.Warnings, s); d.Risk = "high" }
	if d.DNS {
		d.Risk = "important"
	}
	if full {
		warn("全量恢复将覆盖当前管理对象的业务配置、关联和回收站")
	}
	if cross {
		warn("备份来自其他管理对象或来源未知，需核对身份与引用")
	}
	if d.Counts["delete"] >= 10 {
		warn(fmt.Sprintf("本次将删除 %d 项", d.Counts["delete"]))
	}
	a, b := BackupCounts(prior), BackupCounts(next)
	for _, k := range []string{"records", "common", "blocks", "groups", "forwards", "zones", "views", "sources", "policies", "bins"} {
		if a[k] > 0 && b[k] == 0 {
			warn("恢复后数量为零 · " + map[string]string{"records": "域名记录", "common": "常用记录", "blocks": "屏蔽规则", "groups": "上游组", "forwards": "条件转发", "zones": "解析区域", "views": "解析视图", "sources": "来源规则", "policies": "域名策略", "bins": "回收站"}[k])
		}
	}
	if d.Stats["policies"] != nil || d.Stats["views"] != nil {
		warn("来源网段、视图或访问策略变化，部分客户端可能失去解析权限")
	}
	if prior.SourceAction() != next.SourceAction() {
		warn("默认访问动作由 " + prior.SourceAction() + " 变为 " + next.SourceAction())
	}
	if d.Stats["zones"] != nil {
		warn("权威区域变化可能改变缺失记录的转发范围")
	}
	if d.Stats["routing"] != nil {
		warn("上游或转发规则发生变化，请核对服务器地址和优先级")
	}
	expired := 0
	for _, v := range next.Records {
		if v.ExpiresAt > 0 && v.ExpiresAt <= now {
			expired++
		}
	}
	for _, v := range next.Blocks {
		if v.ExpiresAt > 0 && v.ExpiresAt <= now {
			expired++
		}
	}
	if expired > 0 {
		d.Warnings = append(d.Warnings, fmt.Sprintf("恢复结果包含 %d 条已到期记录或屏蔽规则", expired))
	}
}
func RecoveryPlan(old State, in RecoveryInput, group string, now int64) (State, BackupDiff, error) {
	var empty BackupDiff
	if err := in.Backup.Validate(); err != nil {
		return old, empty, err
	}
	cross := in.Backup.Meta == nil || in.Backup.Meta.Group != group
	sc := in.Scope
	full := sc.Mode == "full"
	if !full && sc.Mode != "merge" && sc.Mode != "replace" {
		return old, empty, errors.New("请选择恢复方式")
	}
	next := in.Backup.State
	var chosen map[string]bool
	if !full {
		raw, a := backupParts(old)
		_, b := backupParts(next)
		base, src := itemMap(a), itemMap(b)
		mods := map[string]bool{}
		chosen = map[string]bool{}
		for _, mod := range sc.Modules {
			if !slices.ContainsFunc(sections, func(s section) bool { return s.module == mod }) {
				return old, empty, errors.New("无效模块")
			}
			mods[mod] = true
		}
		for _, key := range sc.Keys {
			if src[key].Key == "" {
				return old, empty, errors.New("选择的条目不在备份中")
			}
			chosen[key] = true
		}
		if len(chosen)+len(mods) == 0 {
			return old, empty, errors.New("请至少选择一个模块或条目")
		}
		used := map[string]string{}
		for _, x := range a {
			used[x.Field+"/"+x.identity] = x.Key
		}
		for _, x := range b {
			if mods[x.Module] {
				chosen[x.Key] = true
			}
			if !chosen[x.Key] {
				continue
			}
			if cross && !(mods[x.Module] && sc.Mode == "replace") {
				if y, ok := base[x.Key]; ok && y.identity != x.identity {
					return old, empty, fmt.Errorf("跨对象 ID 与业务身份不一致 · %s，请核对或明确覆盖模块", x.Label)
				}
				if id := used[x.Field+"/"+x.identity]; id != "" && id != x.Key {
					return old, empty, fmt.Errorf("同一业务对象的标识不同 · %s，不能自动覆盖", x.Label)
				}
			}
		}
		for _, sec := range sections {
			replace := mods[sec.module] && sc.Mode == "replace"
			if sec.scalar {
				if chosen[sec.field] {
					raw[sec.field] = src[sec.field].Data
				}
				continue
			}
			var rows []json.RawMessage
			if !replace {
				for _, x := range a {
					if x.Field != sec.field {
						continue
					}
					if chosen[x.Key] {
						rows = append(rows, src[x.Key].Data)
					} else {
						rows = append(rows, x.Data)
					}
				}
			}
			for _, x := range b {
				if x.Field == sec.field && chosen[x.Key] && (replace || base[x.Key].Key == "") {
					rows = append(rows, x.Data)
				}
			}
			raw[sec.field], _ = json.Marshal(rows)
		}
		if mods["policies"] || slices.ContainsFunc(sc.Keys, func(k string) bool { return strings.HasPrefix(k, "source_rule") || k == "source_default" }) {
			delete(raw, "allowed_cidrs")
		} else {
			delete(raw, "source_rules")
			delete(raw, "source_default")
			if old.SourceDefault != "" {
				raw["source_default"], _ = json.Marshal(old.SourceDefault)
				raw["source_rules"], _ = json.Marshal(old.SourceRules)
			}
		}
		// 未选取的配置必须保留 nil、默认值和旧版字段原貌。
		prior, _ := json.Marshal(old)
		var initial map[string]json.RawMessage
		_ = json.Unmarshal(prior, &initial)
		touched := map[string]bool{}
		for key := range chosen {
			if x, ok := src[key]; ok {
				touched[x.Field] = true
			}
		}
		for _, sec := range sections {
			if mods[sec.module] || touched[sec.field] {
				continue
			}
			if (sec.field == "source_rules" || sec.field == "source_default") && (touched["source_rules"] || touched["source_default"]) {
				continue
			}
			if r, ok := initial[sec.field]; ok {
				raw[sec.field] = r
			} else {
				delete(raw, sec.field)
			}
		}
		encoded, _ := json.Marshal(raw)
		next = State{}
		if err := json.Unmarshal(encoded, &next); err != nil {
			return old, empty, err
		}
		if err := checkBackupReferences(next); err != nil {
			return old, empty, err
		}
		if err := Normalize(&next); err != nil {
			return old, empty, fmt.Errorf("选择的条目无法独立恢复，请同时选择关联对象：%w", err)
		}
		for _, x := range BackupItems(next) {
			if y, ok := base[x.Key]; ok && !chosen[x.Key] && !bytes.Equal(x.Data, y.Data) {
				return old, empty, fmt.Errorf("未选择的关联项也会变化，请同时勾选 %s · %s", x.Module, x.Label)
			}
		}
	}
	if err := checkBackupReferences(next); err != nil {
		return old, empty, err
	}
	next.Revision, next.DNSRevision = old.Revision, old.DNSRevision
	d := CompareBackups(old, next)
	d.assess(old, next, full, cross, now)
	if in.Backup.Meta == nil {
		d.Warnings = append(d.Warnings, "旧版备份不含来源信息，缺少的可选配置按默认规则处理")
	}
	return next, d, nil
}

func checkBackupReferences(s State) error {
	views := map[string]bool{"": true}
	groups := map[string]bool{}
	common := map[string]CommonRecord{}
	records := map[string]Record{}
	reverse := map[string]bool{}
	for _, v := range s.Views {
		views[v.Name] = true
	}
	for _, v := range s.Groups {
		groups[v.Name] = true
	}
	for _, v := range s.CommonRecords {
		common[v.ID] = v
	}
	for _, v := range s.Records {
		records[v.ID] = v
	}
	var warnings []string
	add := func(f string, v ...any) {
		if len(warnings) < 12 {
			warnings = append(warnings, fmt.Sprintf(f, v...))
		}
	}
	view := func(name, v string) {
		if !views[v] {
			add("%s 需要视图 %s", name, v)
		}
	}
	for _, v := range s.Records {
		view(v.Name, v.View)
		if v.CommonRecordID != "" {
			x, ok := common[v.CommonRecordID]
			if !ok || !strings.EqualFold(v.Type, x.Type) || v.Value != x.Value {
				add("%s 与常用记录 %s 的关联不一致", v.Name, v.CommonRecordID)
			}
		}
		if v.ReverseOf != "" {
			x, ok := records[v.ReverseOf]
			n, e := dns.ReverseAddr(x.Value)
			if reverse[v.ReverseOf] || !ok || e != nil || v.Type != "PTR" || x.View != v.View || Name(v.Name) != Name(n) || Name(x.Name) != Name(v.Value) || (x.Type != "A" && x.Type != "AAAA") {
				add("PTR %s 与正向记录 %s 不匹配", v.Name, v.ReverseOf)
			}
			reverse[v.ReverseOf] = true
		}
	}
	for _, x := range s.Blocks {
		view(x.Name, x.View)
	}
	for _, x := range s.Zones {
		view(x.Name, x.View)
	}
	for _, x := range s.Forwards {
		view(x.Suffix, x.View)
		if !groups[x.Group] {
			add("条件转发 %s 需要上游组 %s", x.Suffix, x.Group)
		}
	}
	for _, x := range s.Policies {
		view(x.Suffix, x.View)
		if x.Action == "forward" && !groups[x.Value] {
			add("访问策略 %s 需要上游组 %s", x.Suffix, x.Value)
		}
	}
	if len(warnings) != 0 {
		return errors.New("请同时选择关联条目并核对引用 · " + strings.Join(warnings, "；"))
	}
	return nil
}
