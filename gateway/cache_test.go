// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func TestCacheMemoryUnits(t *testing.T) {
	for input, want := range map[string]int64{"": 128 << 20, "128MB": 128 << 20, "1GB": 1024 << 20} {
		if got, err := parseCacheMemory(input); err != nil || got != want {
			t.Fatalf("%q: %d, %v", input, got, err)
		}
	}
	for _, input := range []string{"0MB", "-1MB", "128", "1MiB", "1.5GB", "99999999999GB"} {
		if _, err := parseCacheMemory(input); err == nil {
			t.Fatalf("接受了无效缓存预算 %q", input)
		}
	}
}

func TestCacheBudgetEvictsLeastRecentlyUsedAcrossShards(t *testing.T) {
	q := new(dns.Msg)
	q.SetQuestion("cache.example.", dns.TypeA)
	message := new(dns.Msg).SetReply(q)
	now := time.Now()
	entry := cacheEntry{Created: now, Expires: now.Add(-time.Second), Backend: "b", Name: "cache.example.", Type: "A"}
	probe := NewCache(1<<20, 0)
	probe.Put("a", message, entry)
	charge := probe.stats()["cache_used_bytes"].(int64)
	c := NewCache(2*charge, 0)
	c.Put("a", message, entry)
	c.Put("b", message, entry)
	if c.slot("a") == c.slot("b") {
		t.Fatal("测试数据应落在不同分片")
	}
	if _, ok, stale := c.Get("a", true); !ok || !stale {
		t.Fatal("故障期间未命中过期缓存")
	}
	if _, ok, _ := c.Get("b", false); ok {
		t.Fatal("正常模式命中过期缓存")
	}
	c.Put("c", message, entry)
	if _, ok, _ := c.Get("b", true); ok {
		t.Fatal("最久未使用的缓存未淘汰")
	}
	if _, ok, _ := c.Get("a", true); !ok {
		t.Fatal("刚使用的过期缓存被淘汰")
	}
	c.Put("a", message, entry)
	c.Put(strings.Repeat("x", int(2*charge)), message, entry)
	if stats := c.stats(); stats["cache_entries"] != 2 || stats["cache_used_bytes"] != 2*charge || stats["cache_evictions"] != int64(1) {
		t.Fatalf("覆盖或拒绝超限条目后的计费错误 %v", stats)
	}
	if c.Clear("b", "", "example.", "A") != 2 || c.stats()["cache_used_bytes"] != int64(0) {
		t.Fatal("筛选清理未扣除缓存计费")
	}
}

func TestCacheConcurrentAccessAndEntryLimit(t *testing.T) {
	c := NewCache(1<<20, 8)
	var done sync.WaitGroup
	for i := 0; i < 12; i++ {
		done.Add(1)
		go func() {
			defer done.Done()
			q := new(dns.Msg)
			q.SetQuestion("cache.example.", dns.TypeA)
			message := new(dns.Msg).SetReply(q)
			for j := 0; j < 100; j++ {
				key := fmt.Sprintf("%d/%d", i, j)
				now := time.Now()
				c.Put(key, message, cacheEntry{Created: now, Expires: now.Add(time.Minute)})
				c.Get(key, false)
				if stats := c.stats(); stats["cache_entries"].(int) > 8 || stats["cache_used_bytes"].(int64) > 1<<20 {
					t.Errorf("并发写入突破上限 %v", stats)
				}
			}
		}()
	}
	done.Wait()
	if c.stats()["cache_entries"] != 8 || c.stats()["cache_evictions"] != int64(1192) {
		t.Fatal(c.stats())
	}
}
