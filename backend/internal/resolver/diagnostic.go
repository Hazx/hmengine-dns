// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/diagnostic"
	"hmengine-dns/backend/internal/model"
)

// 同一批推演只读取一次已发布索引。真实查询使用独立连接、统计和轮询游标。
func (e *Engine) Diagnostics(ctx context.Context, req diagnostic.Request, remote netip.Addr) ([]diagnostic.Result, error) {
	i := e.index.Load()
	if i == nil {
		return nil, errors.New("解析索引不可用")
	}
	live := req.Mode == "query"
	if (!live && req.Mode != "preview") || len(req.Items) < 1 || len(req.Items) > 100 || live && len(req.Items) != 1 {
		return nil, errors.New("诊断模式或数量无效")
	}
	runner := e
	if live {
		runner = e.probe(i)
		defer runner.closeProbe()
		i = runner.index.Load()
	}
	rows := make([]diagnostic.Result, 0, len(req.Items))
	for _, item := range req.Items {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		q, ip, err := item.Decode(remote)
		if err != nil {
			return nil, err
		}
		if item.View != nil && (live || item.Source != "") {
			return nil, errors.New("只允许无来源的离线推演指定视图")
		}
		if item.View != nil && *item.View != "" {
			valid := false
			for _, v := range i.State.Views {
				if !v.Disabled && v.Name == *item.View {
					valid = true
					break
				}
			}
			if !valid {
				rows = append(rows, diagnostic.Result{Reason: "指定视图不存在或已停用", View: *item.View})
				continue
			}
		}
		row := diagnostic.Result{Revision: i.State.Revision, Version: i.Version, PolicyVersion: i.accessVersion, BlockVersion: i.BlockVersion}
		start := time.Now()
		m := runner.traceQuestion(ctx, i, q, ip, item.View, live, &row)
		row.Finish(m, start)
		rows = append(rows, row)
	}
	return rows, nil
}

