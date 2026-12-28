// Copyright (c) 2026 Hazx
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
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
)

type cacheFilter struct {
	ID      string `json:"id,omitempty"`
	Source  string `json:"source,omitempty"`
	Backend string `json:"backend,omitempty"`
	Type    string `json:"type,omitempty"`
	Name    string `json:"name,omitempty"`
	Zone    string `json:"zone,omitempty"`
	View    string `json:"view,omitempty"`
	State   string `json:"state,omitempty"`
	Search  string `json:"search,omitempty"`
	All     bool   `json:"all,omitempty"`
	prefix  netip.Prefix
}

func (f *cacheFilter) normalize(clear bool) error {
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
	case "", "active", "expired", "negative":
	default:
		return errors.New("缓存状态无效")
	}
	if clear {
		empty := f.ID == "" && f.Backend == "" && f.Name == "" && f.Zone == "" && f.Type == "" && f.View == "" && f.Source == "" && f.State == ""
		if f.Search != "" || f.All != empty {
			return errors.New("清理必须指定明确的条件，不能以搜索词或空条件清理全部")
		}
	}
	return nil
}
func (f cacheFilter) match(x *cachedReply, at time.Time) bool {
	if f.ID != "" && f.ID != x.id || f.Backend != "" && f.Backend != x.Backend || f.Type != "" && f.Type != x.Type || f.Name != "" && f.Name != x.Name || f.Zone != "" && !model.Under(x.Name, f.Zone) {
		return false
	}
	if f.View != "" && !(f.View == "@default" && x.view == "") && f.View != x.view {
		return false
	}
	if f.prefix.IsValid() && !f.prefix.Contains(x.source) {
		return false
	}
	expired := !at.Before(x.Expires)
	if f.State == "expired" && !expired || f.State == "active" && expired || f.State == "negative" && !x.negative {
		return false
	}
	if f.Search != "" && !strings.Contains(x.Name, f.Search) && !strings.Contains(x.source.String(), f.Search) && !strings.Contains(strings.ToLower(cacheAnswer(x)), f.Search) {
		return false
	}
	return true
}
func cacheAnswer(x *cachedReply) string {
	var m dns.Msg
	if m.Unpack(x.wire) != nil {
		return "—"
	}
	if m.Rcode == dns.RcodeNameError {
		return "NXDOMAIN"
	}
	if len(m.Answer) == 0 {
		return "NODATA"
	}
	var vals []string
	for _, rr := range m.Answer {
		v := strings.SplitN(rr.String(), "\t", 5)
		vals = append(vals, v[len(v)-1])
		if len(vals) >= 8 {
			break
		}
	}
	answer := strings.Join(vals, " · ")
	if len(answer) > 2048 {
		answer = answer[:2048] + "…"
	}
	return answer
}

type cachePage struct {
	Budget  int64            `json:"budget"`
	Used    int64            `json:"used"`
	Items   []map[string]any `json:"items"`
	Total   int              `json:"total"`
	Expired int              `json:"expired"`
	Entries int              `json:"entries"`
	Matched int              `json:"matched"`
	Cleared int              `json:"cleared"`
}
type cacheSample struct {
	x           *cachedReply
	last        time.Time
	hits, stale uint64
}

// 以写入序号和预览时刻约束删除范围。分段复制元数据，DNS 解包、过滤和格式化都在锁外做。
func (c *Cache) walk(ctx context.Context, f cacheFilter, at time.Time, until uint64, offset, limit int, remove bool) (cachePage, error) {
	var result cachePage
	for i := range c.Shards {
		sh := &c.Shards[i]
		sh.RLock()
		size := len(sh.order)
		sh.RUnlock()
		for first := 0; first < size; first += 128 {
			if !remove && ctx.Err() != nil {
				return result, ctx.Err()
			}
			var buf [128]cacheSample
			n := 0
			sh.RLock()
			for _, x := range sh.order[first:min(size, first+128)] {
				if x != nil && x.sequence <= until {
					buf[n] = cacheSample{x, x.lastUsed, x.hits, x.staleHits}
					n++
				}
			}
			sh.RUnlock()
			var batch []*cachedReply
			for _, row := range buf[:n] {
				x := row.x
				result.Entries++
				if !at.Before(x.Expires) {
					result.Expired++
				}
				if !f.match(x, at) {
					continue
				}
				result.Matched++
				if remove {
					batch = append(batch, x)
					continue
				}
				if result.Matched <= offset || len(result.Items) >= limit {
					continue
				}
				result.Items = append(result.Items, map[string]any{"id": x.id, "name": x.Name, "type": x.Type, "backend": x.Backend, "view": x.view, "source": x.source.String(), "answer": cacheAnswer(x), "created": x.Created.Unix(), "expires": x.Expires.Unix(), "ttl": max(0, int64(x.Expires.Sub(at).Seconds())), "last": row.last.Unix(), "hits": row.hits, "stale_hits": row.stale, "expired": !at.Before(x.Expires), "negative": x.negative, "version": x.Version})
			}
			if len(batch) > 0 {
				c.mu.Lock()
				sh.Lock()
				for _, x := range batch {
					if elem := sh.items[x.key]; elem != nil && elem.Value == x {
						c.remove(sh, elem)
						result.Cleared++
					}
				}
				sh.Unlock()
				c.mu.Unlock()
			}
		}
	}
	c.mu.Lock()
	result.Budget = c.budget
	result.Used = c.used
	c.mu.Unlock()
	result.Total = result.Entries - result.Expired
	return result, nil
}
func (c *Cache) watermark() uint64 { c.mu.Lock(); defer c.mu.Unlock(); return c.sequence }

