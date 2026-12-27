// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/miekg/dns"
	"hmengine-dns/gateway/internal/model"
)

type blockSnapshot struct {
	revision uint64
	version  string
	index    *model.BlockIndex
	pending  bool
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
	if old != nil && old.revision > revision {
		return old
	}
	next := &blockSnapshot{revision: revision, version: version}
	if version == "none" {
		return next
	}
	if old != nil && old.version == version && !old.pending {
		next.index = old.index
		return next
	}
	result, err, _ := g.blockLoads.Do(cluster+"/"+version, func() (any, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(base, "/")+"/api/blocks", nil)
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
		return data.Policy.Compile()
	})
	if err != nil {
		if old != nil {
			next.index = old.index
		}
		next.pending = true
	} else {
		next.index = result.(*model.BlockIndex)
	}
	return next
}

// 同集群共用最新快照，落后副本和晚到的失败结果不能覆盖已应用的规则。
func (g *Gateway) installBlocks(cluster string, next *blockSnapshot) *blockSnapshot {
	old := g.latestBlocks(cluster)
	if next == nil || old != nil && (old.revision > next.revision || old.revision == next.revision && !old.pending) {
		return old
	}
	if next.pending && old != nil {
		next.index = old.index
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
func (h health) blocked(q, m *dns.Msg, ip netip.Addr) bool {
	if h.blocks == nil || h.blocks.index == nil || q.Question[0].Qclass != dns.ClassINET {
		return false
	}
	index := h.blocks.index
	view := index.View(ip)
	return index.Match(q.Question[0].Name, view) != nil || index.MatchAliases(m, view) != nil
}

func (g *Gateway) deny(q *dns.Msg) *dns.Msg {
	g.blocked.Add(1)
	return model.BlockedReply(q)
}
