// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

type engineCounters struct {
	outbound, local, authority, wildcard, alias, hops, maxHops, forced, nx, empty, tc, invalid, loaded, buildUS, loadFailures, large, rateLimit, unavailable, upstreamMerged atomic.Uint64
	lastError                                                                                                                                                                atomic.Pointer[string]
}

func (e *Engine) Runtime() map[string]any {
	x := &e.stats
	out := map[string]any{"outbound": x.outbound.Load(), "local": x.local.Load(), "authority": x.authority.Load(), "wildcard": x.wildcard.Load(), "cname": x.alias.Load(), "hops": x.hops.Load(), "max_hops": x.maxHops.Load(), "forced": x.forced.Load(), "nxdomain": x.nx.Load(), "nodata": x.empty.Load(), "tcp_retries": x.tc.Load(), "invalid": x.invalid.Load(), "loaded_at": x.loaded.Load(), "build_us": x.buildUS.Load(), "load_failures": x.loadFailures.Load(), "doh_429": x.rateLimit.Load(), "doh_503": x.unavailable.Load(), "large": x.large.Load(), "merged": x.upstreamMerged.Load(), "pool": e.pool.metrics()}
	if p := x.lastError.Load(); p != nil {
		out["load_error"] = *p
	}
	return out
}
func (e *Engine) LoadError() string {
	if p := e.stats.lastError.Load(); p != nil {
		return *p
	}
	return ""
}
func (e *Engine) Due(rev uint64, now int64) bool {
	i := e.index.Load()
	return i == nil || i.State.Revision != rev || i.nextExpiry > 0 && now >= i.nextExpiry || e.LoadError() != ""
}
func (e *Engine) Set(s model.State) {
	e.publish.Lock()
	defer e.publish.Unlock()
	start := time.Now()
	if err := e.install(s); err != nil {
		e.stats.loadFailures.Add(1)
		msg := err.Error()
		e.stats.lastError.Store(&msg)
		return
	}
	e.stats.lastError.Store(nil)
	e.stats.loaded.Store(uint64(time.Now().Unix()))
	e.stats.buildUS.Store(uint64(time.Since(start).Microseconds()))
}
func (i *Index) rememberName(key string, until int64) {
	if !i.names[key] || i.until[key] != 0 && (until == 0 || until > i.until[key]) {
		i.until[key] = until
	}
	i.names[key] = true
}
func (i *Index) exists(key string, t int64) bool {
	return i.names[key] && (i.until[key] == 0 || i.until[key] > t)
}

// 只要同名记录还有一条生效，就会遮挡继承或通配。记录集里每一条真正参与
// 应答的记录另行限制有效期，这里只计算整组都消失的时刻。
func (i *Index) live(key string, t int64, receipt *model.AccessReceipt) []entry {
	entries := i.records[key]
	var last int64
	for _, v := range entries {
		if v.expires == 0 {
			return entries
		}
		if v.expires > t {
			last = max(last, v.expires)
		}
	}
	if last != 0 {
		receipt.Limit(last)
		return entries
	}
	return nil
}

// 空非终结点的寿命由当前视图和默认视图中最后一个有效子记录决定。
func (i *Index) enclosing(view, name string, now int64) (int64, bool) {
	base := "/" + name
	key := view + base
	if i.exists(base, now) {
		until := i.until[base]
		if until != 0 && view != "" && i.exists(key, now) {
			if i.until[key] == 0 {
				return 0, true
			}
			until = max(until, i.until[key])
		}
		return until, true
	}
	if view != "" && i.exists(key, now) {
		return i.until[key], true
	}
	return 0, false
}

