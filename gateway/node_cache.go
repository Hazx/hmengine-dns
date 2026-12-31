// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
)

type cacheFilter struct {
	ID             string `json:"id,omitempty"`
	Source         string `json:"source,omitempty"`
	Backend        string `json:"backend,omitempty"`
	Type           string `json:"type,omitempty"`
	Name           string `json:"name,omitempty"`
	Zone           string `json:"zone,omitempty"`
	View           string `json:"view,omitempty"`
	State          string `json:"state,omitempty"`
	Origin         string `json:"origin,omitempty"`
	Usable         string `json:"usable,omitempty"`
	Search         string `json:"search,omitempty"`
	IncludeAliases bool   `json:"include_aliases,omitempty"`
	All            bool   `json:"all,omitempty"`
	prefix         netip.Prefix
}

func (f *cacheFilter) normalize(clear bool) error {
	if len(f.ID)+len(f.Source)+len(f.Backend)+len(f.Type)+len(f.Name)+len(f.Zone)+len(f.View)+len(f.State)+len(f.Origin)+len(f.Usable)+len(f.Search) > 4096 {
		return errors.New("缓存检索条件过长")
	}
	f.Search = strings.ToLower(strings.TrimSpace(f.Search))
	f.Type = strings.ToUpper(strings.TrimSpace(f.Type))
	if f.Type != "" && dns.StringToType[f.Type] == 0 {
		return errors.New("记录类型无效")
	}
	for _, name := range []*string{&f.Zone, &f.Name} {
		if *name != "" {
			s := model.Name(*name)
			if _, ok := dns.IsDomainName(s); !ok || s == "." || strings.ContainsAny(s, "* /\\") {
				return errors.New("请输入有效的域名或区域，清空缓存请明确选择全部")
			}
			*name = s
		}
	}
	if f.IncludeAliases && (f.ID != "" || f.Name == "" && f.Zone == "") {
		return errors.New("关联别名需指定域名或区域，不能同时选择单条缓存")
	}
	if f.Source != "" {
		if ip, e := netip.ParseAddr(f.Source); e == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			f.prefix = netip.PrefixFrom(ip, ip.BitLen())
		} else {
			p, e := netip.ParsePrefix(f.Source)
			if e != nil || p.Addr().Is4In6() || p != p.Masked() {
				return errors.New("请填写来源 IP 或对齐的 CIDR 网段")
			}
			f.prefix = p
		}
	}
	switch f.State {
	case "", "active", "expired", "positive", "negative", "business", "stale", "changed", "denied":
	default:
		return errors.New("缓存状态无效")
	}
	if f.Origin != "" && f.Origin != "local" && f.Origin != "upstream" || f.Usable != "" && f.Usable != "yes" && f.Usable != "no" {
		return errors.New("缓存来源或故障可用状态无效")
	}
	if clear {
		empty := *f == (cacheFilter{All: f.All})
		if f.Search != "" || f.All != empty {
			return errors.New("清理必须指定明确的条件，不能以搜索词或空条件清理全部")
		}
	}
	return nil
}

func (f cacheFilter) nameMatches(name string) bool {
	return (f.Name == "" || f.Name == name) && (f.Zone == "" || model.Under(name, f.Zone))
}

func (f cacheFilter) dynamic() bool {
	return f.Usable != "" || f.State == "business" || f.State == "stale" || f.State == "changed" || f.State == "denied"
}

func cacheOrigin(x *cachedReply) string {
	if x.receipt.Group != "" {
		return "upstream"
	}
	return "local"
}

func isUsable(state string) bool { return state == "fresh" || state == "stale" }

// 搜索词只用于列表。关联别名扩大名称匹配范围，不改变后端、类型、来源或视图条件。
func (f cacheFilter) matches(x *cachedReply, at time.Time, state string) bool {
	if f.ID != "" && f.ID != x.id || f.Backend != "" && f.Backend != x.Backend || f.Type != "" && f.Type != x.Type || f.Origin != "" && f.Origin != cacheOrigin(x) {
		return false
	}
	if f.View != "" && !(f.View == "@default" && x.view == "") && f.View != x.view || f.prefix.IsValid() && !f.prefix.Contains(x.source) {
		return false
	}
	expired := !at.Before(x.Expires)
	if f.State == "expired" && !expired || f.State == "active" && expired || f.State == "negative" && !x.negative || f.State == "positive" && x.negative {
		return false
	}
	switch f.State {
	case "business", "stale", "changed", "denied":
		if state != f.State {
			return false
		}
	}
	if f.Usable != "" && (f.Usable == "yes") != isUsable(state) {
		return false
	}
	if f.nameMatches(x.Name) {
		return true
	}
	if f.IncludeAliases {
		for _, target := range x.aliases {
			if f.nameMatches(target) {
				return true
			}
		}
	}
	return false
}

type cacheOp struct {
	ID, Actor, Token string
	Filter           cacheFilter
	Page, Size       int
	Sort             string
	Desc             bool
}

type cachePlan struct {
	cmd    cacheOp
	at     time.Time
	until  uint64
	outage bool
	epoch  uint64
	count  int
	// 可用性等动态条件需额外固定命中集合。只持有位图，不拖住被淘汰的报文和策略快照。
	selected *cacheBits
	result   *cachePage
}

type cacheManager struct {
	controls sync.Mutex
	readers  atomic.Int32
	search   atomic.Pointer[cacheSearch]
	sync.Mutex
	plans map[string]*cachePlan
}

