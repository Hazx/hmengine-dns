// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
)

type snapshotKind uint8

const (
	policyKind snapshotKind = iota
	blockKind
)

func expectedName(n platform.Node) string {
	if n.ExpectedName != "" {
		return n.ExpectedName
	}
	return n.Name
}

// 发布心跳只登记目标版本。保留原索引供故障缓存复核，未确认的策略不能用于正常查询。
func (g *Gateway) advertiseSnapshots(h *health) {
	rev := h.reportedBlockRevision
	cluster := h.Cluster
	block := g.latestBlocks(cluster)
	if v := h.reportedBlockVersion; v != "" && (block == nil || rev > block.revision || rev == block.revision && v != block.version && !block.identified) {
		next := &blockSnapshot{revision: rev, version: v, pending: true}
		if v == "none" {
			next.pending = false
			next.appliedVersion = v
			next.appliedRevision = rev
			next.appliedAt = time.Now().Unix()
		} else if block != nil && block.appliedVersion == v {
			next.pending = false
			next.appliedVersion = v
			next.appliedRevision = rev
			next.appliedAt = block.appliedAt
			next.index = block.index
			next.identified = block.identified
		}
		block = g.installBlocks(cluster, next)
	}
	h.blocks = block
	policy := g.latestAccess(cluster)
	if v := h.PolicyVersion; v != "" && (policy == nil || rev > policy.revision) {
		next := &policySnapshot{revision: rev, version: v}
		if policy != nil && policy.applied == v {
			next.applied = v
			next.scope = policy.scope
			next.index = policy.index
			next.at = policy.at
		}
		policy = g.installAccess(cluster, next)
	}
	h.assignAccess(policy)
}

func (h health) snapshotTarget(kind snapshotKind) (version string, pending bool) {
	if !h.Healthy || h.IdentityError != "" {
		return "", false
	}
	if kind == blockKind {
		v := h.reportedBlockVersion
		if v == "" || h.blocks == nil || h.blocks.revision > h.reportedBlockRevision {
			return "", false
		}
		// 同一修订可从不带规则 ID 的旧快照单向升级。
		return v, h.blocks.pending && h.blocks.version == v || !h.blocks.identified && h.blocks.version != v
	}
	if h.PolicyVersion == "" || h.access == nil || h.access.revision > h.reportedBlockRevision {
		return "", false
	}
	return h.PolicyVersion, h.PolicyPending && h.access.version == h.PolicyVersion
}
func (h health) sameLink(other health) bool {
	return h.identityEpoch == other.identityEpoch && h.Cluster == other.Cluster && h.Instance == other.Instance && h.ReportedName == other.ReportedName
}

// 每节点每类只有一个工作者及一个待处理信号。保留最新状态即可，不排队重放中间版本。
func (g *Gateway) snapshotLoop(ctx context.Context, n int, kind snapshotKind, wake <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		for {
			if ctx.Err() != nil {
				return
			}
			g.syncSnapshot(ctx, n, kind)
			if _, pending := g.readHealth()[n].snapshotTarget(kind); !pending {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(g.Config.SnapshotRetry):
			}
		}
	}
}

