// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"container/list"
	"context"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
)

const defaultCacheMemory = "128MB"
const cacheShards = 32

// 按实际内联结构、链表节点、哈希桶、槽位、ID 和分配器的摊销余量计费，另计可变载荷。
const cacheEntryOverhead = int64(unsafe.Sizeof(cachedReply{})+unsafe.Sizeof(list.Element{})) + 176

func parseCacheMemory(value string) (int64, error) {
	if value == "" {
		value = defaultCacheMemory
	}
	digits := strings.TrimRight(value, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	unit := value[len(digits):]
	var multiplier int64
	switch unit {
	case "MB":
		multiplier = 1 << 20
	case "GB":
		multiplier = 1 << 30
	}
	size, err := strconv.ParseUint(digits, 10, 63)
	if err != nil || size == 0 || multiplier == 0 || size > uint64(math.MaxInt64/multiplier) {
		return 0, fmt.Errorf("cache_memory 必须为正整数加 MB 或 GB，例如 %s", defaultCacheMemory)
	}
	return int64(size) * multiplier, nil
}

type cacheEntry struct {
	Created time.Time
	Expires time.Time
	Backend string
	Name    string
	Type    string
	Version string
}

type cachedReply struct {
	receipt                   model.AccessReceipt
	recency                   uint64
	nextRetry                 time.Time
	failures                  uint8
	qtype                     uint16
	policy                    *dependencies
	aliases                   []string
	id, view                  string
	source                    netip.Addr
	hits, staleHits, sequence uint64
	negative                  bool
	position                  int
	mark                      model.AccessMark
	cacheEntry
	key      string
	wire     []byte
	bytes    int64
	lastUsed time.Time
}

type shard struct {
	high  int
	tail  atomic.Uint64
	order []*cachedReply
	free  []int
	sync.RWMutex
	items map[string]*list.Element
	lru   list.List
}

type Cache struct {
	clock      atomic.Uint64
	oversized  atomic.Uint64
	clearEpoch atomic.Uint64
	sequence   uint64
	boot       string
	Shards     [cacheShards]shard
	// 写入和删除串行更新总预算。普通命中只锁定所属分片。
	mu                      sync.Mutex
	budget, used, evictions int64
	entryLimit, entries     int
}

func NewCache(budget int64, entryLimit int) *Cache {
	c := &Cache{boot: strconv.FormatInt(time.Now().UnixNano(), 36), budget: budget, entryLimit: entryLimit}
	for n := range c.Shards {
		c.Shards[n].items = make(map[string]*list.Element)
	}
	return c
}

func (c *Cache) slot(k string) *shard {
	var h uint32 = 2166136261
	for i := 0; i < len(k); i++ {
		h = (h ^ uint32(k[i])) * 16777619
	}
	return &c.Shards[h%cacheShards]
}

func (c *Cache) Get(key string, stale bool, marks ...*model.AccessMark) (*dns.Msg, bool, bool) {
	return c.get(key, stale, nil, health{}, marks...)
}
func (c *Cache) get(key string, stale bool, meta *model.AccessReceipt, h health, marks ...*model.AccessMark) (*dns.Msg, bool, bool) {
	s := c.slot(key)
	s.Lock()
	item := s.items[key]
	if item == nil {
		s.Unlock()
		return nil, false, false
	}
	x := item.Value.(*cachedReply)
	now := time.Now()
	state := cacheState(x, h, now)
	if state != "fresh" && !(stale && state == "stale") {
		s.Unlock()
		return nil, false, false
	}
	c.touchLocked(s, item, x, now, state == "stale")
	s.Unlock()
	m := x.unpack(now, state == "stale")
	if m == nil {
		return nil, false, false
	}
	if meta != nil {
		*meta = x.receipt
	}
	if len(marks) > 0 {
		*marks[0] = x.mark
	}
	return m, true, state == "stale"
}
func (x *cachedReply) unpack(now time.Time, stale bool) *dns.Msg {
	m := new(dns.Msg)
	if m.Unpack(x.wire) != nil {
		return nil
	}
	resolver.Age(m, uint32(max(0, now.Sub(x.Created)/time.Second)), stale)
	return m
}
func (s *shard) updateTail() {
	if e := s.lru.Back(); e != nil {
		s.tail.Store(e.Value.(*cachedReply).recency)
	} else {
		s.tail.Store(0)
	}
}
func (c *Cache) touch(x *cachedReply, now time.Time, stale bool, verify ...func(time.Time) bool) bool {
	s := c.slot(x.key)
	s.Lock()
	defer s.Unlock()
	item := s.items[x.key]
	if item == nil || item.Value != x {
		return false
	}
	if len(verify) > 0 {
		now = time.Now()
		if !verify[0](now) {
			return false
		}
	}
	c.touchLocked(s, item, x, now, stale)
	return true
}
func (c *Cache) touchLocked(s *shard, item *list.Element, x *cachedReply, now time.Time, stale bool) {
	tail := s.lru.Back() == item
	x.hits++
	if stale {
		x.staleHits++
	}
	x.lastUsed = now
	x.recency = c.clock.Add(1)
	s.lru.MoveToFront(item)
	if tail {
		s.updateTail()
	}
}

func (c *Cache) remove(s *shard, item *list.Element) {
	reply := item.Value.(*cachedReply)
	delete(s.items, reply.key)
	s.order[reply.position] = nil
	s.free = append(s.free, reply.position)
	s.lru.Remove(item)
	s.updateTail()
	c.used -= reply.bytes
	c.entries--
}

func (c *Cache) Put(key string, message *dns.Msg, entry cacheEntry, marks ...model.AccessMark) {
	c.put(key, message, entry, netip.Addr{}, "", marks...)
}
func (c *Cache) put(key string, message *dns.Msg, entry cacheEntry, source netip.Addr, view string, marks ...model.AccessMark) {
	c.putEngine(key, message, entry, source, view, model.AccessReceipt{}, marks...)
}
func (c *Cache) putEngine(key string, message *dns.Msg, entry cacheEntry, source netip.Addr, view string, receipt model.AccessReceipt, marks ...model.AccessMark) {
	c.publish(key, message, entry, source, view, receipt, cacheGuard{}, marks...)
}

// 条件提交在同一写临界区内核实序号，避免被清理或新响应替换的值重新出现。
type cacheGuard struct {
	original *cachedReply
	deps     *dependencies
	epoch    uint64
	before   uint64
	guarded  bool
}

func (c *Cache) publish(key string, message *dns.Msg, entry cacheEntry, source netip.Addr, view string, receipt model.AccessReceipt, guard cacheGuard, marks ...model.AccessMark) bool {
	if receipt.HardUntil > 0 {
		hard := time.Unix(receipt.HardUntil, 0)
		if !hard.After(entry.Created) {
			return false
		}
		if entry.Expires.After(hard) {
			entry.Expires = hard
		}
	}
	clean := *message
	if message.IsEdns0() != nil {
		clean.Extra = append([]dns.RR(nil), message.Extra...)
		resolver.StripOPT(&clean)
	}
	wire, err := clean.Pack()
	if err != nil {
		return false
	}
	size := int64(cap(wire)) + int64(len(view)+len(key)+len(entry.Backend)+len(entry.Name)+len(entry.Type)+len(entry.Version)) + cacheEntryOverhead
	var aliases []string
	for _, rr := range message.Answer {
		if a, ok := rr.(*dns.CNAME); ok {
			aliases = append(aliases, model.Name(a.Target))
			size += int64(len(a.Target) + 16)
		}
	}
	if guard.deps != nil {
		size += guard.deps.bytes()
	}
	if receipt.CacheStamp != "" || receipt.Version != "" {
		size += int64(len(receipt.CacheStamp) + len(receipt.Version) + len(receipt.Owner) + len(receipt.SetID) + len(receipt.Group) + len(receipt.Order))
	}
	var mark model.AccessMark
	if len(marks) > 0 {
		mark = marks[0]
		size += int64(len(mark.ID) + len(mark.Action))
	}
	if size > c.budget {
		c.oversized.Add(1)
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.slot(key)
	s.Lock()
	old := s.items[key]
	if guard.guarded && (guard.epoch != c.clearEpoch.Load() || guard.original == nil && old != nil && old.Value.(*cachedReply).sequence > guard.before) || guard.original != nil && (old == nil || old.Value != guard.original) {
		s.Unlock()
		return false
	}
	if old != nil {
		c.remove(s, old)
	}
	if c.needsSpace(size) {
		s.Unlock()
		c.evict(size)
		s.Lock()
	}
	defer s.Unlock()
	reply := &cachedReply{aliases: aliases, receipt: receipt, mark: mark, cacheEntry: entry, key: key, wire: wire, bytes: size, lastUsed: time.Now()}
	c.sequence++
	reply.sequence = c.sequence
	reply.policy = guard.deps
	reply.recency = c.clock.Add(1)
	if len(message.Question) == 1 {
		reply.qtype = message.Question[0].Qtype
	}
	reply.id = c.boot + "-" + strconv.FormatUint(c.sequence, 36)
	reply.source = source.Unmap()
	reply.view = view
	reply.negative = message.Rcode == dns.RcodeNameError || message.Rcode == dns.RcodeSuccess && len(message.Answer) == 0
	if !reply.negative && len(message.Question) == 1 && message.Rcode == dns.RcodeSuccess {
		for _, rr := range message.Ns {
			if rr.Header().Rrtype == dns.TypeSOA {
				reply.negative = true
				break
			}
		}
		if reply.negative {
			for _, rr := range message.Answer {
				if rr.Header().Rrtype == message.Question[0].Qtype {
					reply.negative = false
					break
				}
			}
		}
	}
	if n := len(s.free); n > 0 {
		reply.position = s.free[n-1]
		s.free = s.free[:n-1]
		s.order[reply.position] = reply
	} else {
		reply.position = len(s.order)
		s.order = append(s.order, reply)
	}
	s.items[key] = s.lru.PushFront(reply)
	s.high = max(s.high, len(s.items))
	s.updateTail()
	c.used += size
	c.entries++
	return true
}

func (c *Cache) needsSpace(size int64) bool {
	return size > c.budget-c.used || (c.entryLimit > 0 && c.entries >= c.entryLimit)
}

func (c *Cache) evict(size int64) {
	// 写入串行预留总预算；读者只会将尾部向更新方向推进。
	// 选取全局最小值后锁一个分片复核。若候选刚被访问则重选。
	for c.needsSpace(size) {
		var owner *shard
		var oldest uint64
		for i := range c.Shards {
			s := &c.Shards[i]
			if t := s.tail.Load(); t != 0 && (oldest == 0 || t < oldest) {
				owner, oldest = s, t
			}
		}
		if owner == nil {
			panic("缓存计费与索引不一致")
		}
		owner.Lock()
		if owner.tail.Load() == oldest {
			c.remove(owner, owner.lru.Back())
			c.evictions++
		}
		owner.Unlock()
	}
}

// 只回收末尾连续的空槽，保持并行分段扫描使用的序号和位置。
func (c *Cache) compact() {
	for i := range c.Shards {
		s := &c.Shards[i]
		c.mu.Lock()
		s.Lock()
		// 清理后保留的位置仍用于正在进行的预览，重建哈希表不能重新编号。
		if len(s.items) > 0 && len(s.items) <= 8192 && s.high > 1024 && len(s.items)*4 < s.high {
			m := make(map[string]*list.Element, len(s.items))
			for k, v := range s.items {
				m[k] = v
			}
			s.items = m
			s.high = len(m)
		}
		if len(s.items) == 0 {
			s.high = 0
			s.items = make(map[string]*list.Element)
			s.free = nil
			s.order = nil
		} else if len(s.free) > 1024 && len(s.free) > len(s.order)/2 {
			n := len(s.order)
			for n > 0 && s.order[n-1] == nil {
				n--
			}
			if n*4 < cap(s.order)*3 {
				s.order = append([]*cachedReply(nil), s.order[:n]...)
				slots := make([]int, 0, n-len(s.items))
				for _, idx := range s.free {
					if idx < n {
						slots = append(slots, idx)
					}
				}
				s.free = slots
			}
		}
		s.Unlock()
		c.mu.Unlock()
	}
}

func (c *Cache) Clear(backend, name, zone, typ string) int {
	f := cacheFilter{Backend: backend, Name: name, Zone: zone, Type: typ}
	if f.normalize(false) != nil {
		return 0
	}
	c.clearEpoch.Add(1)
	defer c.clearEpoch.Add(1)
	result, _ := c.walk(context.Background(), f, time.Now(), c.watermark(), 0, 0, true)
	return result.Cleared
}

func (c *Cache) List(name string) []map[string]any {
	out := []map[string]any{}
	if name != "" {
		name = model.Name(name)
	}
	now := time.Now()
	for i := range c.Shards {
		s := &c.Shards[i]
		s.RLock()
		for _, item := range s.items {
			v := item.Value.(*cachedReply)
			if name == "" || v.Name == name {
				out = append(out, map[string]any{"name": v.Name, "type": v.Type, "backend": v.Backend, "version": v.Version, "expires": v.Expires, "stale": !now.Before(v.Expires)})
			}
			if len(out) == 1000 {
				break
			}
		}
		s.RUnlock()
		if len(out) == 1000 {
			break
		}
	}
	return out
}

func (c *Cache) stats() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]any{"cache_entries": c.entries, "cache_budget_bytes": c.budget, "cache_used_bytes": c.used, "cache_evictions": c.evictions}
}
