// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"hmengine-dns/controller/internal/audit"
	"html"
	"io"
	"net/http"
	"strings"
	"time"
)

func auditCell(s string) string {
	if strings.ContainsAny(s, "\t\r\n") {
		s = strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(s)
	}
	t := strings.TrimSpace(s)
	if t != "" && strings.ContainsAny(t[:1], "=+-@") {
		return "'" + s
	}
	return s
}
func (c *Controller) exportAudit(w http.ResponseWriter, r *http.Request, q auditRequest, s session, x *auditSnapshot) {
	format := q.Format
	mime := map[string]string{"csv": "text/csv", "html": "text/html", "json": "application/json"}[format]
	if mime == "" {
		http.Error(w, "请选择 CSV、JSON 或 HTML", 400)
		return
	}
	if c.auditing.exports.Add(1) > 2 {
		c.auditing.exports.Add(-1)
		http.Error(w, "导出任务繁忙", 429)
		return
	}
	defer c.auditing.exports.Add(-1)
	ids := map[string]bool{}
	for _, key := range q.Selected {
		if x.event(key) == nil {
			http.Error(w, "所选记录已变化", 409)
			return
		}
		ids[key] = true
	}
	scope := "筛选结果"
	total := len(x.rows)
	if len(ids) > 0 {
		total = len(ids)
		scope = "勾选记录"
	}
	if total == 0 {
		http.Error(w, "没有可导出的审计记录", 400)
		return
	}
	item := newLocal(s, "business", "audit.export", strings.ToUpper(format)+" · "+scope)
	item.Group = x.group.Key
	item.Note = fmt.Sprintf("时间范围 %d 至 %d · 计划 %d 条 · 脱敏 %t", x.filter.From, x.filter.To, total, q.Masked)
	item.Count = total
	item.Result = "running"
	if c.recordLocal(item) != nil {
		http.Error(w, "无法保存导出审计", 503)
		return
	}
	// 长报告仅在持续写入时续期，避免沿用整个 HTTP 请求的固定写入截止时间。
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	start := time.Now()
	count := 0
	failed := false
	defer func() {
		item.Count = count
		item.Result = "success"
		if failed || count != total || r.Context().Err() != nil {
			item.Result = "failed"
		}
		elapsed := time.Since(start).Milliseconds()
		item.Duration = &elapsed
		c.recordLocal(item)
	}()
	w.Header().Set("Content-Type", mime+"; charset=utf-8")
	fileScope := "filtered"
	if len(ids) > 0 {
		fileScope = "selected"
	}
	if q.Masked {
		fileScope += "-masked"
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=dns-audit-%s-%d-%s.%s", fileScope, total, start.Format("20060102-150405"), format))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	put := func(s string) {
		if _, e := io.WriteString(w, s); e != nil {
			failed = true
		}
	}
	columns := []string{"操作时间（北京时间）", "操作人", "分类", "动作", "操作对象", "来源 IP", "节点", "来源", "影响数", "业务版本", "解析版本", "耗时 ms", "风险", "结果", "操作 ID", "审计状态"}
	writer := csv.NewWriter(w)
	printRow := func(values []string, head bool) {
		switch format {
		case "csv":
			for i, v := range values {
				values[i] = auditCell(v)
			}
			if writer.Write(values) != nil {
				failed = true
			}
		case "html":
			tag := "td"
			if head {
				tag = "th"
			}
			put("<tr>")
			for _, v := range values {
				put("<" + tag + ">" + html.EscapeString(v) + "</" + tag + ">")
			}
			put("</tr>")
		}
	}
	if format == "csv" {
		put("\ufeff")
	}
	if format == "html" {
		put(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>HMengine-DNS 操作审计</title><style>body{font:14px/1.6 system-ui;color:#253044;margin:24px}table{border-collapse:collapse}td,th{padding:8px;border:1px solid #d9e0f3;overflow-wrap:anywhere}th{background:#f4f6fa}tr{break-inside:avoid}@page{size:landscape}</style><h2>HMengine-DNS 操作审计</h2>`)
		put(fmt.Sprintf("<p>%s · 北京时间 · %d 条 · 不可用或受限的数据源 %d 个</p><table>", start.Format("2006-01-02 15:04:05"), total, len(x.warnings)))
	}
	if format == "json" {
		put(fmt.Sprintf(`{"format":"hmengine-dns-audit/1","unavailable":%d,"rows":[`, len(x.warnings)))
	}
	printRow(columns, true)
	var batch map[string]json.RawMessage
	end := 0
	for pos, v := range x.rows {
		if len(ids) != 0 && !ids[v.Key] {
			continue
		}
		if r.Context().Err() != nil || failed {
			break
		}
		row := *v
		if q.Masked {
			row.Actor = "已隐藏"
			row.Node = "已隐藏"
			row.Object = "已隐藏"
			row.IP = ""
			row.ID = fmt.Sprintf("事件-%d", count+1)
			row.Hash = ""
			row.Related = ""
			row.Copies = nil
		}
		if format == "json" {
			if count > 0 {
				put(",")
			}
			raw, _ := json.Marshal(row)
			put(`{"event":` + string(raw))
			if !q.Masked && !v.Legacy {
				if pos >= end {
					end = min(len(x.rows), pos+256)
					batch = c.auditBatch(r.Context(), x, x.rows[pos:end], ids)
				}
				if data := batch[v.Key]; len(data) > 0 {
					put(`,"raw":` + string(data))
				} else {
					put(`,"details":[`)
					for page := 1; ; page++ {
						detail, err := c.auditDetail(r.Context(), auditRequest{Page: page, Size: 50}, x, v, true)
						if page > 1 {
							put(",")
						}
						if err != nil {
							put(`{"error":"明细不可用，需重新核对"}`)
							failed = true
							break
						}
						raw, _ = json.Marshal(detail)
						put(string(raw))
						if page*50 >= detail.Total || failed || r.Context().Err() != nil {
							break
						}
					}
					put("]")
				}
			}
			put("}")
		} else {
			state := "已记录"
			if row.Conflict {
				state = "内容冲突"
			} else if row.Pending {
				state = "等待转存"
			} else if row.Partial {
				state = "部分可见"
			}
			rev, dns, ms := "", "", ""
			if row.Revision > 0 {
				rev = fmt.Sprint(row.Revision)
			}
			if row.DNS != nil {
				dns = fmt.Sprint(*row.DNS)
			}
			if row.Duration != nil {
				ms = fmt.Sprint(*row.Duration)
			}
			printRow([]string{time.UnixMilli(row.At).In(time.Local).Format("2006-01-02 15:04:05.000"), row.Actor, row.Category, row.Action, row.Object, row.IP, row.Node, row.Source, fmt.Sprint(max(row.Affected, row.Count)), rev, dns, ms, row.Risk, row.Result, row.ID, state}, false)
		}
		count++
		if count%100 == 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			writer.Flush()
			if writer.Error() != nil {
				failed = true
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}
	writer.Flush()
	if writer.Error() != nil {
		failed = true
	}
	if format == "html" {
		put("</table></html>")
	}
	if format == "json" {
		put(fmt.Sprintf(`],"complete":%t}`, !failed && count == total))
	}
}

// 完整导出按组批量读取受版本摘要约束的原始事件，避免为每一行重复请求节点。
// 已过期、异常和超大事件由调用方单项核对，不能静默跳过。
func (c *Controller) auditBatch(ctx context.Context, x *auditSnapshot, rows []*auditEntry, ids map[string]bool) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	groups := map[string][]*auditEntry{}
	db, err := c.auditReadDB()
	if err == nil {
		defer db.Close()
	}
	for _, row := range rows {
		if len(ids) > 0 && !ids[row.Key] || row.Legacy {
			continue
		}
		if row.local != "" && db != nil {
			var raw []byte
			if db.QueryRowContext(ctx, "SELECT data FROM "+row.local+" WHERE id=?", row.ID).Scan(&raw) == nil && json.Valid(raw) {
				out[row.Key] = raw
			}
		} else if len(row.Copies) > 0 {
			name := row.Copies[0].Name
			groups[name] = append(groups[name], row)
		}
	}
	for name, items := range groups {
		st, err := c.liveNode(ctx, name)
		if err != nil || !sameManagementGroup(x.group, syncNode{Name: name, Status: st}) {
			continue
		}
		req := audit.Query{Mode: "export", Keys: map[string]string{}}
		for _, v := range items {
			req.Keys[v.ID] = v.Hash
		}
		var data map[string]json.RawMessage
		if c.auditCall(ctx, name, req, &data) != nil {
			continue
		}
		for _, v := range items {
			if raw := data[v.ID]; len(raw) > 0 {
				out[v.Key] = raw
			}
		}
	}
	return out
}
