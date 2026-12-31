// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

// 管理索引按业务快照复用，不参与解析。切换快照后在首次查询时重建。
type workCatalog struct {
	mu       sync.Mutex
	index    *workIndex
	readers  atomic.Int32
	checking atomic.Bool
}
type workItem struct {
	Page     string `json:"page"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	Level    string `json:"level,omitempty"`
	Detail   string `json:"detail,omitempty"`
	text     string
	networks []netip.Prefix
	data     any
}
type workIndex struct {
	base   *model.State
	state  model.State
	rows   []workItem
	by     map[string]int
	links  map[int][]int
	blocks *model.BlockIndex
	access *model.AccessIndex
	zones  model.ZoneIndex
}
type workQuery struct {
	Mode, Search, Page, Kind, ID, Actor, Fingerprint string
	Offset, Limit                                    int
	Revision                                         uint64
}

func workShort(s string) string {
	if len(s) <= 160 {
		return s
	}
	r := []rune(s)
	if len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}
func buildWork(src *model.State) *workIndex {
	s := *src
	s.RoutingIDs()
	s.Zones = model.ZoneIDs(s.Zones)
	s.Policies = model.AccessIDs(s.Policies)
	s.SourceRules = s.Sources()
	idx := &workIndex{base: src, state: s, by: map[string]int{}, links: map[int][]int{}, zones: model.IndexZones(s.Zones)}
	idx.blocks, _ = model.NewBlockPolicy(s).Compile()
	idx.access, _ = s.AccessSnapshot().Compile()
	add := func(page, kind, id, title, hint string, disabled bool, v any, nets ...string) int {
		extra := ""
		switch item := v.(type) {
		case model.Record:
			extra = strings.Join([]string{item.Owner, item.Project, item.Remark, item.CreatedBy}, " ")
		case model.CommonRecord:
			extra = strings.Join([]string{item.Owner, item.Remark, item.CreatedBy}, " ")
		case model.View:
			extra = strings.Join([]string{item.Owner, item.Project, item.Remark}, " ")
		case model.Zone:
			extra = strings.Join([]string{item.Owner, item.Project, item.Remark, strings.Join(item.NS, " ")}, " ")
		case model.Block:
			extra = strings.Join([]string{item.Owner, item.SourceID, item.OtherSources, item.Remark}, " ")
		case model.Group:
			extra = item.Remark + " " + strings.Join(item.FallbackServers, " ")
		case model.Forward:
			extra = item.Remark
		case model.Policy:
			extra = strings.Join([]string{item.Owner, item.Project, item.Remark, item.Value, strings.Join(item.Addresses, " ")}, " ")
		}
		row := workItem{Page: page, Kind: kind, ID: id, Title: workShort(title), Subtitle: workShort(hint), Disabled: disabled, data: v, text: strings.ToLower(title + " " + hint + " " + id + " " + extra)}
		for _, n := range nets {
			if p, e := netip.ParsePrefix(n); e == nil {
				row.networks = append(row.networks, p)
			}
		}
		i := len(idx.rows)
		idx.by[kind+"/"+id] = i
		idx.rows = append(idx.rows, row)
		return i
	}
	views := map[string]string{}
	groups := map[string]string{}
	for _, v := range s.Views {
		v.ID = model.ViewKey(v)
		views[v.Name] = v.ID
		add("views", "views", v.ID, v.Name, strings.Join(v.CIDRs, " · "), v.Disabled, v, v.CIDRs...)
	}
	for _, g := range s.Groups {
		groups[g.Name] = g.ID
		add("routing", "groups", g.ID, g.Name, strings.Join(g.Servers, " · "), g.Disabled, g)
	}
	view := func(i int, name string) {
		if name != "" {
			idx.link(i, "views", views[name])
		}
	}
	for _, f := range s.Forwards {
		i := add("routing", "forwards", f.ID, f.Suffix, f.View+" → "+f.Group, f.Disabled, f)
		view(i, f.View)
		idx.link(i, "groups", groups[f.Group])
	}
	for _, z := range s.Zones {
		i := add("zones", "zones", z.ID, z.Name, z.View, z.Disabled, z)
		view(i, z.View)
	}
	for _, p := range s.SourceRules {
		add("policies", "source_rules", p.ID, p.Label(), p.Action, p.Disabled, p, p.CIDR)
	}
	for _, p := range s.Policies {
		i := add("policies", "policies", p.ID, p.Label(), p.Action+" "+p.View, p.Disabled, p)
		if p.Action == "forward" {
			idx.link(i, "groups", groups[p.Value])
		}
		view(i, p.View)
	}
	for _, b := range s.Blocks {
		i := add("blocks", "blocks", b.ID, b.Name, strings.TrimSpace(b.Category+" "+b.Source+" "+b.View), b.Disabled, b)
		view(i, b.View)
	}
	for _, r := range s.CommonRecords {
		i := r.Name
		if i == "" {
			i = r.Value
		}
		add("common_records", "common_records", r.ID, i, r.Type+" · "+r.Value+" "+r.Project, r.Disabled, r)
	}
	for _, r := range s.Records {
		i := add("records", "records", r.ID, r.Name, r.Type+" · "+r.Value+" "+r.View, r.Disabled, r)
		view(i, r.View)
		idx.link(i, "common_records", r.CommonRecordID)
		if z := idx.zones.Match(r.Name, r.View); z != nil {
			idx.link(i, "zones", z.ID)
		}
	}
	for _, r := range s.Records {
		idx.link(idx.by["records/"+r.ID], "records", r.ReverseOf)
	}
	return idx
}
func (x *workIndex) link(i int, kind, id string) {
	if id == "" {
		return
	}
	if j, ok := x.by[kind+"/"+id]; ok && i != j {
		x.links[i] = append(x.links[i], j)
		x.links[j] = append(x.links[j], i)
	}
}
func (x *workIndex) related(ctx context.Context, i int, now int64) map[int]bool {
	set := map[int]bool{}
	for _, j := range x.links[i] {
		set[j] = true
	}
	ref := x.rows[i]
	emit := func(k int, kind, id string) {
		if j, ok := x.by[kind+"/"+id]; ok {
			if i == k {
				set[j] = true
			}
			if i == j {
				set[k] = true
			}
		}
	}
	if slices.Contains([]string{"records", "blocks", "policies", "forwards"}, ref.Kind) {
		for _, r := range x.state.Records {
			if ctx.Err() != nil {
				break
			}
			k := x.by["records/"+r.ID]
			if ref.Kind == "records" && k != i {
				continue
			}
			if x.blocks != nil {
				if b := x.blocks.Decide(r.Name, r.View, now); b != nil {
					emit(k, "blocks", b.ID)
				}
			}
			if x.access != nil {
				if p := x.access.Domain(r.Name, r.View, dns.StringToType[r.Type], now); p != nil {
					emit(k, "policies", p.ID)
				}
			}
			if f := model.MatchForward(x.state.Forwards, r.Name, r.View); f >= 0 {
				emit(k, "forwards", x.state.Forwards[f].ID)
			}
		}
	}
	delete(set, i)
	return set
}
func (b *Backend) workspaceRead(w http.ResponseWriter, r *http.Request) {
	var q workQuery
	if err := platform.Decode(w, r, &q); err != nil || len(q.Search) > 512 || q.Offset < 0 || q.Offset > 1000000 || q.Limit < 0 || q.Limit > 100 || len(q.ID) > 256 {
		platform.Error(w, 400, errors.New("查询参数不正确"))
		return
	}
	if q.Mode == "receipt" {
		if len(q.Fingerprint) != 64 || q.ID == "" || q.Actor == "" {
			platform.Error(w, 400, errors.New("缺少回执参数"))
			return
		}
		b.recordResult(w, q.ID, q.Actor, q.Fingerprint, true)
		return
	}
	c := &b.workspace
	if c.readers.Add(1) > 8 {
		c.readers.Add(-1)
		platform.Error(w, 429, errors.New("查询繁忙，请稍后重试"))
		return
	}
	defer c.readers.Add(-1)
	c.mu.Lock()
	s := b.Store.State.Load()
	if c.index == nil || c.index.base != s {
		c.index = buildWork(s)
	}
	x := c.index
	c.mu.Unlock()
	if q.Revision != 0 && q.Revision != s.Revision {
		platform.Error(w, 409, errors.New("业务数据已经更新，请重新读取"))
		return
	}
	ctx := r.Context()
	now := time.Now().Unix()
	if q.Mode == "check" {
		if !c.checking.CompareAndSwap(false, true) {
			platform.Error(w, 429, errors.New("当前已有检查运行中"))
			return
		}
		defer c.checking.Store(false)
		result := x.check(ctx, now)
		if ctx.Err() == nil {
			platform.JSON(w, 200, result)
		}
		return
	}
	if q.Limit == 0 {
		q.Limit = 6
	}
	term := strings.ToLower(strings.TrimSpace(q.Search))
	ip, _ := netip.ParseAddr(term)
	var refs map[int]bool
	out := map[string]any{"revision": s.Revision, "dns_revision": s.DNSRevision}
	if q.Mode == "links" || q.Mode == "detail" {
		i, ok := x.by[q.Kind+"/"+q.ID]
		if !ok {
			platform.Error(w, 404, errors.New("对象已移除，请刷新"))
			return
		}
		row := x.rows[i]
		out["subject"] = row
		out["object"] = row.data
		if q.Mode == "detail" {
			platform.JSON(w, 200, out)
			return
		}
		refs = x.related(ctx, i, now)
	} else if q.Mode != "search" || term == "" {
		platform.Error(w, 400, errors.New("请输入搜索内容"))
		return
	}
	items := []workItem{}
	counts := map[string]int{}
	for i, v := range x.rows {
		if i%256 == 0 && ctx.Err() != nil {
			return
		}
		if q.Page != "" && q.Page != v.Page {
			continue
		}
		if refs != nil {
			if !refs[i] {
				continue
			}
		} else if !strings.Contains(v.text, term) && !(ip.IsValid() && slices.ContainsFunc(v.networks, func(p netip.Prefix) bool { return p.Contains(ip.Unmap()) })) {
			continue
		}
		counts[v.Page]++
		if n := counts[v.Page] - q.Offset; n > 0 && n <= q.Limit {
			items = append(items, v)
		}
	}
	out["counts"] = counts
	out["items"] = items
	platform.JSON(w, 200, out)
}