// 对未命中的精确名称查找管理信息。只查当前名称的停用及过期条目。
func (t *routeMatch) explainMissing(i *Index, name, view string, now int64) {
	if i.inactive == nil {
		return
	}
	for _, idx := range i.inactive[name] {
		r := i.State.Records[idx]
		if r.View != "" && r.View != view {
			continue
		}
		reason := ""
		if r.Disabled {
			reason = "已停用"
		} else if r.ExpiresAt > 0 && r.ExpiresAt <= now {
			reason = "已到期"
		}
		if reason != "" {
			t.step("跳过 %s %s · %s", r.Name, r.Type, reason)
			t.detail.Link("records", r.ID, r.Name+" "+r.Type)
		}
	}
}
func (e *Engine) traceQuestion(ctx context.Context, i *Index, q *dns.Msg, ip netip.Addr, forced *string, live bool, out *diagnostic.Result) (answer *dns.Msg) {
	now := time.Now().Unix()
	name := q.Question[0].Name
	t := &routeMatch{detail: out, live: live, Name: name, View: i.views.Match(ip)}
	var receipt model.AccessReceipt
	defer func() {
		if answer != nil {
			if receipt.HardUntil != 0 && time.Now().Unix() >= receipt.HardUntil {
				out.Reason = errAnswerChanged.Error()
				out.Block = nil
				answer = Failure(q, dns.RcodeServerFailure)
			}
			UniformTTL(answer)
			before := TTL(answer)
			Cap(answer, receipt.HardUntil)
			Finalize(q, answer)
			if TTL(answer) < before {
				t.step("相关记录或规则到期时间限制 TTL 为 %d 秒", TTL(answer))
			}
			t.step("返回 %s · %d 条应答", dns.RcodeToString[answer.Rcode], len(answer.Answer))
		}
		out.Steps = t.Steps
	}()
	if forced == nil {
		out.Source = ip.String()
		allowed, p := i.access.Source(ip, now)
		label := "默认动作"
		if p != nil {
			label = p.CIDR
			receipt.Limit(p.ExpiresAt)
			out.Link("policies", p.ID, p.CIDR)
		}
		if !allowed {
			t.step("来源 %s 被拒绝 · %s", ip, label)
			out.Origin = "来源拒绝"
			return Failure(q, dns.RcodeRefused)
		}
		t.step("来源 %s 允许查询 · %s", ip, label)
	} else {
		t.View = *forced
		t.step("指定视图推演，跳过来源检查")
	}
	out.View = t.View
	t.step("解析视图 · %s", displayView(t.View))
	if forced == nil && t.View != "" {
		for _, v := range i.State.Views {
			if v.Name != t.View || v.Disabled {
				continue
			}
			for _, cidr := range v.CIDRs {
				if prefix, err := netip.ParsePrefix(cidr); err == nil && prefix.Contains(ip) {
					t.step("匹配视图网段 %s", cidr)
					break
				}
			}
			break
		}
	}
	out.Link("views", i.State.ViewID(t.View), displayView(t.View))
	block := func(hit *model.BlockRule) *dns.Msg {
		target := hit.Matched
		if target == "" {
			target = name
		}
		t.step("%s 命中屏蔽规则 %s", target, hit.Name)
		out.Origin = "域名屏蔽"
		out.Block = hit
		out.Link("blocks", hit.ID, hit.Name)
		return receipt.BlockedReply(q)
	}
	if hit := i.Blocks.Decide(name, t.View, now); hit != nil {
		receipt.Limit(hit.ExpiresAt)
		if hit.Action != "allow" {
			return block(hit)
		}
		out.Link("blocks", hit.ID, hit.Name)
		t.step("命中放行例外 %s，继续检查访问策略", hit.Name)
	} else {
		t.step("未命中域名屏蔽")
	}
	var forwarded bool
	ctx, cancel := context.WithTimeout(ctx, e.Timeout)
	defer cancel()
	m, err := e.resolve(ctx, i, q.Copy(), t.View, &forwarded, t, &t.Access, &receipt)
	if err != nil {
		out.Origin = "本地解析"
		out.Reason = err.Error()
		if forwarded {
			out.Origin = "上游解析"
			out.Reason, _ = failureReason(err, isTimeout(err))
		}
		t.step("解析失败 · %s", out.Reason)
		return Failure(q, dns.RcodeServerFailure)
	}
	switch {
	case forwarded && !live:
		out.Origin = "待转发"
		t.step("推演结束，未请求上游")
		return nil
	case forwarded:
		out.Origin = "上游解析"
	case t.Access.Action != "" && t.Access.Action != "allow" && t.Access.Action != "forward":
		out.Origin = "访问策略"
	case t.Zone != "" && len(m.Answer) == 0:
		out.Origin = "权威区域"
	case t.Force && len(m.Answer) == 0:
		out.Origin = "强制解析"
	default:
		out.Origin = "内网记录"
	}
	now = time.Now().Unix()
	if hit := i.Blocks.DecideAliasesFor(m, t.View, now, &receipt); hit != nil {
		if hit.Action != "allow" {
			return block(hit)
		}
		out.Link("blocks", hit.ID, hit.Name)
		t.step("别名 %s 命中放行例外 %s", hit.Matched, hit.Name)
	}
	if p := i.access.AliasFor(q, m, t.View, now, &receipt); p != nil {
		t.step("别名命中访问策略 %s", p.Label())
		out.Link("policies", p.ID, p.Label())
		out.Origin = "访问策略"
		m = p.Reply(q, i.State.DNSRevision, now)
	}
	return m
}

// 仅在隔离实例内同步执行，避免取消后仍有合并请求写入诊断报告。
func (e *Engine) traceUpstream(ctx context.Context, i *Index, q *dns.Msg, t *routeMatch) (*dns.Msg, error) {
	g := i.upstreams[t.Group]
	if g == nil {
		return nil, errors.New("没有可用上游组")
	}
	report := &testReport{}
	r, err := e.queryGroupLogged(ctx, g, q, &forwardingLog{probe: report})
	prior, _ := t.detail.Attempts.([]routingAttempt)
	t.detail.Attempts = append(prior, report.Attempts...)
	for _, a := range report.Attempts {
		tier := "首选"
		if a.Tier == "fallback" {
			tier = "备用"
		}
		t.step("%s · %s · %s%s", tier, a.Address, a.Rcode, a.Reason)
	}
	if r != nil && err == nil {
		for _, rr := range r.Answer {
			if alias, ok := rr.(*dns.CNAME); ok {
				t.step("上游 CNAME %s → %s", alias.Hdr.Name, alias.Target)
			}
		}
	}
	return r, err
}
