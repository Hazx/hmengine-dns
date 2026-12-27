// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
)

type blockSnapshot struct {
	revision        uint64
	version         string
	index           *model.BlockIndex
	pending         bool
	appliedVersion  string
	appliedRevision uint64
	appliedAt       int64
	failure         string
	identified      bool
}

func (g *Gateway) latestBlocks(cluster string) *blockSnapshot {
	for _, member := range g.health {
		if member.Cluster == cluster && member.blocks != nil {
			return member.blocks
		}
	}
	return nil
}

// 只在快照摘要变化时读取独立接口。网络与索引构建均在健康状态锁外完成。
func (g *Gateway) loadBlocks(ctx context.Context, base, cluster, version string, revision uint64) *blockSnapshot {
	g.mu.RLock()
	old := g.latestBlocks(cluster)
	g.mu.RUnlock()
	// 兼容未提供屏蔽能力的后端。
	if version == "" {
		return old
	}
	if old != nil && (old.revision > revision || old.revision == revision && old.identified && !old.pending) {
		return old
	}
	next := &blockSnapshot{revision: revision, version: version, appliedVersion: version, appliedRevision: revision, appliedAt: time.Now().Unix()}
	if old != nil && old.appliedVersion == version {
		next.index, next.appliedAt, next.identified = old.index, old.appliedAt, old.identified
		return next
	}
	if version == "none" {
		return next
	}
	result, err, _ := g.blockLoads.Do(cluster+"/"+version, func() (any, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(base, "/")+"/api/blocks?blocks=2", nil)
		if err != nil {
			return nil, err
		}
		resp, err := g.Client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("屏蔽规则 HTTP %d", resp.StatusCode)
		}
		var data struct {
			Cluster string            `json:"cluster_id"`
			Version string            `json:"block_version"`
			Policy  model.BlockPolicy `json:"policy"`
		}
		if err = json.NewDecoder(resp.Body).Decode(&data); err != nil {
			return nil, err
		}
		if data.Cluster != cluster || data.Version != version || data.Policy.Version() != version {
			return nil, errors.New("域名屏蔽快照归属或版本不匹配")
		}
		idx, err := data.Policy.Compile()
		if err != nil {
			return nil, err
		}
		return &blockSnapshot{index: idx, identified: len(data.Policy.Rules) > 0 && data.Policy.Rules[0].ID != ""}, nil
	})
	if err != nil {
		next.failure = err.Error()
		next.pending = true
		next.appliedVersion, next.appliedRevision, next.appliedAt = "", 0, 0
	} else {
		loaded := result.(*blockSnapshot)
		next.index, next.identified = loaded.index, loaded.identified
		next.appliedAt = time.Now().Unix()
	}
	return next
}

// 同集群共用最新快照，落后副本和晚到的失败结果不能覆盖已应用的规则。
func (g *Gateway) installBlocks(cluster string, next *blockSnapshot) *blockSnapshot {
	old := g.latestBlocks(cluster)
	// 滚动升级时允许带规则 ID 的快照在同修订号替换旧格式，不允许反向退化。
	if old == next || next == nil {
		return old
	}
	if old != nil {
		upgrade := !old.identified && next.identified
		if old.revision > next.revision || old.revision == next.revision && !old.pending && !upgrade {
			return old
		}
	}
	if next.pending && old != nil {
		// loadBlocks 可能直接返回早前安装的快照，发布之后不可修改。
		copy := *next
		next = &copy
		next.index, next.appliedVersion, next.appliedRevision, next.appliedAt = old.index, old.appliedVersion, old.appliedRevision, old.appliedAt
		next.identified = old.identified
	}
	for i := range g.health {
		if g.health[i].Cluster == cluster {
			g.health[i].blocks = next
			g.health[i].BlockPending = next.pending
		}
	}
	return next
}

// 最新快照下载失败时，只向已报告该版本的后端转发，避免旧副本放行新规则。
func (h health) behindBlockPolicy() bool {
	return h.BlockPending && h.reportedBlockVersion != h.blocks.version
}

func (h health) staleDenial(hit *model.BlockRule) bool {
	return isDenied(hit) && h.blocks != nil && !h.blocks.pending &&
		h.reportedBlockRevision < h.blocks.revision && h.reportedBlockVersion != h.blocks.version
}

func (h health) recheckAlias(hit *model.BlockRule, ip netip.Addr) *model.BlockRule {
	if hit.Matched == "" {
		return nil
	}
	index := h.blocks.index
	current := index.Match(hit.Matched, index.View(ip))
	if current != nil {
		current.Matched = hit.Matched
	}
	return current
}

func (h health) cacheGeneration() string {
	if h.CacheVersion != "" {
		return h.CacheVersion
	}
	return h.Version
}

func (h health) blockDecision(q, m *dns.Msg, ip netip.Addr) *model.BlockRule {
	if h.blocks == nil || h.blocks.index == nil || q.Question[0].Qclass != dns.ClassINET {
		return nil
	}
	index := h.blocks.index
	view := index.View(ip)
	now := time.Now().Unix()
	direct := index.Decide(q.Question[0].Name, view, now)
	if isDenied(direct) || m == nil {
		return direct
	}
	if alias := index.DecideAliases(m, view, now); isDenied(alias) || direct == nil {
		return alias
	}
	return direct
}

func isDenied(hit *model.BlockRule) bool { return hit != nil && hit.Action != "allow" }

func (h health) blocked(q, m *dns.Msg, ip netip.Addr) bool {
	return isDenied(h.blockDecision(q, m, ip))
}

// 只在客户端最终返回处记账。单次合并回源的每个等待者分别计数，预取和重试不计入。
func (g *Gateway) finalDecision(q, m *dns.Msg, cluster string, hit *model.BlockRule) *dns.Msg {
	if hit == nil {
		return m
	}
	if isDenied(hit) {
		g.blocked.Add(1)
		m = model.BlockedReply(q)
	} else if m == nil || m.Rcode == dns.RcodeRefused || m.Rcode == dns.RcodeServerFailure {
		return m
	}
	g.blockStats.record(cluster, hit, q.Question[0].Name, time.Now().Unix())
	return m
}

// 规则信息与 DNS 响应一并校验签名。旧后端未返回归因时仍然屏蔽，统计标明数据不完整。
func backendBlock(contentType string) *model.BlockRule {
	base, extra, _ := strings.Cut(contentType, "; rule=")
	if base != "application/dns-message; blocked=1" {
		return nil
	}
	var rule model.BlockRule
	if extra != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(extra); err == nil && json.Unmarshal(raw, &rule) == nil && rule.Action != "allow" {
			return &rule
		}
	}
	return &model.BlockRule{}
}
