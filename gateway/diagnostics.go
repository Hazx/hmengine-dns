// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/diagnostic"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

type gatewayTrace struct {
	Healthy      int      `json:"healthy"`
	Total        int      `json:"total"`
	Outage       bool     `json:"outage"`
	Backend      string   `json:"backend,omitempty"`
	Cluster      string   `json:"cluster,omitempty"`
	Candidates   []string `json:"candidates,omitempty"`
	CacheVersion string   `json:"cache_version,omitempty"`
	Remaining    *int64   `json:"remaining,omitempty"`
	Negative     bool     `json:"negative,omitempty"`
	Expired      bool     `json:"expired,omitempty"`
	Other        int      `json:"other,omitempty"`
}

// wire、cacheEntry 自发布起不可变。只复制指针，不读取或修改命中次数、使用时间及 LRU。
func (c *Cache) peek(key string) *cachedReply {
	s := c.slot(key)
	s.RLock()
	defer s.RUnlock()
	if item := s.items[key]; item != nil {
		return item.Value.(*cachedReply)
	}
	return nil
}

func (g *Gateway) diagnostics(w http.ResponseWriter, r *http.Request) {
	if g.diagnosticBusy.Add(1) > 4 {
		g.diagnosticBusy.Add(-1)
		platform.Error(w, 429, errors.New("网关诊断并发已达上限"))
		return
	}
	defer g.diagnosticBusy.Add(-1)
	var req diagnostic.Request
	if err := platform.Decode(w, r, &req); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if req.Mode != "gateway" || len(req.Items) < 1 || len(req.Items) > 2 {
		platform.Error(w, 400, errors.New("仅支持单次或双栈网关推演"))
		return
	}
	rows := []diagnostic.Result{}
	for _, item := range req.Items {
		q, ip, err := item.Decode(platform.IP(r.RemoteAddr))
		if err != nil || item.View != nil {
			platform.Error(w, 400, errors.New("查询条件无效，网关按客户端 IP 匹配视图"))
			return
		}
		rows = append(rows, g.inspect(r.Context(), q, ip))
	}
	platform.JSON(w, 200, rows)
}

