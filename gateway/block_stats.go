// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"container/list"
	"encoding/json"
	"hash/maphash"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
)

// 每个分片只为有命中的规则创建分钟桶。限制单分片规则数、桶数和可选子域名数，
// 淘汰导致窗口不完整时显式通知管理端。所有数据只驻留内存。
const (
	blockShards      = 64
	shardMinuteLimit = 8192
	shardRuleLimit   = 2048
	shardDomainLimit = 64
	ruleDomainLimit  = 20
	blockWindow      = 24 * 60
)

type blockStats struct {
	seed       maphash.Seed
	shards     [blockShards]blockShard
	started    int64
	topEnabled bool
}

type blockShard struct {
	sync.Mutex
	rules          map[blockStatKey]*blockTotals
	first, last    *blockMinute
	count, domains int
	partialUntil   int64
	incomplete     map[string]int64
	history        list.List // 仅保留最近命中时间，按退出滚动窗口的顺序淘汰
}

type blockStatKey struct {
	cluster, id, name, view, action string
	generation                      uint64
}

type blockTotals struct {
	key           blockStatKey
	direct, cname uint64
	lastHit       int64
	current       *blockMinute
	history       *list.Element
	top           []*hotDomain
}

type blockMinute struct {
	rule          *blockTotals
	minute        int64
	direct, cname uint64
	next          *blockMinute
}

type hotDomain struct {
	name    string
	buckets [24]struct {
		hour  int64
		count uint64
	}
}

func (d *hotDomain) hits(hour int64) uint64 {
	var total uint64
	for _, b := range d.buckets {
		if b.hour <= hour && b.hour > hour-24 {
			total += b.count
		}
	}
	return total
}

func (s *blockShard) noteDomain(r *blockTotals, name string, hour int64) {
	var found *hotDomain
	for _, d := range r.top {
		if d.name == name {
			found = d
			break
		}
	}
	if found == nil {
		if len(r.top) < ruleDomainLimit && s.domains < shardDomainLimit {
			found = &hotDomain{name: name}
			r.top = append(r.top, found)
			s.domains++
		} else if len(r.top) > 0 {
			// 替换当前最少见的候选，绝不把被替换项的历史命中算到新名称上。
			found = r.top[0]
			least := found.hits(hour)
			for _, d := range r.top[1:] {
				if n := d.hits(hour); n < least {
					found, least = d, n
				}
			}
			*found = hotDomain{name: name}
		} else {
			return
		}
	}
	b := &found.buckets[hour%24]
	if b.hour != hour {
		b.hour, b.count = hour, 0
	}
	b.count++
}

func newBlockStats(top bool, now time.Time) *blockStats {
	return &blockStats{seed: maphash.MakeSeed(), started: now.Unix(), topEnabled: top}
}

func (s *blockShard) pop() {
	b := s.first
	s.first = b.next
	if s.first == nil {
		s.last = nil
	}
	s.count--
	r := b.rule
	r.direct -= b.direct
	r.cname -= b.cname
	if r.current == b {
		s.domains -= len(r.top)
		r.top, r.current = nil, nil
		r.history = s.history.PushBack(r)
	}
}

func (s *blockShard) trim(minute int64, limit int) {
	for n := 0; n < limit && s.first != nil && s.first.minute <= minute-blockWindow; n++ {
		s.pop()
	}
}

// 个别管理组缺失归因或达到容量上限，不影响其他组的完整性标记。
// 若后端组标识在窗口内频繁变更，标记表也保持有界。
func (s *blockShard) markPartial(cluster string, now int64) {
	if s.incomplete == nil {
		s.incomplete = make(map[string]int64)
	}
	if _, ok := s.incomplete[cluster]; !ok && len(s.incomplete) >= 128 {
		s.partialUntil = now + 86400
		return
	}
	s.incomplete[cluster] = now + 86400
}

