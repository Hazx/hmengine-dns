// Copyright (c) 2026-2027 Hazx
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
	"sync"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/controller/internal/diagnostic"
	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

type diagnosticForm struct {
	Mode    string   `json:"mode"`
	Nodes   []string `json:"nodes"`
	Names   []string `json:"names"`
	Types   []string `json:"types"`
	Sources []string `json:"sources"`
	Views   []string `json:"views"`
	RD      bool     `json:"rd"`
	EDNS    bool     `json:"edns"`
	DO      bool     `json:"do"`
	Size    int      `json:"size"`
}
type dnsLine struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	TTL     uint32 `json:"ttl"`
	Section string `json:"section"`
	Origin  string `json:"origin"`
}
type diagnosticRow struct {
	diagnostic.Result
	Node          string    `json:"node"`
	Name          string    `json:"name"`
	Type          string    `json:"type"`
	Cluster       string    `json:"cluster,omitempty"`
	Role          string    `json:"role,omitempty"`
	Response      string    `json:"response"`
	Rcode         string    `json:"rcode"`
	Lines         []dnsLine `json:"records,omitempty"`
	Authoritative bool      `json:"authoritative"`
	Truncated     bool      `json:"truncated"`
	NegativeTTL   *uint32   `json:"negative_ttl,omitempty"`
	TTL           *uint32   `json:"ttl,omitempty"`
	NoData        bool      `json:"nodata"`
	Elapsed       float64   `json:"elapsed_ms"`
	Legacy        bool      `json:"legacy,omitempty"`
	Supported     bool      `json:"block_supported"`
	Skipped       bool      `json:"skipped,omitempty"`
}

func (f diagnosticForm) questions() ([]diagnostic.Question, error) {
	if f.Mode != "preview" && f.Mode != "query" && f.Mode != "gateway" {
		return nil, errors.New("未知诊断模式")
	}
	n := len(f.Nodes)
	if n < 1 || n > 8 {
		return nil, errors.New("请选择 1 至 8 个节点")
	}
	if len(f.Names) == 0 || len(f.Types) == 0 || len(f.Types) > 2 || len(f.Sources) > 0 && len(f.Views) > 0 {
		return nil, errors.New("请核对域名、类型和来源条件")
	}
	if f.Mode != "preview" && (len(f.Names) > 1 || len(f.Sources) > 1 || len(f.Views) > 0) {
		return nil, errors.New("批量域名、来源和指定视图仅支持离线推演")
	}
	if len(f.Names)*len(f.Types)*max(1, len(f.Sources), len(f.Views))*n > 100 {
		return nil, errors.New("最多推演 100 个组合，含节点数")
	}
	if f.EDNS && (f.Size < 512 || f.Size > 4096) || !f.EDNS && f.DO {
		return nil, errors.New("请检查 EDNS 开关及 UDP 大小（512 至 4096）")
	}
	var out []diagnostic.Question
	seen := map[string]bool{}
	for _, name := range f.Names {
		input := strings.TrimSpace(name)
		if input == "" || len(input) > 1024 || strings.Contains(input, "*") {
			return nil, errors.New("请输入具体的查询名称，根域请显式填写 .")
		}
		for _, kind := range f.Types {
			typ := dns.StringToType[strings.ToUpper(strings.TrimSpace(kind))]
			if typ == 0 || typ >= dns.TypeTKEY && typ < dns.TypeANY || typ == dns.TypeOPT || typ == 65535 || len(f.Types) > 1 && typ != dns.TypeA && typ != dns.TypeAAAA {
				return nil, errors.New("不支持的查询类型")
			}
			normalized, err := model.RoutingSuffix(input)
			if ip, e := netip.ParseAddr(input); e == nil && ip.Zone() == "" && typ == dns.TypePTR {
				normalized, err = dns.ReverseAddr(ip.Unmap().String())
			}
			if err != nil {
				return nil, errors.New("查询名称无效，请检查域名、服务标签或反向地址")
			}
			msg := new(dns.Msg).SetQuestion(normalized, typ)
			msg.RecursionDesired = f.RD
			if f.EDNS {
				msg.SetEdns0(uint16(f.Size), f.DO)
			}
			wire, e := msg.Pack()
			if e != nil {
				return nil, errors.New("无法编码查询报文")
			}
			for j := 0; j < max(1, len(f.Views), len(f.Sources)); j++ {
				q := diagnostic.Question{Wire: wire}
				key := fmt.Sprintf("%s/%d/", normalized, typ)
				if len(f.Views) > 0 {
					q.View = &f.Views[j]
					key += *q.View
				}
				if len(f.Sources) > 0 {
					ip, e := netip.ParseAddr(strings.TrimSpace(f.Sources[j]))
					if e != nil || ip.Zone() != "" {
						return nil, errors.New("请输入有效的 IPv4 或 IPv6 地址")
					}
					q.Source = ip.Unmap().String()
					key += q.Source
				}
				if seen[key] {
					return nil, errors.New("存在重复查询条件，请删除重复项")
				}
				seen[key] = true
				out = append(out, q)
			}
		}
	}
	return out, nil
}

