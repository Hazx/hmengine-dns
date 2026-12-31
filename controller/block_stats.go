// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"hmengine-dns/controller/internal/model"
)

// 仅接受控制器自己采集的签名快照，浏览器不能伪造统计或改变采集目标。
// 网关离线不应导致规则不可管理，统计不足时显式标记。
func (c *Controller) blockMetrics(ctx context.Context, cluster string, body []byte) ([]byte, error) {
	var req struct{ Mode, ID string }
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &req) != nil || json.Unmarshal(body, &obj) != nil || obj == nil {
		return nil, errors.New("无效的规则查询")
	}
	for k := range obj {
		if strings.EqualFold(k, "gateways") {
			delete(obj, k)
		}
	}
	switch req.Mode {
	case "", "detail", "ids", "export", "stats", "selection":
	default:
		return json.Marshal(obj)
	}
	path := "/api/blocks/stats?cluster_id=" + url.QueryEscape(cluster)
	if req.Mode == "detail" {
		path += "&id=" + url.QueryEscape(req.ID)
	}
	ctx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	snaps := make([]model.BlockGateway, len(c.Config.Gateways))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	// 限制所有并发请求完成后保留的数据，避免网关数与单次响应上限相乘。
	var sizeMu sync.Mutex
	budget := (7 << 20) - len(body)
	for i, g := range c.Config.Gateways {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fail := func(reason string) {
				snaps[i] = model.BlockGateway{Gateway: g.Name, Cluster: cluster, Unavailable: true, Error: reason}
			}
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				fail("采集超时")
				return
			}
			code, raw, err := c.call(ctx, g, "GET", path, nil, nil)
			var snap model.BlockGateway
			if err != nil {
				fail("无法连接网关")
				return
			}
			if code == 404 && json.Unmarshal(raw, &snap) == nil && cluster != "" && snap.Cluster == cluster && snap.Gateway == g.Name {
				return
			}
			if code != 200 || json.Unmarshal(raw, &snap) != nil || snap.Cluster != cluster || snap.Gateway != g.Name {
				fail("未取得当前管理组统计")
				return
			}
			sizeMu.Lock()
			if len(raw) > budget {
				snap.Rules = nil
				snap.Partial = true
				snap.Error = "统计超过查询容量，未计入此网关"
				snap.Unavailable = true
			} else {
				budget -= len(raw)
			}
			sizeMu.Unlock()
			snaps[i] = snap
		}()
	}
	wg.Wait()
	active := snaps[:0]
	for _, s := range snaps {
		if s.Gateway != "" {
			active = append(active, s)
		}
	}
	data, err := json.Marshal(active)
	if err != nil {
		return nil, err
	}
	obj["gateways"] = data
	result, err := json.Marshal(obj)
	if len(result) > 8<<20 {
		return nil, errors.New("选择范围过大，请缩小范围后重试")
	}
	return result, err
}