// 到期的最近祖先只有在遮挡更高层通配时才影响其他主机的查询。
func (i *Index) shadowsWildcard(view, parent string, until int64) bool {
	for parent != "." {
		parent = relationParent(parent)
		wild := "*." + parent
		if parent == "." {
			wild = "*."
		}
		if i.live("/"+wild, until, nil) != nil || view != "" && i.live(view+"/"+wild, until, nil) != nil {
			return true
		}
	}
	return false
}
func (i *Index) compileRecords(previous *Index, now int64) error {
	s := i.State
	active := make([]model.Record, 0, len(s.Records))
	for _, row := range s.Records {
		row.CreatedAt, row.UpdatedAt = 0, 0
		row.Owner, row.CreatedBy, row.Remark, row.Project, row.CommonRecordID, row.ReverseOf = "", "", "", "", "", ""
		active = append(active, row)
		if !row.Disabled && row.ExpiresAt > now && (i.nextExpiry == 0 || row.ExpiresAt < i.nextExpiry) {
			i.nextExpiry = row.ExpiresAt
		}
	}
	_, epoch, _ := strings.Cut(i.Version, ":")
	i.tableHash = model.Hash([]any{active, epoch})
	if previous != nil && i.tableHash == previous.tableHash && i.zoneHash == previous.zoneHash {
		i.records, i.names, i.until, i.inactive = previous.records, previous.names, previous.until, previous.inactive
		return nil
	}
	i.until = map[string]int64{}
	for row, r := range s.Records {
		if r.Disabled || r.ExpiresAt > 0 && r.ExpiresAt <= now {
			if i.inactive == nil {
				i.inactive = map[string][]int{}
			}
			if len(i.inactive[r.Name]) < 8 {
				i.inactive[r.Name] = append(i.inactive[r.Name], row)
			}
			continue
		}
		rr, err := model.RR(r)
		if err != nil || rr == nil {
			return fmt.Errorf("加载记录 %s 失败", r.ID)
		}
		key := r.View + "/" + r.Name
		i.records[key] = append(i.records[key], entry{row: row, rr: rr, expires: r.ExpiresAt, forceResolve: r.ForceResolve})
		for n := r.Name; ; {
			i.rememberName(r.View+"/"+n, r.ExpiresAt)
			if n == "." {
				break
			}
			_, n, _ = strings.Cut(n, ".")
			if n == "" {
				n = "."
			}
		}
	}
	for _, z := range s.Zones {
		if !z.Disabled {
			i.rememberName(z.View+"/"+z.Name, 0)
		}
	}
	return nil
}
func (i *Index) compile(previous *Index, now int64) error {
	s := i.State
	var err error
	i.viewHash = model.Hash(model.ActiveViews(s.Views))
	i.zoneHash = model.Hash(s.Zones)
	i.routeHash = model.Hash([]any{s.Groups, s.Forwards, s.EffectiveBootstrap()})
	i.snapshot = s.AccessSnapshot()
	i.accessVersion = i.snapshot.Version()
	i.Policy = model.NewBlockPolicy(s)
	i.BlockVersion = i.Policy.Version()
	i.legacyVersion = legacyBlockPolicy(i.Policy).Version()
	if previous != nil && previous.viewHash == i.viewHash {
		i.views = previous.views
	} else if i.views, err = model.CompileViews(model.ActiveViews(s.Views)); err != nil {
		return err
	}
	if previous != nil && previous.accessVersion == i.accessVersion {
		i.access = previous.access
	} else if i.access, err = i.snapshot.Compile(); err != nil {
		return err
	}
	if previous != nil && previous.BlockVersion == i.BlockVersion {
		i.Blocks = previous.Blocks
	} else if i.Blocks, err = i.Policy.Compile(); err != nil {
		return err
	}
	if previous != nil && previous.zoneHash == i.zoneHash {
		i.zones = previous.zones
	} else {
		i.zones = model.IndexZones(s.Zones)
	}
	if previous != nil && previous.routeHash == i.routeHash {
		i.forwardIndex = previous.forwardIndex
	} else {
		i.forwardIndex = map[string][]int{}
		for n, f := range s.Forwards {
			if !f.Disabled {
				i.forwardIndex[f.Suffix] = append(i.forwardIndex[f.Suffix], n)
			}
		}
	}
	if err = i.compileRecords(previous, now); err != nil {
		return err
	}
	if i.access == nil {
		return errors.New("访问策略索引未就绪")
	}
	return nil
}
func (i *Index) matchGroup(name, view string) string {
	if i.forwardIndex == nil {
		if n := model.MatchForward(i.State.Forwards, name, view); n >= 0 {
			return i.State.Forwards[n].Group
		}
		return "default"
	}
	for {
		winner := -1
		for _, n := range i.forwardIndex[name] {
			f := i.State.Forwards[n]
			if f.View != "" && f.View != view {
				continue
			}
			if winner < 0 || f.View != "" && f.ViewFirst && i.State.Forwards[winner].View == "" {
				winner = n
			}
		}
		if winner >= 0 {
			return i.State.Forwards[winner].Group
		}
		if name == "." {
			break
		}
		_, name, _ = strings.Cut(name, ".")
		if name == "" {
			name = "."
		}
	}
	return "default"
}
func (e *Engine) countAnswer(msg *dns.Msg, forwarded bool) {
	if msg == nil || len(msg.Question) != 1 {
		return
	}
	if msg.Authoritative {
		e.stats.authority.Add(1)
	}
	if !forwarded && len(msg.Answer) > 0 {
		e.stats.local.Add(1)
	}
	var hops uint64
	positive := false
	for _, rr := range msg.Answer {
		if rr.Header().Rrtype == dns.TypeCNAME {
			hops++
		}
		if rr.Header().Rrtype == msg.Question[0].Qtype || msg.Question[0].Qtype == dns.TypeANY {
			positive = true
		}
	}
	if hops > 0 {
		e.stats.alias.Add(1)
		e.stats.hops.Add(hops)
		for v := e.stats.maxHops.Load(); hops > v && !e.stats.maxHops.CompareAndSwap(v, hops); v = e.stats.maxHops.Load() {
		}
	}
	if msg.Rcode == dns.RcodeNameError {
		e.stats.nx.Add(1)
	} else if msg.Rcode == dns.RcodeSuccess && !positive {
		e.stats.empty.Add(1)
	}
}
