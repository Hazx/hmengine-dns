// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/resolver"
)

type policySnapshot struct {
	scope    string
	revision uint64
	version  string
	applied  string
	at       int64
	index    *model.AccessIndex
	failure  string
}

func (g *Gateway) latestAccess(cluster string) *policySnapshot {
	for _, h := range g.health {
		if h.Cluster == cluster && h.access != nil {
			return h.access
		}
	}
	return nil
}

func (g *Gateway) loadAccess(ctx context.Context, base, cluster, version string, rev uint64) *policySnapshot {
	g.mu.RLock()
	old := g.latestAccess(cluster)
	g.mu.RUnlock()
	if version == "" || old != nil && old.revision > rev {
		return old
	}
	if old != nil && old.applied == version {
		if old.revision == rev && old.failure == "" {
			return old
		}
		return &policySnapshot{revision: rev, version: version, scope: old.scope, applied: version, at: old.at, index: old.index}
	}
	next := &policySnapshot{revision: rev, version: version}
	value, err, _ := g.policyLoads.Do(cluster+"/"+version, func() (any, error) {
		req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(base, "/")+"/api/policies/snapshot", nil)
		if e != nil {
			return nil, e
		}
		resp, e := g.Client.Do(req)
		if e != nil {
			return nil, errors.New("策略下载失败")
		}
		defer resp.Body.Close()
		var body struct {
			Cluster string               `json:"cluster_id"`
			Version string               `json:"version"`
			Data    model.AccessSnapshot `json:"snapshot"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&body) != nil || body.Cluster != cluster || body.Version != version || body.Data.Version() != version {
			return nil, errors.New("策略快照内容或版本校验失败")
		}
		idx, err := body.Data.Compile()
		if err != nil {
			return nil, err
		}
		body.Data.Views = nil
		return &policySnapshot{scope: body.Data.Version(), index: idx}, nil
	})
	if err != nil {
		next.failure = err.Error()
	} else {
		next.index = value.(*policySnapshot).index
		next.scope = value.(*policySnapshot).scope
		next.applied = version
		next.at = time.Now().Unix()
	}
	return next
}

// 仅安装同组最新快照；下载失败保留上一次有效快照，不改变心跳健康。
func (g *Gateway) installAccess(cluster string, x *policySnapshot) *policySnapshot {
	old := g.latestAccess(cluster)
	if old == x || x == nil {
		return old
	}
	if old != nil {
		if old.revision > x.revision || old.revision == x.revision && old.failure == "" {
			return old
		}
		if x.index == nil {
			copy := *x
			x = &copy
			x.scope = old.scope
			x.index = old.index
			x.applied = old.applied
			x.at = old.at
		}
	}
	for i := range g.health {
		h := &g.health[i]
		if h.Cluster == cluster {
			h.assignAccess(x)
		}
	}
	return x
}
func (h *health) assignAccess(x *policySnapshot) {
	h.access = x
	if x == nil {
		return
	}
	h.PolicyApplied = x.applied
	h.PolicyUpdated = x.at
	h.PolicyPending = x.failure != "" || h.PolicyVersion != x.version
	h.PolicyError = x.failure
}
func (h health) allows(ip netip.Addr) bool {
	if h.access == nil {
		return h.acl.allows(ip)
	}
	if h.access.index == nil {
		return true
	} // 快照尚未就绪时由 readyAccess 阻断请求，不能误报为拒绝。
	ok, _ := h.access.index.Source(ip, time.Now().Unix())
	return ok
}
func (h health) readyAccess(stale bool) bool {
	return h.access == nil || h.access.index != nil && (stale || !h.PolicyPending)
}
func (h health) epoch() int {
	if h.access == nil {
		return 0
	}
	return h.access.index.Epoch(time.Now().Unix())
}
func (h health) accessKey() string {
	if h.access == nil || h.CacheSchema >= 2 {
		return h.namespace
	}
	scope := h.access.scope
	if scope == "" {
		scope = h.access.applied
	}
	return h.namespace + scope + "/" + strconv.Itoa(h.epoch()) + "/"
}
func (h health) accepts(receipt model.AccessReceipt) bool {
	if h.access == nil {
		return receipt.Version == ""
	}
	return h.readyAccess(false) && h.access.applied == receipt.Version && (receipt.Scope >= 2 || h.epoch() == receipt.Epoch)
}
func (h health) accessDecision(q, m *dns.Msg, ip netip.Addr) (*dns.Msg, model.AccessMark) {
	if h.access == nil || h.access.index == nil || q.Question[0].Qclass != dns.ClassINET {
		return nil, model.AccessMark{}
	}
	a := h.access.index
	now := time.Now().Unix()
	v := a.View(ip)
	typ := q.Question[0].Qtype
	p := a.Domain(q.Question[0].Name, v, typ, now)
	if p != nil {
		if response := p.Reply(q, h.access.revision, now); response != nil {
			resolver.Cap(response, h.decisionDeadline(q, m, ip, now))
			return response, p.Mark(p.Effect(typ))
		}
	}
	if alias := a.Alias(q, m, v, now); alias != nil {
		response := alias.Reply(q, h.access.revision, now)
		resolver.Cap(response, h.decisionDeadline(q, m, ip, now))
		return response, alias.Mark(alias.Effect(typ))
	}
	return nil, model.AccessMark{}
}

func extractPolicy(content string, receipt *model.AccessReceipt) (string, error) {
	base, token, ok := strings.Cut(content, "; access=")
	if !ok {
		return content, nil
	}
	raw, e := base64.RawURLEncoding.DecodeString(token)
	if e != nil || json.Unmarshal(raw, receipt) != nil {
		return "", errors.New("访问策略回执无效")
	}
	return base, nil
}

type accessMeter struct {
	receipt model.AccessReceipt
	h       health
	index   int
	mark    model.AccessMark
	blocked bool
	epoch   int
	began   int64
	served  bool
}

func (m *accessMeter) selectNode(h health, n int) {
	*m = accessMeter{h: h, index: n, epoch: h.epoch(), began: time.Now().Unix()}
}
func (g *Gateway) finishAccess(m accessMeter, q *dns.Msg, ip netip.Addr, answer **dns.Msg, err *error) {
	if m.h.Cluster == "" || m.h.access == nil || m.h.access.index == nil {
		return
	}
	g.mu.RLock()
	current := g.health[m.index]
	g.mu.RUnlock()
	now := time.Now().Unix()
	if current.Cluster != m.h.Cluster || current.access == nil || current.access.index == nil || current.PolicyApplied != m.h.PolicyApplied || current.epoch() != m.epoch && (current.CacheSchema < 2 || !current.sameDecision(m.h, q, *answer, ip, m.began, now)) || current.Healthy && current.access.failure != "" {
		*answer = resolver.Failure(q, dns.RcodeServerFailure)
		*err = errors.New("访问策略正在切换")
		return
	}
	allowed, rule := current.access.index.Source(ip, now)
	source := model.AccessMark{}
	if rule != nil {
		source = rule.Mark(rule.Action)
	}
	if !allowed {
		*answer = resolver.Failure(q, dns.RcodeRefused)
		*err = nil
		m.mark = model.AccessMark{}
	} else if m.blocked || *err != nil {
		m.mark = model.AccessMark{}
	}
	if *answer != nil {
		resolver.Cap(*answer, current.decisionDeadline(q, *answer, ip, now))
	}
	g.policyStats.count(m.h.Cluster, now, source, m.mark, !allowed)
}