func (row *diagnosticRow) unpack(q *dns.Msg) {
	if len(row.Wire) == 0 {
		return
	}
	m := new(dns.Msg)
	err := m.Unpack(row.Wire)
	row.Wire = nil
	if err != nil || !m.Response || m.Id != q.Id || len(m.Question) != 1 || !strings.EqualFold(m.Question[0].Name, q.Question[0].Name) || m.Question[0].Qtype != q.Question[0].Qtype {
		row.Reason = "DNS 应答与查询不匹配或无法解码"
		return
	}
	row.Response = m.String()
	row.Rcode = dns.RcodeToString[m.Rcode]
	if row.Rcode == "" {
		row.Rcode = fmt.Sprintf("RCODE%d", m.Rcode)
	}
	row.Authoritative = m.Authoritative
	row.Truncated = m.Truncated
	answered := false
	for j, set := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for k, rr := range set {
			h := rr.Header()
			if h.Rrtype == dns.TypeOPT {
				continue
			}
			origin := row.Origin
			if j == 0 {
				if row.Origin == "上游解析" && k < row.LocalAnswers {
					origin = "内网记录"
				}
				if h.Rrtype == q.Question[0].Qtype || q.Question[0].Qtype == dns.TypeANY {
					answered = true
				}
				if row.TTL == nil || h.Ttl < *row.TTL {
					v := h.Ttl
					row.TTL = &v
				}
			}
			if soa, ok := rr.(*dns.SOA); ok && j == 1 {
				v := min(h.Ttl, soa.Minttl)
				row.NegativeTTL = &v
			}
			val := rr.String()
			if parts := strings.SplitN(val, "\t", 5); len(parts) == 5 {
				val = parts[4]
			}
			row.Lines = append(row.Lines, dnsLine{h.Name, dns.TypeToString[h.Rrtype], val, h.Ttl, []string{"answer", "authority", "additional"}[j], origin})
		}
	}
	row.NoData = m.Rcode == dns.RcodeSuccess && !answered && !m.Truncated && (len(m.Ns) == 0 || row.NegativeTTL != nil)
	if !row.NoData && m.Rcode != dns.RcodeNameError {
		row.NegativeTTL = nil
	}
}

