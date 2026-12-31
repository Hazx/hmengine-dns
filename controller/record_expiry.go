// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"hmengine-dns/controller/internal/model"
)

type expiryItem struct {
	ID, Name, View, Type string
	Expires              int64
}

// 每个管理对象只从当前读取节点取一次，不在解析路径或浏览器轮询中扫描。
func (c *Controller) watchExpiry(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		for _, group := range c.managementOptions(c.synchronizationSnapshot(ctx, false)) {
			node, ok := c.node(group.ReadNode)
			if !ok || ctx.Err() != nil {
				continue
			}
			code, raw, err := c.call(ctx, node, "POST", "/api/records/query", []byte(`{"mode":"expiry"}`), nil)
			if err != nil || code != 200 {
				continue
			}
			var report struct {
				Items []expiryItem
				Now   int64
			}
			if json.Unmarshal(raw, &report) != nil || report.Now == 0 {
				continue
			}
			if err = c.recordExpiry(group.Key, node.Name, report.Items, report.Now); err != nil {
				log.Printf("记录到期提醒写入失败：%v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Controller) recordExpiry(group, node string, items []expiryItem, now int64) error {
	j := c.journal
	j.writer.Lock()
	defer j.writer.Unlock()
	rows, err := j.db.Query("SELECT cycle FROM expiry_notice WHERE scope=?", group)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		known[key] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	batch := []map[string]any{}
	for _, r := range items {
		if r.Expires <= now-7*86400 || r.Expires > now+7*86400 {
			continue
		}
		kind := "record_expiring"
		if r.Expires <= now {
			kind = "record_expired"
		}
		cycle := model.Hash([]any{r.ID, r.Expires, kind})
		if known[cycle] {
			continue
		}
		known[cycle] = true
		label := r.Name + " · " + r.Type
		if r.View != "" {
			label += " · " + r.View
		}
		batch = append(batch, map[string]any{"time": time.Now(), "kind": kind, "node": node, "scope": group, "cycle": cycle, "expires": r.Expires, "value": fmt.Sprintf("%s · 到期时间 %s", label, time.Unix(r.Expires, 0).Format("2006-01-02 15:04:05"))})
	}
	for len(batch) > 0 {
		part := batch[:min(len(batch), 250)]
		if err = saveEvents(j.db, part); err != nil {
			return err
		}
		c.metricsMu.Lock()
		c.events = append(c.events, part...)
		c.events = c.events[max(0, len(c.events)-min(1000, c.Config.EventLimit)):]
		c.metricsMu.Unlock()
		batch = batch[len(part):]
	}
	if _, err = j.db.Exec("DELETE FROM expiry_notice WHERE expires<?", now-8*86400); err != nil {
		return err
	}
	return c.pruneEvents(time.Now())
}
