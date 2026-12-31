// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"container/heap"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miekg/dns"
)

// 每槽两位。0 表示尚未检查，1 表示未命中，2 表示命中。
// 槽位一旦被复用，新的写入序号必定在原水位之后。
type cacheBits struct {
	rows         [cacheShards][]uint64
	bytes, limit int
}

func (b *cacheBits) get(shard, position int) uint64 {
	words := b.rows[shard]
	if position/32 >= len(words) {
		return 0
	}
	return (words[position/32] >> ((position % 32) * 2)) & 3
}
func (b *cacheBits) set(shard, position int, value uint64) bool {
	words := b.rows[shard]
	if position/32 >= len(words) {
		length := max(8, position/32+1, 2*len(words))
		delta := (length - len(words)) * 8
		if b.bytes+delta > b.limit {
			return false
		}
		b.bytes += delta
		dest := make([]uint64, length)
		copy(dest, words)
		b.rows[shard] = dest
		words = dest
	}
	words[position/32] |= value << ((position % 32) * 2)
	return true
}

type cacheSearch struct {
	needle string
	until  uint64
	cacheBits
}

// 搜索访问完整答案，列表仅展示摘要。按 ID 查看详情时保留全部资源记录。
func cacheAnswer(x *cachedReply, detail bool) (string, bool) {
	var m dns.Msg
	if m.Unpack(x.wire) != nil {
		return "—", false
	}
	var buf strings.Builder
	if m.Rcode == dns.RcodeNameError {
		buf.WriteString("NXDOMAIN")
	} else if x.negative || len(m.Answer) == 0 {
		buf.WriteString("NODATA")
	}
	for i, rr := range m.Answer {
		if !detail && i >= 8 {
			return buf.String() + "…", true
		}
		if buf.Len() != 0 {
			buf.WriteString(" · ")
		}
		// 常见地址直接转为值，避免格式化整条 RR 后再切掉名称、类型和 TTL。
		switch rr := rr.(type) {
		case *dns.A:
			buf.WriteString(rr.A.String())
		case *dns.AAAA:
			buf.WriteString(rr.AAAA.String())
		case *dns.CNAME:
			buf.WriteString(rr.Target)
		default:
			values := strings.SplitN(rr.String(), "\t", 5)
			buf.WriteString(values[len(values)-1])
		}
		if !detail && buf.Len() > 2048 {
			text := buf.String()[:2048]
			for len(text) > 0 && !utf8.ValidString(text) {
				text = text[:len(text)-1]
			}
			return text + "…", true
		}
	}
	return buf.String(), false
}

func (s *cacheSearch) matches(old *cacheSearch, i int, x *cachedReply) bool {
	var status uint64
	if old != nil && old.needle == s.needle && x.sequence <= old.until {
		status = old.get(i, x.position)
	}
	if status == 0 {
		var text [64]byte
		if strings.Contains(x.Name, s.needle) || strings.Contains(string(x.source.AppendTo(text[:0])), s.needle) {
			status = 2
		} else {
			full, _ := cacheAnswer(x, true)
			if strings.Contains(strings.ToLower(full), s.needle) {
				status = 2
			} else {
				status = 1
			}
		}
	}
	// 达到位图上限时只放弃加速，不能漏掉搜索结果。
	s.set(i, x.position, status)
	return status == 2
}

type cachePage struct {
	Schema        int              `json:"schema,omitempty"`
	Budget        int64            `json:"budget"`
	Used          int64            `json:"used"`
	Items         []map[string]any `json:"items"`
	Total         int              `json:"total"`
	Expired       int              `json:"expired"`
	Entries       int              `json:"entries"`
	Matched       int              `json:"matched"`
	Fresh         int              `json:"fresh"`
	Stale         int              `json:"stale"`
	HardExpired   int              `json:"hard_expired"`
	Negative      int              `json:"negative"`
	Usable        int              `json:"usable"`
	AliasCount    int              `json:"-"`
	MatchedUsable int              `json:"-"`
	MatchedBytes  int64            `json:"-"`
	Found         bool             `json:"found,omitempty"`
	Result        string           `json:"result,omitempty"`
	Expected      int              `json:"expected"`
	Cleared       int              `json:"cleared"`
	Skipped       int              `json:"skipped"`
	FreedBytes    int64            `json:"freed_bytes"`
}

type cacheSample struct {
	x           *cachedReply
	last        time.Time
	hits, stale uint64
}

func cacheSampleOf(x *cachedReply) cacheSample {
	return cacheSample{x, x.lastUsed, x.hits, x.staleHits}
}
func (row cacheSample) item(at time.Time, state string, detail bool) map[string]any {
	x := row.x
	answer, short := cacheAnswer(x, detail)
	return map[string]any{
		"id": x.id, "name": x.Name, "type": x.Type, "backend": x.Backend, "view": x.view, "source": x.source.String(),
		"answer": answer, "truncated": short, "created": x.Created.Unix(), "expires": x.Expires.Unix(),
		"ttl": max(0, int64(x.Expires.Sub(at)/time.Second)), "original_ttl": max(0, int64(x.Expires.Sub(x.Created)/time.Second)),
		"last": row.last.Unix(), "hits": row.hits, "stale_hits": row.stale, "expired": !at.Before(x.Expires), "negative": x.negative,
		"version": x.Version, "origin": cacheOrigin(x), "group": x.receipt.Group, "aliases": append([]string{}, x.aliases...),
		"hard_until": x.receipt.HardUntil, "bytes": x.bytes, "eligibility": state, "usable": isUsable(state),
	}
}

