// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"fmt"
	"strings"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

// CNAMEConflict 记录候选快照中的全部循环成员，便于批量调整时一次定位不同域名。
type CNAMEConflict struct {
	reason  string
	Records []model.Record
}

func (e *CNAMEConflict) Error() string { return e.reason }

// 仅在管理预览和提交时构造候选索引，复用实际查询的视图回退及最近祖先通配匹配。
func CheckRecords(s model.State, changed map[string]bool, now int64) ([]string, error) {
	idx := Index{names: map[string]bool{}, records: map[string][]entry{}}
	policy := model.NewBlockPolicy(s)
	blocks, err := policy.Compile()
	if err != nil {
		return nil, err
	}
	disabled := map[string]bool{}
	for _, c := range s.CommonRecords {
		disabled[c.ID] = c.Disabled
	}
	idx.installZones(s.Zones)
	views := []string{""}
	for _, v := range s.Views {
		views = append(views, v.Name)
	}
	aliases := []model.Record{}
	addresses := map[[3]string]int{}
	for _, r := range s.Records {
		if r.Disabled || r.ExpiresAt > 0 && r.ExpiresAt <= now {
			continue
		}
		key := r.View + "/" + r.Name
		rr, e := model.RR(r)
		if e != nil {
			return nil, e
		}
		idx.records[key] = append(idx.records[key], entry{rr: rr})
		if r.Type == "A" || r.Type == "AAAA" {
			addresses[[3]string{r.View, r.Name, r.Type}]++
		}
		if r.Type == "CNAME" {
			aliases = append(aliases, r)
		}
		for name := r.Name; ; {
			idx.names[r.View+"/"+name] = true
			if name == "." {
				break
			}
			_, name, _ = strings.Cut(name, ".")
			if name == "" {
				name = "."
			}
		}
	}
	cycles := &CNAMEConflict{}
	members := map[dns.RR]bool{}
	for _, view := range views {
		done := map[string]bool{}
		for _, r := range aliases {
			if r.View != "" && r.View != view {
				continue
			}
			seen := map[string]bool{}
			name := r.Name
			for !done[name] {
				if seen[name] {
					if cycles.reason == "" {
						cycles.reason = fmt.Sprintf("CNAME 存在循环引用：%s（视图 %s）", name, displayView(view))
					}
					// 仅从首次重复点起标记环内记录，不包括环外引用方。
					current := name
					for {
						chain, _ := idx.lookup(view, current)
						members[chain[0].rr] = true
						current = model.Name(chain[0].rr.(*dns.CNAME).Target)
						if current == name {
							break
						}
					}
					break
				}
				seen[name] = true
				matches, _ := idx.lookup(view, name)
				if len(matches) == 0 {
					break
				}
				target, ok := matches[0].rr.(*dns.CNAME)
				if !ok {
					break
				}
				name = model.Name(target.Target)
			}
			for n := range seen {
				done[n] = true
			}
		}
	}
	if cycles.reason != "" {
		for _, r := range aliases {
			if members[idx.records[r.View+"/"+r.Name][0].rr] {
				cycles.Records = append(cycles.Records, r)
			}
		}
		return nil, cycles
	}
	warnings := []string{}
	reported := map[string]bool{}
	warn := func(s string) {
		if !reported[s] {
			warnings = append(warnings, s)
			reported[s] = true
		}
	}
	for _, r := range s.Records {
		if !changed[r.ID] {
			continue
		}
		label := r.Name + "（" + displayView(r.View) + "）"
		if r.ExpiresAt > 0 && r.ExpiresAt <= now {
			warn(label + " 到期时间已过，记录不会生效。")
		}
		if disabled[r.CommonRecordID] {
			warn(label + " 引用的常用记录已停用，原关联仍然有效。")
		}
		if r.View != "" && !r.Disabled && (r.ExpiresAt == 0 || r.ExpiresAt > now) {
			for _, d := range idx.records["/"+r.Name] {
				typ := d.rr.Header().Rrtype
				present := false
				for _, local := range idx.records[r.View+"/"+r.Name] {
					if local.rr.Header().Rrtype == typ {
						present = true
						break
					}
				}
				if !present {
					warn(fmt.Sprintf("%s 的专属记录将覆盖同名默认记录，不再继承默认 %s。", label, dns.TypeToString[typ]))
				}
			}
		}
		scopes := []string{r.View}
		if r.View == "" {
			scopes = views
		}
		for _, view := range scopes {
			if view != "" && r.View == "" && len(idx.records[view+"/"+r.Name]) > 0 {
				continue
			}
			current := r.Name
			for depth := 0; depth < 16; depth++ {
				if rule := blocks.Decide(current, view, now); rule != nil && rule.Action != "allow" {
					warn(fmt.Sprintf("%s 在%s视图命中屏蔽规则 %s，解析将受到限制。", r.Name, displayView(view), rule.Name))
					break
				}
				if depth == 0 && r.Type == "CNAME" {
					current = model.Name(r.Value)
					continue
				}
				matches, _ := idx.lookup(view, current)
				if len(matches) == 0 {
					break
				}
				alias, ok := matches[0].rr.(*dns.CNAME)
				if !ok {
					break
				}
				current = model.Name(alias.Target)
			}
		}
		if r.Disabled || r.ExpiresAt > 0 && r.ExpiresAt <= now {
			continue
		}
		if r.Type == "A" || r.Type == "AAAA" {
			count := addresses[[3]string{r.View, r.Name, r.Type}]
			if count > 1 {
				warn(fmt.Sprintf("%s 有 %d 条 %s 记录，将返回多个地址。", label, count, r.Type))
			}
		}
		if strings.HasPrefix(r.Name, "*.") {
			warn(label + " 为通配记录，已有精确名称优先匹配。")
			continue
		}
		parent := r.Name
		for parent != "." {
			_, parent, _ = strings.Cut(parent, ".")
			if parent == "" {
				parent = "."
			}
			if idx.names[r.View+"/"+parent] || idx.names["/"+parent] {
				wild := "*." + parent
				if parent == "." {
					wild = "*."
				}
				if len(idx.records[r.View+"/"+wild])+len(idx.records["/"+wild]) > 0 {
					warn(label + " 优先于通配记录 " + wild + "。")
				}
				break
			}
		}
	}
	return warnings, nil
}
func displayView(v string) string {
	if v == "" {
		return "默认"
	}
	return v
}
