// Copyright (c) 2026 Hazx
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
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
)

const defaultCacheMemory = "128MB"
const cacheShards = 32

// 每条记录的结构、LRU 节点、哈希表等管理开销按 384 字节计费。
const cacheEntryOverhead = 384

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
	order []*cachedReply
	free  []int
	sync.RWMutex
	items map[string]*list.Element
	lru   list.List
}

type Cache struct {
	sequence uint64
	boot     string
	Shards   [cacheShards]shard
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
	reply := item.Value.(*cachedReply)
	now := time.Now()
	expired := !now.Before(reply.Expires)
	if reply.receipt.HardUntil > 0 && now.Unix() >= reply.receipt.HardUntil || h.pendingChange.changed(reply, h) || h.access != nil && reply.receipt.CacheStamp != "" && reply.view != h.clientView(reply.source) {
		s.Unlock()
		return nil, false, false
	}
	if meta != nil {
		*meta = reply.receipt
	}
	if expired && !stale {
		s.Unlock()
		return nil, false, false
	}
	reply.hits++
	if expired {
		reply.staleHits++
	}
	reply.lastUsed = now
	s.lru.MoveToFront(item)
	s.Unlock()

	message := new(dns.Msg)
	if err := message.Unpack(reply.wire); err != nil {
		return nil, false, false
	}
	resolver.Age(message, uint32(now.Sub(reply.Created)/time.Second), expired)
	if len(marks) > 0 {
		*marks[0] = reply.mark
	}
	return message, true, expired
}

func (c *Cache) remove(s *shard, item *list.Element) {
	reply := item.Value.(*cachedReply)
	delete(s.items, reply.key)
	s.order[reply.position] = nil
	s.free = append(s.free, reply.position)
	s.lru.Remove(item)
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
	if receipt.HardUntil > 0 {
		hard := time.Unix(receipt.HardUntil, 0)
		if !hard.After(entry.Created) {
			return
		}
		if entry.Expires.After(hard) {
			entry.Expires = hard
		}
	}
	clean := message.Copy()
	resolver.StripOPT(clean)
	wire, err := clean.Pack()
	if err != nil {
		return
	}
	size := int64(cap(wire)) + int64(len(view)+len(key)+len(entry.Backend)+len(entry.Name)+len(entry.Type)+len(entry.Version)) + cacheEntryOverhead
	var aliases []string
	for _, rr := range message.Answer {
		if a, ok := rr.(*dns.CNAME); ok {
			aliases = append(aliases, model.Name(a.Target))
			size += int64(len(a.Target) + 16)
		}
	}
	if receipt.CacheStamp != "" {
		size += int64(144 + len(receipt.CacheStamp) + len(receipt.Version) + len(receipt.Owner) + len(receipt.SetID) + len(receipt.Group) + len(receipt.Order))
	}
	var mark model.AccessMark
	if len(marks) > 0 {
		mark = marks[0]
		size += int64(len(mark.ID) + len(mark.Action))
	}
	if size > c.budget {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.slot(key)
	s.Lock()
	old := s.items[key]
	available := c.budget - c.used
	if old != nil {
		available += old.Value.(*cachedReply).bytes
	}
	if size > available || (old == nil && c.entryLimit > 0 && c.entries >= c.entryLimit) {
		s.Unlock()
		for i := range c.Shards {
			c.Shards[i].Lock()
		}
		defer func() {
			for i := range c.Shards {
				c.Shards[i].Unlock()
			}
		}()
	} else {
		defer s.Unlock()
	}
	if old != nil {
		c.remove(s, old)
	}
	c.evict(size)
	reply := &cachedReply{aliases: aliases, receipt: receipt, mark: mark, cacheEntry: entry, key: key, wire: wire, bytes: size, lastUsed: time.Now()}
	c.sequence++
	reply.sequence = c.sequence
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
	c.used += size
	c.entries++
}

func (c *Cache) needsSpace(size int64) bool {
	return size > c.budget-c.used || (c.entryLimit > 0 && c.entries >= c.entryLimit)
}

func (c *Cache) evict(size int64) {
	// 只有需要淘汰时，调用方才会同时持有所有分片的锁。
	for c.needsSpace(size) {
		var oldest *list.Element
		var owner *shard
		for i := range c.Shards {
			s := &c.Shards[i]
			tail := s.lru.Back()
			if tail != nil && (oldest == nil || tail.Value.(*cachedReply).lastUsed.Before(oldest.Value.(*cachedReply).lastUsed)) {
				oldest, owner = tail, s
			}
		}
		c.remove(owner, oldest)
		c.evictions++
	}
}

func (c *Cache) Clear(backend, name, zone, typ string) int {
	f := cacheFilter{Backend: backend, Name: name, Zone: zone, Type: typ}
	if f.normalize(false) != nil {
		return 0
	}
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
