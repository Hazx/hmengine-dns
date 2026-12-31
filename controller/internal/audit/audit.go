// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

// Package audit 定义审计摘要、过滤条件和分段明细协议。
package audit

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

type Row struct {
	ID       string  `json:"id"`
	At       int64   `json:"at"` // 北京时间展示，传输 Unix 毫秒
	Actor    string  `json:"actor"`
	Action   string  `json:"action"`
	Category string  `json:"category"`
	Object   string  `json:"object,omitempty"`
	Result   string  `json:"result"`
	Risk     string  `json:"risk"`
	Revision uint64  `json:"revision,omitempty"`
	DNS      *uint64 `json:"dns,omitempty"`
	Count    int     `json:"count,omitempty"`
	Affected int     `json:"affected,omitempty"`
	Added    int     `json:"added,omitempty"`
	Changed  int     `json:"changed,omitempty"`
	Removed  int     `json:"removed,omitempty"`
	Source   string  `json:"source,omitempty"`
	Node     string  `json:"node,omitempty"`
	IP       string  `json:"ip,omitempty"`
	Duration *int64  `json:"duration,omitempty"`
	Hash     string  `json:"hash,omitempty"`
	Pending  bool    `json:"pending,omitempty"`
	Related  string  `json:"related,omitempty"`
}
type Filter struct {
	From, To                                                  int64
	Search, Actor, Category, Action, Result, Risk, Source, IP string
	Min, Max, Low, High                                       *int64
}
type Query struct {
	Keys                                 map[string]string
	Packed                               bool
	Mode, ID, Hash, Search, Kind, Change string
	Filter                               Filter
	At                                   int64
	Cursor                               string
	Limit, Page, Size                    int
}
type Change struct {
	Kind   string          `json:"kind"`
	ID     string          `json:"id"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}
type Delta struct {
	Change
	Index     int             `json:"index"`
	Object    string          `json:"object"`
	Op        string          `json:"op"`
	Target    string          `json:"target"`
	Current   json.RawMessage `json:"current,omitempty"`
	CanBefore bool            `json:"can_before,omitempty"`
	CanAfter  bool            `json:"can_after,omitempty"`
}
type Detail struct {
	Changes  []Delta `json:"changes"`
	Total    int     `json:"total"`
	Page     int     `json:"page"`
	Note     string  `json:"note,omitempty"`
	Result   string  `json:"result,omitempty"`
	Revision uint64  `json:"revision,omitempty"`
}

func Present(raw []byte) bool { return len(raw) > 0 && string(raw) != "null" }
func (c Change) Operation() string {
	if !Present(c.Before) {
		return "create"
	}
	if !Present(c.After) {
		return "delete"
	}
	return "edit"
}
func (c Change) Identity() (id, label string) {
	raw := c.After
	if !Present(raw) {
		raw = c.Before
	}
	var v struct{ ID, Name, Suffix, CIDR, Type, Value, View string }
	_ = json.Unmarshal(raw, &v)
	id = v.ID
	if id == "" {
		id = strings.Trim(c.ID, "\"")
	}
	label = v.Name
	if label == "" {
		label = v.Suffix
	}
	if label == "" {
		label = v.CIDR
	}
	if label == "" {
		label = v.Value
	}
	if label == "" {
		label = id
	}
	if label == "" {
		label = c.Kind
	}
	if v.Type != "" {
		label += " · " + v.Type
	}
	if v.View != "" {
		label += " · " + v.View
	}
	return id, Short(label, 180)
}
func Short(v string, n int) string {
	if len(v) <= n {
		return v
	}
	for n > 0 && !utf8.RuneStart(v[n]) {
		n--
	}
	return v[:n] + "…"
}
func Category(kind string) string {
	switch kind {
	case "record", "domain", "recycle_bin", "record_retention_days":
		return "record"
	case "common_record", "common_recycle_bin", "common_retention_days":
		return "common"
	case "group", "forward", "bootstrap_dns":
		return "routing"
	case "source_default", "source_rule", "allowed_cidrs":
		return "policy"
	case "zone", "view", "policy":
		return kind
	}
	if strings.HasPrefix(kind, "block") {
		return "block"
	}
	return "business"
}
func Risk(action string, count int) string {
	switch action {
	case "backup.restore", "switch.force", "clear.all", "audit.restore", "policy.source_default":
		return "high"
	case "diagnose", "refresh", "login", "logout", "expire", "routing.test", "routing.refresh", "backup.auto":
		return "normal"
	}
	if count >= 100 || count >= 10 && (strings.Contains(action, "delete") || strings.Contains(action, "purge")) || strings.Contains(action, "switch") || strings.Contains(action, "purge") {
		return "high"
	}
	if count <= 1 && (strings.HasSuffix(action, ".create") || strings.HasSuffix(action, ".copy")) {
		return "normal"
	}
	return "important"
}
func (r *Row) Describe(changes []Change) {
	var op string
	primary := ""
	mixed := false
	for _, c := range changes {
		if strings.Contains(c.Kind, "recycle_bin") || c.Kind == "block_batch" {
			continue
		}
		if primary != "" && primary != Category(c.Kind) {
			mixed = true
		}
		if primary == "" {
			primary = Category(c.Kind)
		}
		if op == "" {
			op = c.Operation()
		} else if op != c.Operation() {
			op = "update"
		}
		if r.Object == "" || Category(c.Kind) == r.Category && primary != r.Category {
			_, r.Object = c.Identity()
			if Category(c.Kind) == r.Category {
				primary = r.Category
			}
		}
		switch c.Operation() {
		case "create":
			r.Added++
		case "edit":
			r.Changed++
		case "delete":
			r.Removed++
		}
	}
	r.Count = r.Added + r.Changed + r.Removed
	if r.Count == 0 && len(changes) > 0 {
		r.Count = len(changes)
		_, r.Object = changes[0].Identity()
		primary = Category(changes[0].Kind)
	}
	if mixed && r.Action == "state.replace" {
		r.Category = "business"
		r.Object = "公共配置"
	}
	if r.Category == "" || r.Category == "state" {
		r.Category = primary
		if r.Category == "" {
			r.Category = "business"
		}
		if r.Action == "state.replace" && op != "" {
			r.Action = r.Category + "." + op
		}
	}
	if strings.HasSuffix(r.Action, ".save") && (op == "create" || op == "edit") {
		r.Action = r.Category + "." + op
	}
	if r.Object == "" {
		r.Object = r.Node
	}
	if r.Risk == "" {
		r.Risk = Risk(r.Action, max(r.Count, r.Affected))
	}
}
func (f Filter) Match(r Row) bool {
	if f.From > r.At || f.To > 0 && r.At > f.To || f.Actor != "" && f.Actor != r.Actor || f.Category != "" && f.Category != r.Category || f.Risk != "" && f.Risk != r.Risk || f.Result != "" && f.Result != r.Result && !(f.Result == "errors" && (r.Result == "failed" || r.Result == "denied" || r.Result == "timeout")) || f.Source != "" && r.Source != f.Source {
		return false
	}
	if f.Action != "" && r.Action != f.Action && !strings.HasSuffix(r.Action, "."+f.Action) {
		return false
	}
	num := int64(max(r.Affected, r.Count))
	return (f.Min == nil || num >= *f.Min) && (f.Max == nil || num <= *f.Max) && (f.Low == nil || int64(r.Revision) >= *f.Low) && (f.High == nil || int64(r.Revision) <= *f.High)
}
func (r Row) Searchable() string {
	return strings.ToLower(strings.Join([]string{r.ID, r.Node, r.Actor, r.Action, r.Object, r.Related, r.Category, fmt.Sprint(r.Revision)}, " "))
}