type cacheOp struct {
	ID, Actor, Token string
	Filter           cacheFilter
	Page, Size       int
}
type cachePlan struct {
	cmd    cacheOp
	at     time.Time
	until  uint64
	outage bool
	result *cachePage
}
type cacheManager struct {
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
	if !a.TryLock() {
		platform.Error(w, 429, errors.New("网关正在处理缓存操作，请稍后重试"))
		return
	}
	defer a.Unlock()
	now := time.Now()
	if a.plans == nil {
		a.plans = make(map[string]*cachePlan)
	}
	for id, p := range a.plans {
		if now.Sub(p.at) > 30*time.Minute {
			delete(a.plans, id)
		}
	}
	if op == "query" {
		if err := q.Filter.normalize(false); err != nil {
			platform.Error(w, 400, err)
			return
		}
		if q.Size <= 0 || q.Size > 200 {
			q.Size = 25
		}
		if q.Page < 1 || q.Page > 100000000 {
			q.Page = 1
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		result, e := g.Cache.walk(ctx, q.Filter, now, g.Cache.watermark(), (q.Page-1)*q.Size, q.Size, false)
		if e != nil {
			platform.Error(w, 503, errors.New("缓存检索超时，请缩小范围"))
			return
		}
		platform.JSON(w, 200, result)
		return
	}
	if q.Actor == "" || len(q.Actor) > 256 || q.ID == "" || len(q.ID) > 128 {
		platform.Error(w, 400, errors.New("需要操作人及操作 ID"))
		return
	}
	p := a.plans[q.ID]
	if op == "receipt" {
		if p == nil || p.cmd.Actor != q.Actor || p.result == nil {
			platform.JSON(w, 200, map[string]bool{"found": false})
			return
		}
		platform.JSON(w, 200, map[string]any{"found": true, "result": "success", "cleared": p.result.Cleared})
		return
	}
	if err := q.Filter.normalize(true); err != nil {
		platform.Error(w, 400, err)
		return
	}
	outage := true
	for _, h := range g.statuses() {
		if h.Healthy {
			outage = false
		}
	}
	if op == "preview" {
		if p != nil && (p.cmd.Actor != q.Actor || p.cmd.Filter != q.Filter || p.result != nil) {
			platform.Error(w, 409, errors.New("操作标识已被使用，请核对操作结果"))
			return
		}
		if len(a.plans) >= 2048 {
			platform.Error(w, 429, errors.New("缓存操作过于频繁"))
			return
		}
		until := g.Cache.watermark()
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		result, e := g.Cache.walk(ctx, q.Filter, now, until, 0, 0, false)
		if e != nil {
			platform.Error(w, 503, e)
			return
		}
		var nonce [20]byte
		if _, e = rand.Read(nonce[:]); e != nil {
			platform.Error(w, 500, e)
			return
		}
		q.Token = hex.EncodeToString(nonce[:])
		a.plans[q.ID] = &cachePlan{cmd: q, until: until, at: now, outage: outage}
		platform.JSON(w, 200, map[string]any{"count": result.Matched, "token": q.Token, "outage": outage, "filter": q.Filter})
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
	if now.Sub(p.at) > 2*time.Minute || outage != p.outage {
		platform.Error(w, 409, errors.New("预览已过期或故障模式改变，请重新预览"))
		return
	}
	result, e := g.Cache.walk(r.Context(), p.cmd.Filter, p.at, p.until, 0, 0, true)
	if e != nil {
		platform.Error(w, 500, e)
		return
	}
	p.result = &result
	fmt.Printf("缓存清理 操作者=%q 操作ID=%q 清理条数=%d\n", q.Actor, q.ID, result.Cleared)
	platform.JSON(w, 200, result)
}
