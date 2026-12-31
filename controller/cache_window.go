// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"math/big"
	"time"
)

type gatewayCacheWindow struct {
	Schema            int       `json:"schema"`
	Available         *bool     `json:"available"`
	WindowSeconds     uint64    `json:"window_seconds"`
	ResolutionSeconds uint64    `json:"resolution_seconds"`
	CoveredSeconds    uint64    `json:"covered_seconds"`
	Complete          bool      `json:"complete"`
	From              time.Time `json:"from"`
	AsOf              time.Time `json:"as_of"`
	Requests          *uint64   `json:"requests,string"`
	CacheHits         *uint64   `json:"cache_hits,string"`
	Blocked           *uint64   `json:"blocked,string"`
	Stale             *uint64   `json:"stale,string"`
}

type cacheWindowNode struct {
	Name           string `json:"name"`
	Available      bool   `json:"available"`
	Complete       bool   `json:"complete"`
	CoveredSeconds uint64 `json:"covered_seconds"`
	Reason         string `json:"reason,omitempty"`
}

type cacheWindowTotals struct {
	WindowSeconds    uint64            `json:"window_seconds"`
	Available        bool              `json:"available"`
	Complete         bool              `json:"complete"`
	Expected         int               `json:"expected"`
	Reporting        int               `json:"reporting"`
	CoveredSeconds   uint64            `json:"covered_seconds"`
	Requests         string            `json:"requests"`
	MatchedHits      string            `json:"matched_hits"`
	RequestReporting int               `json:"request_reporting"`
	CacheHits        string            `json:"cache_hits"`
	Blocked          string            `json:"blocked,omitempty"`
	BlockedReporting int               `json:"blocked_reporting"`
	Stale            string            `json:"stale"`
	Nodes            []cacheWindowNode `json:"nodes"`
}

func (c *Controller) cacheWindowSummary(latest map[string]Sample, now time.Time) cacheWindowTotals {
	result := cacheWindowTotals{WindowSeconds: 86400, Expected: len(c.Config.Gateways), Nodes: []cacheWindowNode{}}
	var hits, stale, blocked, requests, matchedHits big.Int
	allComplete := true
	interval := min(c.Config.Interval, 2*time.Minute)
	freshness := max(30*time.Second, min(3*interval+10*time.Second, 2*time.Minute))
	for _, node := range c.Config.Gateways {
		entry := cacheWindowNode{Name: node.Name}
		sample, exists := latest[node.Name]
		switch {
		case !exists:
			entry.Reason = "没有采集数据"
		case sample.Error != "":
			entry.Reason = "节点采集异常"
		case now.Sub(sample.Time) > freshness || sample.Time.After(now.Add(30*time.Second)):
			entry.Reason = "采集数据已过期"
		case sample.Status["name"] != node.Name:
			entry.Reason = "节点身份与纳管配置不一致"
		default:
			value, provided := sample.Metrics["cache_window"]
			if !provided {
				entry.Reason = "网关未提供24小时统计"
				break
			}
			raw, err := json.Marshal(value)
			var window gatewayCacheWindow
			if err != nil || json.Unmarshal(raw, &window) != nil || !validCacheWindow(window) {
				entry.Reason = "网关统计格式无效"
				break
			}
			if window.Available != nil && !*window.Available {
				entry.Reason = "网关统计暂无可用基线"
				break
			}
			if difference := window.AsOf.Sub(sample.Time); difference > time.Minute || difference < -time.Minute {
				entry.Reason = "网关统计时间无效"
				break
			}
			entry.Available, entry.Complete, entry.CoveredSeconds = true, window.Complete, window.CoveredSeconds
			if !entry.Complete {
				entry.Reason = "统计覆盖不足24小时"
			}
			// 只用同一批同时提供分子和分母的网关计算命中率，允许滚动升级。
			if window.Requests != nil {
				requests.Add(&requests, new(big.Int).SetUint64(*window.Requests))
				matchedHits.Add(&matchedHits, new(big.Int).SetUint64(*window.CacheHits))
				result.RequestReporting++
			}
			if window.Blocked != nil {
				blocked.Add(&blocked, new(big.Int).SetUint64(*window.Blocked))
				result.BlockedReporting++
			}
			hits.Add(&hits, new(big.Int).SetUint64(*window.CacheHits))
			stale.Add(&stale, new(big.Int).SetUint64(*window.Stale))
			if result.Reporting == 0 || entry.CoveredSeconds < result.CoveredSeconds {
				result.CoveredSeconds = entry.CoveredSeconds
			}
			result.Reporting++
		}
		allComplete = allComplete && entry.Available && entry.Complete
		result.Nodes = append(result.Nodes, entry)
	}
	if result.RequestReporting > 0 {
		result.Requests = requests.String()
		if matchedHits.Cmp(&requests) <= 0 {
			result.MatchedHits = matchedHits.String()
		}
	}
	if result.BlockedReporting > 0 {
		result.Blocked = blocked.String()
	}
	result.Available = result.Reporting > 0
	result.Complete = result.Available && allComplete
	if result.Available {
		result.CacheHits, result.Stale = hits.String(), stale.String()
	}
	return result
}

func validCacheWindow(window gatewayCacheWindow) bool {
	if window.Schema != 1 || window.WindowSeconds != 86400 || window.ResolutionSeconds != 10 || window.CoveredSeconds > 86400 {
		return false
	}
	if window.CacheHits == nil || window.Stale == nil || window.AsOf.IsZero() || window.From.IsZero() || window.From.After(window.AsOf) {
		return false
	}
	if window.Complete && window.CoveredSeconds+10 < 86400 {
		return false
	}
	span := window.AsOf.Sub(window.From)
	return span >= time.Duration(window.CoveredSeconds)*time.Second && span < time.Duration(window.CoveredSeconds+1)*time.Second
}