// 即使管理端一直离线，仍定期释放窗口外的计数和热门域名，仅留下有界的最近命中时间。
func (stats *blockStats) expire(now int64) {
	if stats == nil {
		return
	}
	for i := range stats.shards {
		s := &stats.shards[i]
		s.Lock()
		s.trim(now/60, shardMinuteLimit)
		for k, until := range s.incomplete {
			if until <= now {
				delete(s.incomplete, k)
			}
		}
		if s.domains > 0 {
			for _, r := range s.rules {
				kept := r.top[:0]
				for _, d := range r.top {
					if d.hits(now/3600) > 0 {
						kept = append(kept, d)
					}
				}
				s.domains -= len(r.top) - len(kept)
				clear(r.top[len(kept):])
				r.top = kept
			}
		}
		s.Unlock()
	}
}

func (stats *blockStats) record(cluster string, rule *model.BlockRule, query string, now int64) {
	if stats == nil {
		return
	}
	s := &stats.shards[maphash.String(stats.seed, rule.ID)%blockShards]
	s.Lock()
	defer s.Unlock()
	if rule.ID == "" {
		s.markPartial(cluster, now)
		return
	}
	minute := now / 60
	// 对并发请求跨分钟返回的情况保持队列单调。
	if s.last != nil && s.last.minute > minute {
		minute = s.last.minute
	}
	s.trim(minute, 8)
	action := rule.Action
	if action == "" {
		action = "block"
	}
	key := blockStatKey{cluster, rule.ID, rule.Name, rule.View, action, rule.Generation}
	r := s.rules[key]
	if r == nil || r.current == nil || r.current.minute != minute {
		if s.count >= shardMinuteLimit {
			s.markPartial(s.first.rule.key.cluster, now)
			s.pop()
			r = s.rules[key]
		}
		if r == nil {
			if len(s.rules) >= shardRuleLimit {
				oldest := s.history.Front()
				if oldest == nil {
					s.markPartial(cluster, now)
					return
				}
				delete(s.rules, s.history.Remove(oldest).(*blockTotals).key)
			}
			if s.rules == nil {
				s.rules = make(map[blockStatKey]*blockTotals)
			}
			r = &blockTotals{key: key}
			s.rules[key] = r
		}
		if r.history != nil {
			s.history.Remove(r.history)
			r.history = nil
		}
		b := &blockMinute{rule: r, minute: minute}
		if s.last == nil {
			s.first = b
		} else {
			s.last.next = b
		}
		s.last = b
		r.current = b
		s.count++
	}
	r.lastHit = max(r.lastHit, now)
	if rule.Matched != "" {
		query = rule.Matched
		r.current.cname++
		r.cname++
	} else {
		r.current.direct++
		r.direct++
	}
	if stats.topEnabled && strings.HasPrefix(rule.Name, "*") {
		name := model.Name(query)
		if name != strings.TrimPrefix(rule.Name, "**.") && len(name) <= 254 {
			s.noteDomain(r, name, now/3600)
		}
	}
}

type blockReport struct {
	Gateway  string       `json:"gateway"`
	Cluster  string       `json:"cluster_id"`
	Version  string       `json:"version"`
	Expected string       `json:"expected_version"`
	Revision uint64       `json:"revision"`
	Applied  int64        `json:"applied_at"`
	Checked  int64        `json:"checked_at"`
	Pending  bool         `json:"pending"`
	Healthy  bool         `json:"healthy"`
	Error    string       `json:"error,omitempty"`
	Started  int64        `json:"started_at"`
	Partial  bool         `json:"partial"`
	Top      bool         `json:"top_enabled"`
	Rules    []ruleReport `json:"rules"`
}

type ruleReport struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	View       string       `json:"view"`
	Action     string       `json:"action"`
	Generation uint64       `json:"generation"`
	Hits       uint64       `json:"hits"`
	Last       int64        `json:"last_hit"`
	Direct     uint64       `json:"direct"`
	CNAME      uint64       `json:"cname"`
	Hours      []hourReport `json:"hours,omitempty"`
	Top        []topReport  `json:"top,omitempty"`
}