func (g *Gateway) cacheAPI(w http.ResponseWriter, r *http.Request) {
	var q cacheOp
	if e := platform.Decode(w, r, &q); e != nil {
		platform.Error(w, 400, e)
		return
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/cache/")
	a := &g.cacheAdmin
	if op == "query" {
		if err := q.Filter.normalize(false); err != nil {
			platform.Error(w, 400, err)
			return
		}
		switch q.Sort {
		case "", "hits", "last", "ttl", "bytes":
		default:
			platform.Error(w, 400, errors.New("缓存排序字段无效"))
			return
		}
		if q.Size <= 0 || q.Size > 200 {
			q.Size = 25
		}
		if q.Page < 1 || q.Page > 100000000 {
			q.Page = 1
		}
		if a.readers.Add(1) > 2 {
			a.readers.Add(-1)
			platform.Error(w, 429, errors.New("网关缓存检索繁忙，请稍后重试"))
			return
		}
		defer a.readers.Add(-1)
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		result, e := g.cacheBrowse(ctx, q, nil)
		if e != nil {
			platform.Error(w, 503, e)
			return
		}
		platform.JSON(w, 200, result)
		return
	}
	if q.Actor == "" || len(q.Actor) > 256 || q.ID == "" || len(q.ID) > 128 {
		platform.Error(w, 400, errors.New("需要操作人及操作 ID"))
		return
	}
	// 核对回执与长时间的检索、清理互不阻塞。预览和执行在单网关上仍然串行。
	if op == "receipt" {
		a.Lock()
		var receipt *cachePage
		if p := a.plans[q.ID]; p != nil && p.cmd.Actor == q.Actor && time.Since(p.at) <= 30*time.Minute {
			receipt = p.result
		}
		a.Unlock()
		if receipt == nil {
			platform.JSON(w, 200, map[string]bool{"found": false})
		} else {
			platform.JSON(w, 200, receipt)
		}
		return
	}
	if !a.controls.TryLock() {
		platform.Error(w, 429, errors.New("网关正在处理缓存操作，请稍后重试"))
		return
	}
	defer a.controls.Unlock()
	if err := q.Filter.normalize(true); err != nil {
		platform.Error(w, 400, err)
		return
	}
	now := time.Now()
	a.Lock()
	if a.plans == nil {
		a.plans = make(map[string]*cachePlan)
	}
	var retained int
	for id, p := range a.plans {
		if now.Sub(p.at) > 30*time.Minute || p.result == nil && now.Sub(p.at) > 2*time.Minute {
			delete(a.plans, id)
		} else if p.selected != nil && id != q.ID {
			retained += p.selected.bytes
		}
	}
	p := a.plans[q.ID]
	full := len(a.plans) >= 2048
	a.Unlock()
	outage, epoch := g.outageSnapshot()
	if op == "preview" {
		if p != nil && (p.cmd.Actor != q.Actor || p.cmd.Filter != q.Filter || p.result != nil) {
			platform.Error(w, 409, errors.New("操作标识已被使用，请核对操作结果"))
			return
		}
		if p == nil && full {
			platform.Error(w, 429, errors.New("缓存操作过于频繁"))
			return
		}
		q.Sort = ""
		p = &cachePlan{cmd: q, at: now, until: g.Cache.watermark(), outage: outage, epoch: epoch}
		if q.Filter.dynamic() {
			p.selected = &cacheBits{limit: (8 << 20) - retained}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		result, e := g.cacheBrowse(ctx, q, p)
		if e != nil {
			platform.Error(w, 503, e)
			return
		}
		if changed, seq := g.outageSnapshot(); changed != outage || seq != epoch {
			platform.Error(w, 409, errors.New("故障模式已改变，请重新预览"))
			return
		}
		var nonce [20]byte
		if _, e = rand.Read(nonce[:]); e != nil {
			platform.Error(w, 500, e)
			return
		}
		p.cmd.Token = hex.EncodeToString(nonce[:])
		p.count = result.Matched
		a.Lock()
		a.plans[q.ID] = p
		a.Unlock()
		platform.JSON(w, 200, map[string]any{"count": result.Matched, "bytes": result.MatchedBytes, "usable": result.MatchedUsable, "alias_count": result.AliasCount, "token": p.cmd.Token, "outage": outage, "filter": q.Filter})
		return
	}
	if p == nil || p.cmd.Actor != q.Actor || p.cmd.Token != q.Token || p.cmd.Filter != q.Filter {
		platform.Error(w, 409, errors.New("缓存预览与提交范围不符"))
		return
	}
	if p.result != nil {
		platform.JSON(w, 200, p.result)
		return
	}
	if outage != p.outage || epoch != p.epoch {
		a.Lock()
		delete(a.plans, q.ID)
		a.Unlock()
		platform.Error(w, 409, errors.New("预览已过期或故障模式改变，请重新预览"))
		return
	}
	// 一旦执行，不因客户端断线而丢弃结果，使用原操作 ID 核对。
	result := g.executeCachePlan(p)
	a.Lock()
	p.selected = nil
	p.result = &result
	a.Unlock()
	fmt.Printf("缓存清理 操作者=%q 操作ID=%q 预计=%d 清理=%d 跳过=%d 结果=%s\n", q.Actor, q.ID, result.Expected, result.Cleared, result.Skipped, result.Result)
	platform.JSON(w, 200, result)
}