func (c *Cache) watermark() uint64 { c.mu.Lock(); defer c.mu.Unlock(); return c.sequence }

// 只在分片锁内复制一小批条目的引用和可变计数。位置和其他元数据写入后不变。
func (c *Cache) visit(ctx context.Context, until uint64, fn func(int, []cacheSample) error) error {
	var buf [128]cacheSample
	for i := range c.Shards {
		sh := &c.Shards[i]
		sh.RLock()
		size := len(sh.order)
		sh.RUnlock()
		for first := 0; first < size; first += len(buf) {
			if err := ctx.Err(); err != nil {
				return err
			}
			batch := buf[:0]
			sh.RLock()
			size = min(size, len(sh.order))
			if first < size {
				for _, x := range sh.order[first:min(size, first+len(buf))] {
					if x != nil && x.sequence <= until {
						batch = append(batch, cacheSampleOf(x))
					}
				}
			}
			sh.RUnlock()
			if len(batch) > 0 {
				if err := fn(i, batch); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func (p *cachePage) add(x *cachedReply, state string, at time.Time) {
	p.Entries++
	if at.Before(x.Expires) {
		p.Total++
	} else {
		p.Expired++
	}
	if x.negative {
		p.Negative++
	}
	switch state {
	case "fresh":
		p.Fresh++
		p.Usable++
	case "stale":
		p.Stale++
		p.Usable++
	case "business":
		p.HardExpired++
	}
}
func (g *Gateway) cacheInventory(ctx context.Context) map[string]any {
	hs, now := g.statuses(), time.Now()
	var page cachePage
	err := g.Cache.visit(ctx, g.Cache.watermark(), func(_ int, rows []cacheSample) error {
		for _, row := range rows {
			page.add(row.x, g.cacheEligibility(row.x, hs, now), now)
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return map[string]any{"usable": page.Usable, "expired": page.Expired, "hard_expired": page.HardExpired, "negative": page.Negative, "scanned_at": now.Unix()}
}

func (p *cachePage) remove(c *Cache, i int, batch []cacheSample) {
	if len(batch) == 0 {
		return
	}
	sh := &c.Shards[i]
	c.mu.Lock()
	sh.Lock()
	for _, row := range batch {
		if elem := sh.items[row.x.key]; elem != nil && elem.Value == row.x {
			c.remove(sh, elem)
			p.Cleared++
			p.FreedBytes += row.x.bytes
		}
	}
	sh.Unlock()
	c.mu.Unlock()
}

// 版本回收、兼容清理和只读同名统计只需不可变元数据，不触发完整的可用性推演。
func (c *Cache) walk(ctx context.Context, f cacheFilter, at time.Time, until uint64, offset, limit int, remove bool) (cachePage, error) {
	var page cachePage
	if remove {
		ctx = context.WithoutCancel(ctx)
	}
	err := c.visit(ctx, until, func(i int, rows []cacheSample) error {
		batch := rows[:0]
		for _, row := range rows {
			x := row.x
			page.add(x, "", at)
			if !f.matches(x, at, "") {
				continue
			}
			if f.Search != "" {
				answer, _ := cacheAnswer(x, true)
				if !strings.Contains(x.Name, f.Search) && !strings.Contains(x.source.String(), f.Search) && !strings.Contains(strings.ToLower(answer), f.Search) {
					continue
				}
			}
			page.Matched++
			if remove {
				batch = append(batch, row)
			} else if page.Matched > offset && len(page.Items) < limit {
				page.Items = append(page.Items, row.item(at, "", false))
			}
		}
		page.remove(c, i, batch)
		return nil
	})
	c.mu.Lock()
	page.Budget, page.Used = c.budget, c.used
	c.mu.Unlock()
	return page, err
}

// 排序只保存标量和槽位，不持有全部报文；分页边界之外只保留排名更靠前的项。
type cacheRank struct {
	value, sequence uint64
	slot            int
}
type rankedCache []cacheRank

func (r rankedCache) Len() int           { return len(r) }
func (r rankedCache) Less(i, j int) bool { return compareRank(r[i], r[j]) > 0 }
func (r rankedCache) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }
func (r *rankedCache) Push(x any)        { *r = append(*r, x.(cacheRank)) }
func (r *rankedCache) Pop() any          { last := len(*r) - 1; x := (*r)[last]; *r = (*r)[:last]; return x }
func compareRank(a, b cacheRank) int {
	if cmp := cmp.Compare(a.value, b.value); cmp != 0 {
		return cmp
	}
	return cmp.Compare(a.sequence, b.sequence)
}
func (row cacheSample) rank(i int, q cacheOp, at time.Time) cacheRank {
	x := row.x
	var v uint64
	switch q.Sort {
	case "hits":
		v = row.hits
	case "last":
		if row.hits != 0 {
			v = uint64(row.last.UnixNano())
		}
	case "ttl":
		v = uint64(max(0, x.Expires.Sub(at)))
	case "bytes":
		v = uint64(x.bytes)
	}
	if q.Desc {
		v = ^v
	}
	return cacheRank{v, x.sequence, x.position*cacheShards + i}
}
func (c *Cache) rankedSample(ref cacheRank) (cacheSample, bool) {
	sh, pos := &c.Shards[ref.slot%cacheShards], ref.slot/cacheShards
	sh.RLock()
	defer sh.RUnlock()
	if pos < len(sh.order) {
		if x := sh.order[pos]; x != nil && x.sequence == ref.sequence {
			return cacheSampleOf(x), true
		}
	}
	return cacheSample{}, false
}

func (g *Gateway) cacheBrowse(ctx context.Context, q cacheOp, plan *cachePlan) (cachePage, error) {
	c := g.Cache
	at, until := time.Now(), c.watermark()
	if plan != nil {
		at, until = plan.at, plan.until
	}
	hs := g.statuses()
	p := cachePage{Schema: 2}
	offset := int64(q.Page-1) * int64(q.Size)
	keep := offset + int64(q.Size)
	var sorted rankedCache
	var search *cacheSearch
	old := g.cacheAdmin.search.Load()
	if q.Filter.Search != "" {
		search = &cacheSearch{needle: q.Filter.Search, until: until, cacheBits: cacheBits{limit: 2 << 20}}
	}
	err := c.visit(ctx, until, func(i int, rows []cacheSample) error {
		for _, row := range rows {
			x := row.x
			state := g.cacheEligibility(x, hs, at)
			p.add(x, state, at)
			if !q.Filter.matches(x, at, state) || search != nil && !search.matches(old, i, x) {
				continue
			}
			p.Matched++
			if plan != nil {
				p.MatchedBytes += x.bytes
				if !q.Filter.nameMatches(x.Name) {
					p.AliasCount++
				}
				if isUsable(state) {
					p.MatchedUsable++
				}
				if plan.selected != nil && !plan.selected.set(i, x.position, 2) {
					return errors.New("缓存预览繁忙，请稍后重试")
				}
			} else if q.Sort != "" {
				ref := row.rank(i, q, at)
				if int64(len(sorted)) < keep {
					if len(sorted) >= 1<<21 {
						return errors.New("排序范围过大，请缩小检索范围")
					}
					sorted = append(sorted, ref)
					if int64(len(sorted)) == keep {
						heap.Init(&sorted)
					}
				} else if compareRank(ref, sorted[0]) < 0 {
					sorted[0] = ref
					heap.Fix(&sorted, 0)
				}
			} else if int64(p.Matched) > offset && len(p.Items) < q.Size {
				p.Items = append(p.Items, row.item(at, state, q.Filter.ID != ""))
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return p, errors.New("缓存检索超时，请缩小检索范围")
		}
		return p, err
	}
	if search != nil {
		g.cacheAdmin.search.Store(search)
	}
	if int64(len(sorted)) > offset {
		slices.SortFunc(sorted, compareRank)
		for _, ref := range sorted[offset:] {
			if row, ok := c.rankedSample(ref); ok {
				p.Items = append(p.Items, row.item(at, g.cacheEligibility(row.x, hs, at), q.Filter.ID != ""))
			}
		}
	}
	c.mu.Lock()
	p.Budget, p.Used = c.budget, c.used
	c.mu.Unlock()
	return p, nil
}

func (g *Gateway) executeCachePlan(plan *cachePlan) cachePage {
	c := g.Cache
	c.clearEpoch.Add(1)
	defer c.clearEpoch.Add(1)
	page := cachePage{Found: true, Result: "success", Expected: plan.count}
	f := plan.cmd.Filter
	hs, now := g.statuses(), time.Now()
	err := c.visit(context.Background(), plan.until, func(i int, rows []cacheSample) error {
		batch := rows[:0]
		for _, row := range rows {
			page.add(row.x, "", plan.at)
			var state string
			if plan.selected != nil {
				if plan.selected.get(i, row.x.position) != 2 {
					continue
				}
				state = g.cacheEligibility(row.x, hs, now)
			}
			if f.matches(row.x, plan.at, state) {
				page.Matched++
				batch = append(batch, row)
			}
		}
		if len(batch) == 0 {
			return nil
		}
		// 检查与当前批次删除处于同一心跳读锁内，模式切换后不再删除剩余条目。
		g.mu.RLock()
		defer g.mu.RUnlock()
		if g.modeEpoch.Load() != plan.epoch {
			return errors.New("故障模式已切换")
		}
		page.remove(c, i, batch)
		return nil
	})
	if err != nil {
		page.Result = "partial"
	}
	page.Skipped = max(0, page.Expected-page.Cleared)
	c.mu.Lock()
	page.Budget, page.Used = c.budget, c.used
	c.mu.Unlock()
	return page
}
