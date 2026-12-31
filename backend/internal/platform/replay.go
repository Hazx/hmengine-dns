// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"
)

const replayShards = 64

type replayItem struct {
	nonce   [32]byte
	expires time.Time
	next    uint32
}
type replayShard struct {
	sync.Mutex
	heads    []uint32
	slots    []replayItem
	first, n int
}
type replayPool struct {
	shards   [replayShards]replayShard
	limit    int
	rejected atomic.Uint64
}

func (s *replayShard) clear(now time.Time) {
	for s.n > 0 && !now.Before(s.slots[s.first].expires) {
		slot := &s.slots[s.first]
		key := binary.BigEndian.Uint32(slot.nonce[1:5]) % uint32(len(s.heads))
		link := &s.heads[key]
		for *link != 0 {
			if *link == uint32(s.first+1) {
				*link = slot.next
				break
			}
			link = &s.slots[*link-1].next
		}
		s.first = (s.first + 1) % len(s.slots)
		s.n--
	}
}

// 路由分类由接收端决定，同一请求的类别固定。只复用已过期的槽位。
func (p *replayPool) reserve(id [32]byte, now time.Time) string {
	s := &p.shards[int(id[0])%replayShards]
	s.Lock()
	defer s.Unlock()
	if s.slots == nil {
		s.slots = make([]replayItem, p.limit)
		s.heads = make([]uint32, p.limit)
	}
	s.clear(now)
	bucket := binary.BigEndian.Uint32(id[1:5]) % uint32(p.limit)
	for i := s.heads[bucket]; i != 0; i = s.slots[i-1].next {
		if s.slots[i-1].nonce == id {
			return "REPLAY_REJECTED"
		}
	}
	if s.n >= p.limit {
		p.rejected.Add(1)
		return "AUTH_CAPACITY"
	}
	end := (s.first + s.n) % p.limit
	s.slots[end] = replayItem{id, now.Add(2*authWindow + time.Second), s.heads[bucket]}
	s.heads[bucket] = uint32(end + 1)
	s.n++
	return ""
}

var poolNames = [...]string{"resolve", "heartbeat", "replication", "management"}

type replayTable struct{ pools [4]replayPool }

func (t *replayTable) init(total int) {
	n := total / replayShards
	for i, m := range []int{n - 2*(n/16) - n/8, n / 16, n / 16, n / 8} {
		t.pools[i].limit = m
	}
}
func (t *replayTable) reserve(path string, id [32]byte, now time.Time) string {
	i := 3
	switch purpose(path) {
	case "resolve":
		i = 0
	case "heartbeat":
		i = 1
	case "replication":
		i = 2
	}
	return t.pools[i].reserve(id, now)
}
func (t *replayTable) describe() map[string]any {
	snapshots := make([]map[string]any, 0, 4)
	total, used, high := 0, 0, 0
	now := time.Now()
	for i := range t.pools {
		p := &t.pools[i]
		busy, peak := 0, 0
		for j := range p.shards {
			sh := &p.shards[j]
			sh.Lock()
			sh.clear(now)
			busy += sh.n
			peak = max(peak, sh.n)
			sh.Unlock()
		}
		capacity := p.limit * replayShards
		pct := 100 * peak / max(1, p.limit)
		high = max(high, pct)
		used += busy
		total += capacity
		snapshots = append(snapshots, map[string]any{"name": poolNames[i], "capacity": capacity, "used": busy, "shard_percent": pct, "rejected": p.rejected.Load()})
	}
	return map[string]any{"capacity": total, "occupancy": used, "shard_percent": high, "pools": snapshots}
}