func (g *Gateway) inspect(ctx context.Context, q *dns.Msg, ip netip.Addr) (out diagnostic.Result) {
	start := time.Now()
	hs := g.statuses()
	d := &gatewayTrace{Total: len(hs)}
	out.Source = ip.String()
	out.Gateway = d
	var m *dns.Msg
	defer func() { out.Finish(m, start) }()
	step := func(format string, args ...any) { out.Steps = append(out.Steps, fmt.Sprintf(format, args...)) }
	for _, h := range hs {
		if h.Healthy {
			d.Healthy++
		}
	}
	d.Outage = d.Healthy == 0
	step("后端心跳 %d/%d 正常", d.Healthy, d.Total)
	if d.Outage {
		step("故障缓存模式，按最后可用策略检查过期缓存")
	}
	var candidates []int
	known := false
	for n, h := range hs {
		if h.IdentityError != "" {
			step("%s · %s", h.Name, h.IdentityError)
			continue
		}
		if h.Healthy == d.Outage {
			if h.DNSReason != "" {
				step("%s · %s", h.Name, h.DNSReason)
			}
			continue
		}
		known = known || h.acl != nil
		if h.access != nil && h.access.index != nil {
			_, p := h.access.index.Source(ip, start.Unix())
			if p != nil {
				out.Link("policies", p.ID, p.CIDR)
			}
		}
		if !h.allows(ip) {
			if h.acl != nil {
				d.Backend = h.Name
				d.Cluster = h.Cluster
				out.PolicyVersion = h.PolicyApplied
			}
			step("%s · 来源未获准或没有来源快照", h.Name)
			continue
		}
		candidates = append(candidates, n)
	}
	if len(candidates) == 0 {
		if known || !d.Outage {
			out.Origin = "来源拒绝"
			m = resolver.Failure(q, dns.RcodeRefused)
		} else {
			out.Origin = "无可用后端"
			m = resolver.Failure(q, dns.RcodeServerFailure)
		}
		return
	}
	suffix := ip.String() + "/" + resolver.Key(q, "")
	if d.Outage {
		g.rankOutage(hs, candidates, suffix, start)
	}
	offset := 0
	if !d.Outage {
		offset = int(g.next.Load() % uint64(len(candidates)))
	}
	keySuffix := suffix
	selectPeer := func(h health) {
		d.Backend = h.Name
		d.Cluster = h.Cluster
		out.Version = h.Version
		out.PolicyVersion = h.PolicyApplied
		out.BlockVersion = ""
		if h.blocks != nil {
			out.BlockVersion = h.blocks.appliedVersion
		}
		out.View = h.clientView(ip)
	}
	var first *health
	found := false
	for j := range candidates {
		n := candidates[(offset+j)%len(candidates)]
		h := hs[n]
		if h.BlockPending {
			step("%s · 屏蔽规则待同步", h.Name)
		}
		if h.PolicyPending {
			step("%s · 访问策略待同步", h.Name)
		}
		if !h.readyAccess(d.Outage) {
			step("%s · 访问策略正在同步，跳过", h.Name)
			continue
		}
		selectPeer(h)
		view := out.View
		if view == "" {
			view = "默认"
		}
		step("%s · 来源允许 · %s 视图", h.Name, view)
		if h.outdated() {
			step("%s · 同组解析版本落后，仅复核无关缓存", h.Name)
		}
		if !d.Outage && h.canForward() {
			d.Candidates = append(d.Candidates, h.Name)
			if first == nil {
				first = &hs[n]
			}
		}
		// 按业务查询的顺序检查直接规则，命中缓存时还要复核 CNAME 目标。
		decide := func(answer *dns.Msg) bool {
			hit := h.blockDecision(q, answer, ip)
			if hit != nil {
				out.Link("blocks", hit.ID, hit.Name)
				if isDenied(hit) {
					out.Origin = "域名屏蔽"
					out.Block = hit
					step("命中屏蔽规则 %s %s", hit.Name, hit.Matched)
					m = model.BlockedReply(q)
					end := h.decisionDeadline(q, answer, ip, start.Unix())
					deadlineMin(&end, hit.ExpiresAt)
					resolver.Cap(m, end)
					if a, ok := m.Ns[0].(*dns.SOA); ok {
						a.Minttl = a.Hdr.Ttl
					}
					return true
				}
				if answer == nil || hit.Matched != "" {
					step("命中放行例外 %s", hit.Name)
				}
			}
			if h.BlockPending && (!d.Outage || h.blocks.appliedVersion == "") {
				return false
			}
			if answer == nil {
				if h.access != nil && h.access.index != nil {
					if p := h.access.index.Domain(q.Question[0].Name, out.View, q.Question[0].Qtype, start.Unix()); p != nil {
						out.Link("policies", p.ID, p.Label())
						step("命中域名策略 %s · %s", p.Label(), p.Effect(q.Question[0].Qtype))
					}
				}
			}
			if reply, mark := h.accessDecision(q, answer, ip); reply != nil {
				out.Origin = "访问策略"
				step("命中访问策略 %s", mark.Action)
				out.Link("policies", mark.ID, mark.Action)
				m = reply
				return true
			}
			return false
		}
		if decide(nil) {
			return
		}
		if h.BlockPending && (!d.Outage || h.blocks.appliedVersion == "") {
			step("%s · 屏蔽快照同步中，跳过缓存", h.Name)
			continue
		}
		if !resolver.Cacheable(q) {
			step("%s · 请求携带不参与缓存的查询参数", h.Name)
			continue
		}
		x := g.Cache.peek(g.Config.Backends[n].Name + "/" + h.accessKey() + keySuffix)
		if x == nil {
			step("%s · 精确缓存未命中", h.Name)
			continue
		}
		found = true
		state := cacheState(x, h, start)
		if state == "business" {
			step("%s · 业务有效期已结束，故障时也不可用", h.Name)
			continue
		}
		if state == "changed" {
			if x.view != h.clientView(ip) {
				step("%s · 解析视图已变化", h.Name)
			} else if x.receipt.Version != h.PolicyApplied || x.receipt.Epoch != h.epoch() {
				step("%s · 访问策略已变化", h.Name)
			} else {
				step("%s · 解析版本已失效", h.Name)
			}
			continue
		}
		expired := state == "stale"
		if expired && !d.Outage {
			step("%s · 缓存已过期，正常模式不使用", h.Name)
			continue
		}
		answer := new(dns.Msg)
		if answer.Unpack(x.wire) != nil {
			step("%s · 缓存报文不可用", h.Name)
			continue
		}
		resolver.Age(answer, uint32(max(0, start.Sub(x.Created)/time.Second)), expired)
		answer.Id = q.Id
		if decide(answer) {
			return
		}
		if x.mark.ID != "" {
			out.Link("policies", x.mark.ID, x.mark.Action)
		}
		d.CacheVersion = x.Version
		d.Negative = x.negative
		d.Expired = expired
		left := max(0, int64(x.Expires.Sub(start)/time.Second))
		d.Remaining = &left
		if x.Version != h.Version {
			step("缓存写入版本与心跳版本不同，当前缓存键仍有效，已复核规则")
		}
		resolver.Cap(answer, h.decisionDeadline(q, answer, ip, start.Unix()))
		resolver.Cap(answer, x.receipt.HardUntil)
		resolver.Finalize(q, answer)
		if x.receipt.Order == "source" {
			g.order.Apply(answer, x.receipt.Order, x.receipt.SetID, x.receipt.Owner, ip.String())
		}
		out.Origin = "网关缓存"
		if expired {
			out.Origin = "过期缓存"
		}
		step("%s · %s · 剩余 %d 秒", h.Name, out.Origin, left)
		m = answer
		return
	}
	// 精确查找失败后仅统计同名同类型的其他条目，不返回其他来源的答案。
	if !found {
		scan, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
		name, typ := model.Name(q.Question[0].Name), dns.TypeToString[q.Question[0].Qtype]
		var otherSource, otherQuery int
		err := g.Cache.visit(scan, g.Cache.watermark(), func(_ int, rows []cacheSample) error {
			for _, row := range rows {
				x := row.x
				if x.Name != name || x.Type != typ {
					continue
				}
				d.Other++
				if x.source != ip {
					otherSource++
				} else if !strings.HasSuffix(x.key, "/"+keySuffix) {
					otherQuery++
				}
			}
			return nil
		})
		if err != nil {
			step("同名缓存补充检查超时")
		} else if d.Other > 0 {
			step("另有 %d 条同名缓存，客户端来源不同 %d 条，查询参数不同 %d 条，版本或后端条件不同 %d 条", d.Other, otherSource, otherQuery, d.Other-otherSource-otherQuery)
		}
	}
	if first != nil {
		selectPeer(*first)
		out.Origin = "待转发"
		step("预计转发至 %s，未发起请求", first.Name)
	} else {
		out.Origin = "无可用后端"
		step("没有可用缓存或可转发后端")
		m = resolver.Failure(q, dns.RcodeServerFailure)
	}
	return
}