func (g *Gateway) syncSnapshot(parent context.Context, n int, kind snapshotKind) {
	start := g.readHealth()[n]
	version, pending := start.snapshotTarget(kind)
	if !pending {
		return
	}
	group := &g.policyLoads
	if kind == blockKind {
		group = &g.blockLoads
	}
	// 每个集群、版本和快照类型只保留一次下载。限流不占用 DNS 回源名额。
	key := fmt.Sprintf("%d:%s/%s", len(start.Cluster), start.Cluster, version)
	group.Do(key, func() (any, error) {
		select {
		case g.snapshotSlots <- struct{}{}:
			defer func() { <-g.snapshotSlots }()
		case <-parent.Done():
			return nil, parent.Err()
		}
		hs := g.readHealth()
		now := hs[n]
		if v, p := now.snapshotTarget(kind); !p || v != version || !now.sameLink(start) {
			return nil, nil
		}
		candidates := []int{n}
		for i, h := range hs {
			if i == n || h.Cluster != now.Cluster || h.reportedBlockRevision != now.reportedBlockRevision {
				continue
			}
			if v, ready := h.snapshotTarget(kind); v == version && ready && g.Config.Backends[i].URL != g.Config.Backends[n].URL {
				candidates = append(candidates, i)
				break
			}
		}
		ctx, cancel := context.WithTimeout(parent, g.Config.SnapshotTimeout)
		defer cancel()
		var failure error
		for i, idx := range candidates {
			deadline, _ := ctx.Deadline()
			sub, end := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(candidates)-i))
			source := hs[idx]
			b, p, err := g.downloadSnapshot(sub, idx, source, kind, version)
			if err == nil {
				err = sub.Err()
			}
			end()
			if parent.Err() != nil {
				return nil, parent.Err()
			}
			if err != nil {
				failure = err
				continue
			}
			if g.commitSnapshot(idx, source, kind, version, b, p) {
				return nil, nil
			}
			failure = errors.New("下载期间快照来源或版本发生变化")
		}
		if failure != nil {
			var b *blockSnapshot
			var p *policySnapshot
			if kind == blockKind {
				b = &blockSnapshot{revision: now.reportedBlockRevision, version: version, pending: true, failure: failure.Error()}
			} else {
				p = &policySnapshot{revision: now.reportedBlockRevision, version: version, failure: failure.Error()}
			}
			g.commitSnapshot(n, now, kind, version, b, p)
		}
		return nil, failure
	})
}
func (g *Gateway) commitSnapshot(n int, source health, kind snapshotKind, version string, b *blockSnapshot, p *policySnapshot) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	h := g.health[n]
	if v, pending := h.snapshotTarget(kind); !pending || v != version || !h.sameLink(source) || h.reportedBlockRevision != source.reportedBlockRevision {
		return false
	}
	if kind == blockKind {
		g.installBlocks(h.Cluster, b)
	} else {
		g.installAccess(h.Cluster, p)
	}
	g.publishHealth()
	return true
}
func (g *Gateway) downloadSnapshot(ctx context.Context, n int, h health, kind snapshotKind, want string) (*blockSnapshot, *policySnapshot, error) {
	path := "/api/policies/snapshot"
	if kind == blockKind {
		path = "/api/blocks?blocks=2"
	}
	node := g.Config.Backends[n]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(node.URL, "/")+path, nil)
	if err != nil {
		return nil, nil, errors.New("快照地址无效")
	}
	platform.Expect(req, "backend", expectedName(node), h.Cluster, h.Instance)
	resp, err := g.snapshotClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("快照请求失败 (%s)", platform.ErrorCode(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("快照请求 HTTP %d", resp.StatusCode)
	}
	var data struct {
		Cluster      string               `json:"cluster_id"`
		Revision     *uint64              `json:"revision"`
		Version      string               `json:"version"`
		Policy       model.AccessSnapshot `json:"snapshot"`
		BlockVersion string               `json:"block_version"`
		Block        model.BlockPolicy    `json:"policy"`
	}
	raw, err := platform.VerifiedBody(resp.Body, 16<<20)
	if err != nil {
		return nil, nil, err
	}
	if err = json.Unmarshal(raw, &data); err != nil || data.Cluster != h.Cluster || data.Revision != nil && *data.Revision != h.reportedBlockRevision {
		return nil, nil, errors.New("快照归属、内容或修订不匹配")
	}
	rev := h.reportedBlockRevision
	if kind == blockKind {
		if data.BlockVersion != want || data.Block.Version() != want {
			return nil, nil, errors.New("屏蔽快照摘要不匹配")
		}
		idx, e := data.Block.Compile()
		if e != nil {
			return nil, nil, e
		}
		return &blockSnapshot{revision: rev, version: want, appliedVersion: want, appliedRevision: rev, appliedAt: time.Now().Unix(), index: idx, identified: len(data.Block.Rules) > 0 && data.Block.Rules[0].ID != ""}, nil, nil
	}
	if data.Version != want || data.Policy.Version() != want {
		return nil, nil, errors.New("访问策略快照摘要不匹配")
	}
	index, e := data.Policy.Compile()
	if e != nil {
		return nil, nil, e
	}
	data.Policy.Views = nil
	return nil, &policySnapshot{revision: rev, version: want, scope: data.Policy.Version(), applied: want, at: time.Now().Unix(), index: index}, nil
}
