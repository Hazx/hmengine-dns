// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"hmengine-dns/backend/internal/model"
	"net/netip"
	"slices"
	"strings"
)

type policyRequest struct {
	ExtendSeconds                                                             int64 `json:"extend_seconds,omitempty"`
	Anchor                                                                    int64 `json:"anchor,omitempty"`
	Expected                                                                  uint64
	ID, Actor, Action, Token, Fingerprint, Mode, Kind, Target, Event, Default string
	Page                                                                      int
	IDs, IPs, Names, Views, Types                                             []string
	Before                                                                    bool
	Rules                                                                     []model.Policy
	Owner, Project, Remark                                                    *string
	Expires                                                                   *int64
	Draft                                                                     *policyRequest
}
type policyPreview struct {
	Expiry      *expiryImpact  `json:"expiry_impact,omitempty"`
	Changes     []model.Change `json:"changes"`
	Warnings    []string       `json:"warnings"`
	HighRisk    bool           `json:"high_risk"`
	DNS         bool           `json:"dns_changed"`
	Impact      []policyLink   `json:"impact"`
	Ranges      []policyRange  `json:"ranges"`
	Token       string         `json:"token"`
	Fingerprint string         `json:"fingerprint"`
}

func policyPart(s model.State) model.State {
	return model.State{AllowedCIDRs: s.AllowedCIDRs, Policies: s.Policies, SourceDefault: s.SourceDefault, SourceRules: s.SourceRules}
}
func managedAccess(s model.State) bool {
	return s.SourceDefault != "" || slices.ContainsFunc(s.Policies, func(p model.Policy) bool { return p.ID != "" })
}
func protectPolicies(a, b model.State) error {
	if (managedAccess(a) || managedAccess(b)) && model.Hash(policyPart(a)) != model.Hash(policyPart(b)) {
		return errors.New("请通过访问策略专用接口预览和保存")
	}
	return nil
}
func policyTypesOverlap(a, b model.Policy) bool {
	if len(a.Types) == 0 || len(b.Types) == 0 {
		return len(a.Types) == len(b.Types)
	}
	return slices.ContainsFunc(a.Types, func(t string) bool { return slices.Contains(b.Types, t) })
}
func policyKey(p model.Policy) string {
	return strings.Join([]string{p.CIDR, p.Suffix, p.Mode(), p.View, strings.Join(p.Types, ",")}, "\x00")
}
func policyPlan(old model.State, q policyRequest, now int64) (model.State, policyPreview, error) {
	next := commonCandidate(old)
	p := policyPreview{}
	fail := func(e error) (model.State, policyPreview, error) { return old, p, e }
	source := q.Kind == "source"
	if !source && q.Kind != "domain" {
		return fail(errors.New("请选择来源或域名策略"))
	}
	rows := model.AccessIDs(old.Policies)
	if source {
		rows = old.Sources()
		next.AllowedCIDRs = nil
		next.SourceDefault = old.SourceAction()
	}
	positions := map[string]int{}
	scopes := map[string]int{}
	for i, r := range rows {
		positions[r.ID] = i
		key := policyKey(r)
		if _, ok := scopes[key]; ok {
			scopes[key] = -1
		} else {
			scopes[key] = i
		}
	}
	selected := recordSelection(q.IDs)
	touched := map[string]bool{}
	warn := func(msg string) {
		if len(p.Warnings) < 80 {
			p.Warnings = append(p.Warnings, msg)
		}
	}
	stamp := func(r, prior model.Policy) model.Policy {
		r.CreatedAt, r.CreatedBy, r.UpdatedAt, r.Generation = prior.CreatedAt, prior.CreatedBy, prior.UpdatedAt, prior.Generation
		if prior.ID == "" {
			r.CreatedAt = now
			r.CreatedBy = q.Actor
		}
		if model.Hash(r) != model.Hash(prior) {
			r.UpdatedAt = now
			touched[r.ID] = true
		}
		if model.Hash(r.Wire()) != model.Hash(prior.Wire()) {
			r.Generation = old.Revision + 1
		}
		return r
	}
	switch q.Action {
	case "source_default":
		if !source || q.Default != "allow" && q.Default != "refuse" {
			return fail(errors.New("请选择来源默认动作"))
		}
		next.SourceDefault = q.Default
		p.HighRisk = true
		warn("仅改变未命中来源规则的客户端，管理 API 的来源限制保持独立")
	case "save", "import", "restore":
		if len(q.Rules) < 1 || len(q.Rules) > 10000 {
			return fail(errors.New("每次允许提交 1 至 10000 条规则"))
		}
		seen := map[string]int{}
		for i, r := range q.Rules {
			if source != (r.CIDR != "") {
				return fail(fmt.Errorf("第 %d 行规则类别错误或来源为空", i+1))
			}
			if q.Action == "import" {
				r.ID = ""
			}
			// 历史恢复只接受审计快照，普通客户端不可指定旧规则排序。
			archived := r
			r.Legacy = false
			if r.Match == "default" && source {
				return fail(errors.New("请单独设置默认动作"))
			}
			notes, e := r.NormalizeAccess(source)
			if e != nil {
				return fail(fmt.Errorf("第 %d 行：%w", i+1, e))
			}
			for _, n := range notes {
				warn(n)
				p.HighRisk = true
			}
			key := policyKey(r)
			if line, ok := seen[key]; ok {
				return fail(fmt.Errorf("第 %d 行与第 %d 行范围重复", i+1, line))
			}
			seen[key] = i + 1
			j, exists := positions[r.ID]
			if !exists && r.ID != "" && q.Action != "restore" {
				return fail(errors.New("原策略已变化，请刷新"))
			}
			if r.ID == "" && q.Action == "import" {
				j, exists = scopes[key]
				if exists && j < 0 {
					return fail(fmt.Errorf("第 %d 行存在多个旧规则，请先处理重叠项", i+1))
				}
			}
			var prior model.Policy
			if exists {
				prior = rows[j]
				if touched[prior.ID] {
					return fail(errors.New("同一策略不能重复提交"))
				}
				r.ID = prior.ID
				if prior.Legacy && prior.Suffix == r.Suffix && prior.View == r.View && prior.Mode() == r.Mode() && len(r.Types) == 0 && r.Action == prior.Action && r.Seconds(0) == prior.Seconds(0) && slices.Equal(r.IPs(), prior.IPs()) && (r.Other == "" || r.Other == "nodata") {
					r = prior
					r.Owner, r.Project, r.Remark = archived.Owner, archived.Project, archived.Remark
					r.Disabled, r.ExpiresAt = archived.Disabled, archived.ExpiresAt
				} else if prior.Legacy {
					warn("编辑旧规则将按匹配范围、视图和类型判断优先级")
					p.HighRisk = true
				}
				if prior.Mode() != r.Mode() && (r.Mode() == "default" || prior.Mode() == "default") {
					return fail(errors.New("默认动作请单独设置"))
				}
			} else if r.ID == "" {
				r.ID = "policy-" + model.Hash([]any{q.ID, i})[:24]
			}
			if oldIndex, ok := scopes[key]; ok && (!exists || oldIndex != j) {
				return fail(fmt.Errorf("第 %d 行范围已存在，请编辑已有规则", i+1))
			}
			r = stamp(r, prior)
			if q.Action == "restore" && !exists {
				r.CreatedAt = archived.CreatedAt
				r.CreatedBy = archived.CreatedBy
			}
			if exists {
				rows[j] = r
			} else {
				rows = append(rows, r)
			}
			if r.ExpiresAt > 0 && r.ExpiresAt <= now {
				warn(r.Label() + " 已到期，不参与匹配")
			}
			if r.Mode() == "default" || r.Mode() == "sub" || r.Mode() == "suffix" || r.Action == "nxdomain" {
				p.HighRisk = true
			}
			if source {
				prefix, _ := netip.ParsePrefix(r.CIDR)
				if prefix.Bits() == 0 || prefix.Addr().Is4() && prefix.Bits() < 16 || prefix.Addr().Is6() && prefix.Bits() < 48 {
					p.HighRisk = true
					warn(r.CIDR + " 覆盖较大范围")
				}
			}
		}
	case "enable", "disable", "delete", "modify", "expire":
		if len(selected) == 0 || len(selected) != len(q.IDs) {
			return fail(errors.New("请选择有效范围"))
		}
		keep := make([]model.Policy, 0, len(rows))
		for _, r := range rows {
			if !selected[r.ID] {
				keep = append(keep, r)
				continue
			}
			delete(selected, r.ID)
			prior := r
			if r.Match == "default" && q.Action != "delete" {
				return fail(errors.New("请在默认策略中修改默认动作"))
			}
			switch q.Action {
			case "delete":
				touched[r.ID] = true
				continue
			case "enable":
				r.Disabled = false
				if r.ExpiresAt != 0 && r.ExpiresAt <= now {
					warn(r.Label() + " 需要续期后才生效")
				}
			case "disable":
				r.Disabled = true
			case "expire":
				if p.Expiry == nil {
					p.Expiry = &expiryImpact{}
				}
				var e error
				r.ExpiresAt, e = p.Expiry.adjust(r.ExpiresAt, q.ExtendSeconds, q.Anchor, now, q.Expires)
				if e != nil {
					return fail(e)
				}
				if p.Expiry.ToTemporary > 0 || p.Expiry.Shortened > 0 {
					p.HighRisk = true
				}
			case "modify":
				if q.Owner != nil {
					r.Owner = *q.Owner
				}
				if q.Project != nil {
					r.Project = *q.Project
				}
				if q.Remark != nil {
					r.Remark = *q.Remark
				}
			}
			keep = append(keep, stamp(r, prior))
		}
		if len(selected) > 0 {
			return fail(errors.New("所选策略已变化"))
		}
		rows = keep
	default:
		return fail(errors.New("无效的策略操作"))
	}
	if source {
		next.SourceRules = rows
	} else {
		next.Policies = rows
	}
	if e := model.Normalize(&next); e != nil {
		return fail(e)
	}
	p.Changes = model.Diff(policyPart(old), policyPart(next))
	if len(p.Changes) == 0 {
		return old, p, nil
	}
	p.DNS = model.DNSHash(next) != model.DNSHash(old)
	p.HighRisk = p.HighRisk || q.Action == "restore" || q.Action == "delete" || q.Action == "import" || len(q.IDs) > 1 || len(p.Changes) > 1
	if source && p.DNS {
		p.Ranges = policyRanges(old, next, now)
		for _, v := range p.Ranges {
			if v.Before != v.After {
				p.HighRisk = true
				break
			}
		}
		used := usedSourceIDs(next, now)
		for _, r := range rows {
			if r.Active(now) && !used[r.ID] && touched[r.ID] {
				warn(r.CIDR + " 已被更长前缀完全覆盖")
			}
		}
		if next.SourceAction() == "refuse" && !slices.ContainsFunc(rows, func(r model.Policy) bool { return r.Action == "allow" && used[r.ID] }) {
			warn("没有有效的允许规则，全部客户端将被拒绝")
		}
	}
	if p.DNS {
		previous := model.AccessIDs(old.Policies)
		if source {
			previous = old.Sources()
		}
		var changed []model.Policy
		for _, list := range [][]model.Policy{rows, previous} {
			for _, r := range list {
				if touched[r.ID] {
					changed = append(changed, r)
				}
			}
		}
		candidates := policyCandidates(next, changed)
		for _, r := range changed {
			if len(p.Impact) >= 200 {
				break
			}
			links := policyLinks(candidates(r), r, 200-len(p.Impact))
			for _, l := range links {
				if !slices.Contains(p.Impact, l) {
					p.Impact = append(p.Impact, l)
				}
			}
			if !source && r.Mode() != "exact" {
				p.HighRisk = true
			}
		}
		if len(p.Impact) > 0 {
			warn("关联配置表示范围相交，最终结果取决于来源、视图、类型及生效顺序")
			p.HighRisk = true
		}
	}
	return next, p, nil
}