func (c *Controller) diagnosticViews(w http.ResponseWriter, r *http.Request, s session) {
	name := r.URL.Query().Get("node")
	n, ok := c.node(name)
	if !ok || !c.isBackend(name) {
		platform.Error(w, 400, errors.New("请选择后端节点"))
		return
	}
	st, e := c.liveNode(r.Context(), name)
	if e != nil || st["diagnostic_schema"] != float64(1) {
		platform.Error(w, 409, errors.New("节点不可用或未提供诊断视图"))
		return
	}
	code, data, e := c.call(r.Context(), n, "GET", "/api/diagnostics", nil, nil)
	if e != nil || code != 200 || !json.Valid(data) {
		platform.Error(w, 502, errors.New("无法读取可用视图"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (c *Controller) diagnostics(w http.ResponseWriter, r *http.Request, s session) {
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	var form diagnosticForm
	legacy := r.URL.Path == "/api/diagnose"
	if legacy {
		var v struct{ Node, Name, Type, Source string }
		if e := platform.Decode(w, r, &v); e != nil {
			platform.Error(w, 400, e)
			return
		}
		form = diagnosticForm{Mode: "query", Nodes: []string{v.Node}, Names: []string{v.Name}, Types: []string{v.Type}, RD: true, EDNS: true, DO: true, Size: 1232}
		if v.Source != "" {
			form.Sources = []string{v.Source}
		}
	} else if e := platform.Decode(w, r, &form); e != nil {
		platform.Error(w, 400, e)
		return
	}
	items, e := form.questions()
	if e != nil {
		platform.Error(w, 400, e)
		return
	}
	seen := map[string]bool{}
	for _, name := range form.Nodes {
		if _, ok := c.node(name); !ok || seen[name] || c.isBackend(name) == (form.Mode == "gateway") {
			platform.Error(w, 400, errors.New("诊断目标无效或重复"))
			return
		}
		seen[name] = true
	}
	if c.diagnosticBusy.Add(1) > 8 {
		c.diagnosticBusy.Add(-1)
		platform.Error(w, 429, errors.New("诊断请求过多，请稍后重试"))
		return
	}
	defer c.diagnosticBusy.Add(-1)
	rows := make([]diagnosticRow, len(items)*len(form.Nodes))
	var wg sync.WaitGroup
	for j, name := range form.Nodes {
		target, _ := c.node(name)
		section := rows[j*len(items) : (j+1)*len(items)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.diagnosticTarget(r.Context(), target, form.Mode, items, section, s)
		}()
	}
	wg.Wait()
	if legacy {
		if rows[0].Response == "" {
			platform.Error(w, 502, errors.New(rows[0].Reason))
			return
		}
		platform.JSON(w, 200, rows[0])
		return
	}
	platform.JSON(w, 200, map[string]any{"time": time.Now().Unix(), "rows": rows})
}

func (c *Controller) diagnosticTarget(ctx context.Context, target platform.Node, mode string, items []diagnostic.Question, rows []diagnosticRow, s session) {
	st, err := c.liveNode(ctx, target.Name)
	modern := st["diagnostic_schema"] == float64(1)
	for j, item := range items {
		q := new(dns.Msg)
		_ = q.Unpack(item.Wire)
		row := &rows[j]
		row.Node = target.Name
		row.Name = q.Question[0].Name
		row.Type = dns.TypeToString[q.Question[0].Qtype]
		row.Cluster, _ = st["cluster_id"].(string)
		row.Source = item.Source
		if item.View != nil {
			row.View = *item.View
		}
		if mode != "gateway" {
			if st["mode"] == "standalone" {
				row.Role = "单节点"
			} else if st["master"] == target.Name {
				row.Role = "主节点"
			} else if name, _ := st["master"].(string); name != "" {
				row.Role = "副本"
				if st["mode"] == "pair" {
					row.Role = "备节点"
				}
			}
		}
		switch {
		case err != nil:
			row.Reason = "节点无法连接或身份校验失败"
		case !modern && mode != "query":
			row.Reason = "节点版本不支持此模式"
		case mode == "query" && st["paused"] == true:
			row.Reason = "节点已暂停或正在维护"
		case mode == "query" && st["storage_healthy"] == false:
			row.Reason = "节点存储异常"
		}
		if row.Reason != "" {
			row.Skipped = true
		}
	}
	if rows[0].Skipped {
		return
	}
	if mode != "query" {
		c.fetchTrace(ctx, target, diagnostic.Request{Mode: mode, Items: items}, rows)
		return
	}
	// 同一后端的双栈诊断串行执行。每次实际发出前登记，无论取消或失败都按原 ID 收尾。
	for j, item := range items {
		row := &rows[j]
		if ctx.Err() != nil {
			row.Reason = "已取消"
			row.Skipped = true
			continue
		}
		op := nodeOutcome{IP: s.Remote, ID: operationID(), Name: target.Name, Actor: s.User, Action: "diagnose", Time: time.Now().UnixMilli(), Result: "running", Details: row.Type}
		if c.nodeLog(op) != nil {
			row.Reason = "无法登记诊断审计，本次查询未执行"
			row.Skipped = true
			continue
		}
		start := time.Now()
		if modern {
			c.fetchTrace(ctx, target, diagnostic.Request{Mode: mode, Items: items[j : j+1]}, rows[j:j+1])
		} else {
			row.Legacy = true
			c.legacyTrace(ctx, target, item, row)
			row.Elapsed = float64(time.Since(start).Microseconds()) / 1000
		}
		op.Result = "success"
		op.Duration = time.Since(start).Milliseconds()
		op.Message = row.Type + " · " + row.Rcode
		if row.Reason != "" || row.Rcode == "SERVFAIL" || row.Response == "" {
			op.Result = "failed"
			op.Message = row.Type + " · 诊断失败"
		}
		if c.nodeLog(op) != nil {
			row.Reason += " 诊断审计结果未能写入"
		}
	}
}

func (c *Controller) fetchTrace(ctx context.Context, n platform.Node, req diagnostic.Request, rows []diagnosticRow) {
	payload, _ := json.Marshal(req)
	start := time.Now()
	code, raw, err := c.call(ctx, n, "POST", "/api/diagnostics", payload, nil)
	elapsed := float64(time.Since(start).Microseconds()) / 1000
	var detail []diagnostic.Result
	reason := ""
	switch {
	case err != nil:
		reason = diagnosticFailure(err)
	case code == 429:
		reason = "节点诊断并发已达上限"
	case code == 503:
		reason = "节点已暂停或存储异常"
	case code != 200:
		reason = fmt.Sprintf("节点拒绝诊断（HTTP %d）", code)
	case json.Unmarshal(raw, &detail) != nil || len(detail) != len(rows):
		reason = "节点返回的诊断条数或格式无效"
	}
	for j := range rows {
		row := &rows[j]
		row.Elapsed = elapsed
		if reason != "" {
			row.Reason = reason
			continue
		}
		row.Result = detail[j]
		row.Supported = true
		q := new(dns.Msg)
		_ = q.Unpack(req.Items[j].Wire)
		row.unpack(q)
		if req.Mode == "query" && row.Response == "" && row.Reason == "" {
			row.Reason = "节点未返回 DNS 应答"
		}
	}
}

func diagnosticFailure(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "控制器等待目标节点超时"
	}
	if errors.Is(err, context.Canceled) {
		return "查询已取消"
	}
	return "节点连接或响应认证失败"
}
func (c *Controller) legacyTrace(ctx context.Context, n platform.Node, item diagnostic.Question, row *diagnosticRow) {
	h := map[string]string{"Content-Type": "application/dns-message"}
	if item.Source != "" {
		h["X-DNS-Client-IP"] = item.Source
	}
	code, raw, err := c.call(ctx, n, "POST", "/api/diagnose?details=1", item.Wire, h)
	if err != nil {
		row.Reason = diagnosticFailure(err)
		return
	}
	if code != 200 {
		row.Reason = fmt.Sprintf("旧后端 HTTP %d", code)
		return
	}
	var detail diagnostic.Result
	if json.Unmarshal(raw, &detail) == nil && len(detail.Wire) > 0 {
		row.View, row.Block, row.Wire, row.Supported = detail.View, detail.Block, detail.Wire, true
	} else {
		row.Wire = raw
	}
	if row.Block != nil {
		row.Origin = "域名屏蔽"
	}
	q := new(dns.Msg)
	_ = q.Unpack(item.Wire)
	row.unpack(q)
}
