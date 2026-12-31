// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hmengine-dns/controller/internal/platform"
	"net/http"
	"slices"
	"strings"
	"time"
)

// 报告使用字段白名单。节点以本次报告中的序号标记，不输出 URL、原始状态、业务记录或原始事件正文。
func (c *Controller) diagnosticArchive(w http.ResponseWriter, r *http.Request, q consoleQuery, s session) {
	if !slices.Contains([]int{1, 6, 24, 72, 168}, q.Hours) || len(q.Parts) == 0 || len(q.Parts) > 5 {
		platform.Error(w, 400, errors.New("请选择时间和报告内容"))
		return
	}
	if c.console.reporting.Add(1) > 1 {
		c.console.reporting.Add(-1)
		platform.Error(w, 429, errors.New("已有运维报告正在生成"))
		return
	}
	defer c.console.reporting.Add(-1)
	ctx := r.Context()
	now := time.Now()
	start := now.Add(-time.Hour * time.Duration(q.Hours))
	sections := map[string]any{"manifest": map[string]any{"created": now, "from": start, "version": Version, "build": platform.ProgramDigest(), "masked": true}}
	notes := []string{}
	labels := map[string]string{"控制器": "controller"}
	for i, n := range c.Config.Backends {
		labels[n.Name] = fmt.Sprintf("backend-%d", i+1)
	}
	for i, n := range c.Config.Gateways {
		labels[n.Name] = fmt.Sprintf("gateway-%d", i+1)
	}
	name := func(key string) string {
		if v, ok := labels[key]; ok {
			return v
		}
		return "group"
	}
	for _, part := range q.Parts {
		if _, ok := sections[part]; ok {
			continue
		}
		switch part {
		case "health":
			d := c.consoleHealth(s)
			delete(d, "root")
			delete(d, "nodes")
			delete(d, "backup")
			sections[part] = d
		case "nodes":
			data := []map[string]any{}
			c.metricsMu.RLock()
			for _, arr := range [][]platform.Node{c.Config.Backends, c.Config.Gateways} {
				for _, n := range arr {
					hist := c.history[n.Name]
					entry := map[string]any{"node": name(n.Name), "samples": 0}
					if len(hist) > 0 {
						t := hist[len(hist)-1]
						entry["last"] = t.Time
						entry["received"] = t.Error == ""
						for _, k := range []string{"version", "build_id", "mode", "ready", "revision", "storage_healthy", "diagnostic_schema", "node_schema", "audit_schema", "backup_schema", "workspace_schema", "policy_schema"} {
							if v, ok := t.Status[k]; ok {
								entry[k] = v
							}
						}
						entry["master"] = name(fmt.Sprint(t.Status["master"]))
						if ha, ok := t.Status["ha"].(map[string]any); ok {
							for _, k := range []string{"pending", "sync", "read_only", "connected"} {
								entry[k] = ha[k]
							}
						}
						count, bad := 0, 0
						peak := 0.0
						for _, x := range hist {
							if !x.Time.Before(start) {
								count++
								if x.Error != "" {
									bad++
								}
								peak = max(peak, x.QPS)
							}
						}
						entry["samples"] = count
						entry["failed"] = bad
						entry["peak_qps"] = peak
						if res, ok := t.Metrics["resources"].(map[string]any); ok {
							for k, v := range res {
								if n, ok := v.(float64); ok {
									entry[k] = n
								}
							}
						}
					}
					data = append(data, entry)
				}
			}
			c.metricsMu.RUnlock()
			sections[part] = data
		case "events":
			data := []map[string]any{}
			if c.journal == nil {
				notes = append(notes, "事件库不可用")
				continue
			}
			rows, e := c.journal.db.QueryContext(ctx, "SELECT at,node,level,json_extract(payload,'$.kind'),started,ended FROM events WHERE at>=? AND at<=? ORDER BY at DESC LIMIT 2001", start.UnixMilli(), now.UnixMilli())
			if e != nil {
				notes = append(notes, "事件读取失败")
				continue
			}
			for rows.Next() {
				if len(data) >= 2000 {
					notes = append(notes, "仅包含最近 2000 项事件")
					break
				}
				var at int64
				var st, en *int64
				var node, level, kind string
				if rows.Scan(&at, &node, &level, &kind, &st, &en) != nil {
					notes = append(notes, "事件记录不完整")
					break
				}
				k, _, _ := strings.Cut(kind, "/")
				data = append(data, map[string]any{"time": at, "node": name(node), "kind": k, "level": level, "start": st, "end": en})
			}
			if rows.Err() != nil {
				notes = append(notes, "事件查询中断")
			}
			rows.Close()
			sections[part] = data
		case "backup":
			sections[part] = c.backupSummary()
		case "checks":
			if q.Group == "" {
				notes = append(notes, "未选择管理对象")
				continue
			}
			_, n, e := c.managementTarget(ctx, q.Node, false, q.Group)
			if e != nil {
				notes = append(notes, "没有可读取的配置快照")
				continue
			}
			code, raw, e := c.call(ctx, n, "POST", "/api/workspace", []byte(`{"mode":"check"}`), nil)
			var stats struct {
				Counts   map[string]int `json:"counts"`
				Revision uint64         `json:"revision"`
				Objects  int            `json:"objects"`
			}
			if e != nil || code != 200 || json.Unmarshal(raw, &stats) != nil || stats.Counts == nil {
				notes = append(notes, "配置检查不可用")
				continue
			}
			sections[part] = stats
		default:
			platform.Error(w, 400, errors.New("未知报告类型"))
			return
		}
	}
	sections["notice"] = notes
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for k, v := range sections {
		file, err := z.Create(k + ".json")
		if err != nil || json.NewEncoder(file).Encode(v) != nil {
			platform.Error(w, 500, errors.New("生成报告失败"))
			return
		}
	}
	if z.Close() != nil {
		platform.Error(w, 500, errors.New("生成归档失败"))
		return
	}
	op := newLocal(s, "node", "console.export", "脱敏运维报告")
	op.Group = q.Group
	op.Bytes = int64(buf.Len())
	op.Note = fmt.Sprintf("%d 小时 · %s", q.Hours, strings.Join(q.Parts, "、"))
	if c.recordLocal(op) != nil {
		platform.Error(w, 503, errors.New("无法登记导出审计"))
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=dns-controller-"+now.Format("20060102-150405")+".zip")
	w.Header().Set("X-HM-Partial", fmt.Sprint(len(notes)))
	w.Write(buf.Bytes())
}