type hourReport struct {
	Hour   int64  `json:"hour"`
	Direct uint64 `json:"direct"`
	CNAME  uint64 `json:"cname"`
}
type topReport struct {
	Name string `json:"name"`
	Hits uint64 `json:"hits"`
}

func (s *blockShard) snapshot(out *blockReport, id string, now int64) {
	s.Lock()
	defer s.Unlock()
	s.trim(now/60, shardMinuteLimit)
	if s.partialUntil > now || s.incomplete[out.Cluster] > now {
		out.Partial = true
	}
	var hourly map[*blockTotals][]hourReport
	if id != "" {
		hourly = make(map[*blockTotals][]hourReport)
		for b := s.first; b != nil; b = b.next {
			if b.rule.key.cluster != out.Cluster || b.rule.key.id != id {
				continue
			}
			t := b.minute / 60 * 3600
			hours := hourly[b.rule]
			if len(hours) == 0 || hours[len(hours)-1].Hour != t {
				hours = append(hours, hourReport{Hour: t})
			}
			hours[len(hours)-1].Direct += b.direct
			hours[len(hours)-1].CNAME += b.cname
			hourly[b.rule] = hours
		}
	}
	for k, r := range s.rules {
		if k.cluster != out.Cluster || id != "" && id != k.id {
			continue
		}
		row := ruleReport{ID: k.id, Name: k.name, View: k.view, Action: k.action, Generation: k.generation, Hits: r.direct + r.cname, Last: r.lastHit, Direct: r.direct, CNAME: r.cname}
		if id != "" {
			row.Hours = hourly[r]
			for _, d := range r.top {
				if hits := d.hits(now / 3600); hits > 0 {
					row.Top = append(row.Top, topReport{Name: d.name, Hits: hits})
				}
			}
			sort.Slice(row.Top, func(i, j int) bool { return row.Top[i].Hits > row.Top[j].Hits })
		}
		out.Rules = append(out.Rules, row)
	}
}

func (stats *blockStats) snapshot(out *blockReport, id string, now int64) {
	out.Started = stats.started
	out.Top = stats.topEnabled
	out.Rules = []ruleReport{}
	for n := range stats.shards {
		if id != "" && uint64(n) != maphash.String(stats.seed, id)%blockShards {
			continue
		}
		stats.shards[n].snapshot(out, id, now)
	}
}

func (g *Gateway) serveBlockStats(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	out := blockReport{Gateway: g.Config.Name, Cluster: params.Get("cluster_id")}
	if out.Cluster == "" {
		out.Error = "请指定后端组"
		platform.JSON(w, 400, out)
		return
	}
	found, unknown := false, false
	for _, h := range g.statuses() {
		if h.Cluster == "" {
			unknown = true
		}
		if h.Cluster != out.Cluster {
			continue
		}
		found = true
		if h.Healthy {
			out.Healthy = true
		}
		if h.Checked.Unix() > out.Checked {
			out.Checked = h.Checked.Unix()
		}
		if b := h.blocks; b != nil {
			out.Pending = b.pending
			out.Expected = b.version
			out.Version = b.appliedVersion
			out.Revision = b.appliedRevision
			out.Applied = b.appliedAt
			out.Error = b.failure
		}
	}
	if !found {
		if unknown {
			out.Error = "部分后端尚未报告所属组"
			platform.JSON(w, 503, out)
		} else {
			out.Error = "未关联该后端组"
			platform.JSON(w, 404, out)
		}
		return
	}
	if out.Error == "" {
		if !out.Healthy {
			out.Error = "后端心跳失联，沿用最后一次成功同步的快照"
		} else if out.Version == "" {
			out.Error = "未收到屏蔽规则快照"
		}
	}
	g.blockStats.snapshot(&out, params.Get("id"), time.Now().Unix())
	// 留出内部签名通道的响应空间；极端高基数下明确标注不完整。
	for {
		body, err := json.Marshal(out)
		if err != nil {
			platform.Error(w, 500, err)
			return
		}
		if len(body) <= 15<<20 {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(body)
			return
		}
		out.Partial = true
		out.Rules = out.Rules[:len(out.Rules)/2]
	}
}
