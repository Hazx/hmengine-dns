// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"fmt"
	"strings"

	"github.com/miekg/dns"
	"hmengine-dns/backend/internal/model"
)

// 只读管理快照。查询复用 Index.lookup 的优先级，不创建上游连接或访问数据库。
type recordGraph struct {
	asOf         int64
	index        Index
	byRR         map[dns.RR]*model.Record
	incoming     map[string][]*model.Record
	wildcardRefs map[string][]*model.Record
}

func isActiveRecord(r model.Record, now int64) bool {
	return !r.Disabled && (r.ExpiresAt == 0 || r.ExpiresAt > now)
}

func relationTarget(rr dns.RR) string {
	var target string
	switch v := rr.(type) {
	case *dns.CNAME:
		target = v.Target
	case *dns.MX:
		target = v.Mx
	case *dns.SRV:
		target = v.Target
	case *dns.NS:
		target = v.Ns
	case *dns.SOA:
		target = v.Ns
	case *dns.PTR:
		target = v.Ptr
	}
	if target == "" || target == "." {
		return ""
	}
	return model.Name(target)
}

func relationParent(name string) string {
	_, parent, _ := strings.Cut(name, ".")
	if parent == "" {
		return "."
	}
	return parent
}

func buildRecordGraph(s model.State, now int64, reverse bool) *recordGraph {
	g := &recordGraph{
		asOf:         now,
		index:        Index{State: s, records: make(map[string][]entry), names: make(map[string]bool)},
		byRR:         make(map[dns.RR]*model.Record),
		incoming:     make(map[string][]*model.Record),
		wildcardRefs: make(map[string][]*model.Record),
	}
	bp := model.NewBlockPolicy(s)
	g.index.Blocks, _ = bp.Compile()
	for _, z := range s.Zones {
		g.index.names[z.View+"/"+z.Name] = true
	}
	if reverse {
		for _, v := range s.Records {
			if strings.HasPrefix(v.Name, "*.") && isActiveRecord(v, now) {
				g.wildcardRefs[v.Name] = nil
			}
		}
	}
	for i := range s.Records {
		v := &s.Records[i]
		if !isActiveRecord(*v, now) {
			continue
		}
		rr, err := model.RR(*v)
		if err != nil || rr == nil {
			continue
		}
		g.byRR[rr] = v
		key := v.View + "/" + v.Name
		g.index.records[key] = append(g.index.records[key], entry{rr: rr, forceResolve: v.ForceResolve})
		for n := v.Name; ; n = relationParent(n) {
			g.index.names[v.View+"/"+n] = true
			if n == "." {
				break
			}
		}
		if !reverse {
			continue
		}
		switch v.Type {
		case "CNAME", "MX", "SRV":
			if target := relationTarget(rr); target != "" {
				g.incoming[target] = append(g.incoming[target], v)
				// 具体目标还可能绑定到通配记录。匹配时仍经 lookup 检查最近祖先及覆盖关系。
				if len(g.wildcardRefs) > 0 && !strings.HasPrefix(target, "*.") {
					for n := relationParent(target); ; n = relationParent(n) {
						wild := "*." + n
						if n == "." {
							wild = "*."
						}
						if _, present := g.wildcardRefs[wild]; present {
							g.wildcardRefs[wild] = append(g.wildcardRefs[wild], v)
						}
						if n == "." {
							break
						}
					}
				}
			}
		}
	}
	return g
}

func (g *recordGraph) policy(name, view string) string {
	var chosen *model.Policy
	for i := range g.index.State.Policies {
		v := &g.index.State.Policies[i]
		if (v.View == "" || v.View == view) && model.Under(name, v.Suffix) && (chosen == nil || len(v.Suffix) > len(chosen.Suffix)) {
			chosen = v
		}
	}
	if chosen == nil || chosen.Action == "allow" {
		return ""
	}
	effect := map[string]string{"refuse": "拒绝", "nxdomain": "返回 NXDOMAIN", "address": "指定地址 " + chosen.Value}[chosen.Action]
	return "访问策略 " + chosen.Suffix + " · " + effect
}

func (g *recordGraph) zone(name, view string) string {
	zone := ""
	for _, z := range g.index.State.Zones {
		if (z.View == "" || z.View == view) && model.Under(name, z.Name) && len(z.Name) > len(zone) {
			zone = z.Name
		}
	}
	return zone
}

func (g *recordGraph) upstream(name, view string) string {
	group, suffix := "default", ""
	for _, f := range g.index.State.Forwards {
		if (f.View == "" || f.View == view) && model.Under(name, f.Suffix) && len(f.Suffix) > len(suffix) {
			group, suffix = f.Group, f.Suffix
		}
	}
	return "上游 DNS（" + group + "）"
}

func (g *recordGraph) blockedBy(name, view string) *model.BlockRule {
	if b := g.index.Blocks.Decide(name, view, g.asOf); b != nil && b.Action != "allow" {
		return b
	}
	return nil
}

func (g *recordGraph) restriction(name, view string, checkPolicy bool) string {
	if b := g.blockedBy(name, view); b != nil {
		scope := b.View
		if scope == "" {
			scope = "所有视图"
		}
		return "命中屏蔽规则 " + b.Name + "（" + scope + "）"
	}
	if checkPolicy {
		return g.policy(name, view)
	}
	return ""
}

func forced(rs []entry) bool {
	for _, e := range rs {
		if e.forceResolve {
			return true
		}
	}
	return false
}

func (g *recordGraph) missing(name, view, zone string, rs []entry, exists bool) string {
	switch {
	case zone != "" && model.Under(name, zone):
		if exists {
			return "权威区域 " + zone + " 内无此类型，不转发"
		}
		return "权威区域 " + zone + " 内无此名称，返回 NXDOMAIN"
	case forced(rs):
		return "强制解析，无此类型时不转发"
	default:
		return "可能转交" + g.upstream(name, view)
	}
}

// 引用默认视图的记录时，排除已由同名记录覆盖的视图；指定视图也可继承默认视图中的引用方。
func (g *recordGraph) references(name, view, scope string) []*model.Record {
	refs := g.incoming[name]
	wild := g.wildcardRefs[name]
	var result []*model.Record
	for _, group := range [][]*model.Record{refs, wild} {
		for _, r := range group {
			sourceView := r.View
			if scope != "" {
				if sourceView != "" && sourceView != scope {
					continue
				}
				if sourceView == "" && len(g.index.records[scope+"/"+r.Name]) > 0 {
					continue
				}
				sourceView = scope
			}
			if g.blockedBy(r.Name, sourceView) != nil || g.policy(r.Name, sourceView) != "" {
				continue
			}
			target := name
			if strings.HasPrefix(name, "*.") {
				rr, err := model.RR(*r)
				if err != nil {
					continue
				}
				target = relationTarget(rr)
			}
			if g.blockedBy(target, sourceView) != nil {
				continue
			}
			rs, _ := g.index.lookup(sourceView, target)
			if len(rs) > 0 {
				resolve := g.byRR[rs[0].rr]
				if resolve.View != view || resolve.Name != name {
					continue
				}
			} else if target != name {
				continue
			}
			result = append(result, r)
		}
	}
	return result
}

// RelationRow 保留解析所需的字段，避免重复携带整条记录和大段备注。
type RelationRow struct {
	Name  string `json:"name"`
	View  string `json:"view,omitempty"`
	Type  string `json:"type"`
	Value string `json:"value"`
	State string `json:"state,omitempty"`
	Depth int    `json:"depth,omitempty"`
}

type RecordGraph struct {
	Current    RelationRow   `json:"current"`
	Force      bool          `json:"force"`
	Common     string        `json:"common,omitempty"`
	Zone       string        `json:"zone,omitempty"`
	Rule       string        `json:"rule,omitempty"`
	Wildcard   string        `json:"wildcard,omitempty"`
	Chain      []RelationRow `json:"chain"`
	Result     string        `json:"result"`
	References []RelationRow `json:"references"`
	SameName   []RelationRow `json:"same_name"`
}

func relationRow(v model.Record, now int64) RelationRow {
	row := RelationRow{Name: v.Name, View: v.View, Type: v.Type, Value: v.Value, State: "启用"}
	if v.Disabled {
		row.State = "停用"
	} else if v.ExpiresAt > 0 && v.ExpiresAt <= now {
		row.State = "已到期"
	}
	return row
}

func (g *recordGraph) trace(out *RecordGraph, record model.Record, now int64) {
	if !isActiveRecord(record, now) {
		out.Result = "此记录" + out.Current.State + "，不参与当前解析"
		return
	}
	if out.Rule != "" {
		out.Result = "直接查询受屏蔽规则或访问策略限制"
		return
	}
	view := record.View
	rr, err := model.RR(record)
	if err != nil {
		out.Result = "记录值无效"
		return
	}
	name := relationTarget(rr)
	if name == "" {
		out.Result = "本地 " + record.Type + " 记录"
		return
	}
	zone := out.Zone
	// MX、SRV 等的目标主机需要由客户端另行解析，只有 CNAME 由服务端追踪。
	hostQuery := record.Type != "CNAME"
	if hostQuery {
		zone = g.zone(name, view)
	}
	seen := make(map[string]bool)
	for depth := 1; depth < 16; depth++ {
		if seen[name] {
			out.Result = "检测到循环引用 " + name
			return
		}
		seen[name] = true
		if rule := g.restriction(name, view, hostQuery && depth == 1); rule != "" {
			out.Result = name + " " + rule
			return
		}
		rs, exists := g.index.lookup(view, name)
		next := ""
		for _, item := range rs {
			target := g.byRR[item.rr]
			if target.Type != "CNAME" && target.Type != "A" && target.Type != "AAAA" {
				continue
			}
			row := relationRow(*target, now)
			row.Depth = depth
			out.Chain = append(out.Chain, row)
			if target.Type == "CNAME" {
				next = relationTarget(item.rr)
			}
		}
		if next != "" {
			name = next
			continue
		}
		if len(out.Chain) > 0 && out.Chain[len(out.Chain)-1].Type != "CNAME" {
			out.Result = "命中本地地址记录"
		} else {
			out.Result = name + " " + g.missing(name, view, zone, rs, exists)
		}
		return
	}
	out.Result = "CNAME 链达到 16 层限制"
}

func RecordRelations(s model.State, record model.Record, now int64) RecordGraph {
	g := buildRecordGraph(s, now, true)
	out := RecordGraph{
		Current: relationRow(record, now),
		Zone:    g.zone(record.Name, record.View),
		Rule:    g.restriction(record.Name, record.View, true),
	}
	rs, _ := g.index.lookup(record.View, record.Name)
	out.Force = forced(rs)
	if record.CommonRecordID != "" {
		for _, v := range s.CommonRecords {
			if v.ID == record.CommonRecordID {
				out.Common = v.Name
				if out.Common == "" {
					out.Common = v.Value
				}
				if v.Disabled {
					out.Common += "（已停用，原关联仍有效）"
				}
				break
			}
		}
	}
	for _, r := range s.Records {
		if r.ID != record.ID && r.Name == record.Name {
			out.SameName = append(out.SameName, relationRow(r, now))
		}
	}
	if strings.HasPrefix(record.Name, "*.") {
		out.Wildcard = "当前为通配记录，精确名称和更近的祖先优先"
	} else if len(rs) > 0 && g.byRR[rs[0].rr].Name != record.Name {
		out.Wildcard = "当前由 " + g.byRR[rs[0].rr].Name + " 匹配"
	} else if record.Name != "." {
		parent := relationParent(record.Name)
		wild := "*." + parent
		if parent == "." {
			wild = "*."
		}
		if len(g.index.records[record.View+"/"+wild])+len(g.index.records["/"+wild]) > 0 {
			out.Wildcard = "精确名称优先于 " + wild
		}
	}
	g.trace(&out, record, now)
	out.References = g.dependencies(record, now, nil)
	return out
}

// 默认视图中的 CNAME 被其他视图继承时，整条链都需要在查询方视图重新核对。
func (g *recordGraph) reaches(start, scope string, target model.Record) bool {
	for depth := 0; depth < 16; depth++ {
		if g.blockedBy(start, scope) != nil {
			return false
		}
		records, _ := g.index.lookup(scope, start)
		if len(records) == 0 {
			return false
		}
		current := g.byRR[records[0].rr]
		if current.Name == target.Name && current.View == target.View {
			return true
		}
		if current.Type != "CNAME" {
			return false
		}
		start = relationTarget(records[0].rr)
	}
	return false
}

// 只沿 CNAME 扩展反向链。批量移除时跳过同时移除的引用方。
func (g *recordGraph) dependencies(record model.Record, now int64, live map[string]bool) []RelationRow {
	type hop struct {
		RelationRow
		scope string
	}
	seen := map[string]bool{record.ID: true}
	queue := []hop{{relationRow(record, now), record.View}}
	var result []RelationRow
	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]
		if ref.Depth >= 16 {
			continue
		}
		for _, r := range g.references(ref.Name, ref.View, ref.scope) {
			if seen[r.ID] || live != nil && !live[r.ID] {
				continue
			}
			if ref.Depth > 0 && ref.scope == "" && r.View != "" && !g.reaches(ref.Name, r.View, record) {
				continue
			}
			seen[r.ID] = true
			item := relationRow(*r, now)
			item.Depth = ref.Depth + 1
			result = append(result, item)
			if r.Type == "CNAME" {
				scope := ref.scope
				if scope == "" {
					scope = r.View
				}
				queue = append(queue, hop{item, scope})
			}
		}
	}
	return result
}

// RecordImpacts 只处理将失效的记录。普通编辑和同记录集仍有可用地址时不重复告警。
func RecordImpacts(old, next model.State, now int64) []string {
	live := make(map[string]bool, len(next.Records))
	for _, r := range next.Records {
		if isActiveRecord(r, now) {
			live[r.ID] = true
		}
	}
	var before, after *recordGraph
	var warnings []string
	visited := map[[3]string]bool{}
	skipped := 0
	for _, r := range old.Records {
		if !isActiveRecord(r, now) || live[r.ID] {
			continue
		}
		key := [3]string{r.View, r.Name, r.Type}
		if visited[key] {
			continue
		}
		visited[key] = true
		if before == nil {
			before = buildRecordGraph(old, now, true)
			after = buildRecordGraph(next, now, false)
		}
		prior := before.index.records[r.View+"/"+r.Name]
		if len(prior) == 0 || before.restriction(r.Name, r.View, true) != "" {
			continue
		}
		remaining := after.index.records[r.View+"/"+r.Name]
		last := true
		for _, entry := range remaining {
			if after.byRR[entry.rr].Type == r.Type {
				last = false
				break
			}
		}
		rs, exists := after.index.lookup(r.View, r.Name)
		zone := after.zone(r.Name, r.View)
		forceLost := forced(prior) && !forced(rs) && zone == ""
		if !last && !forceLost {
			continue
		}
		if len(warnings) >= 100 {
			skipped++
			continue
		}
		label := r.Name + "（" + displayView(r.View) + "）"
		var effects []string
		if last {
			effects = append(effects, "最后一条有效 "+r.Type+" 记录将失效")
			if strings.HasPrefix(r.Name, "*.") {
				effects = append(effects, "原来命中此通配记录的子域名可能改变解析结果")
			}
			if len(rs) > 0 {
				chosen := after.byRR[rs[0].rr]
				if chosen.Name != r.Name {
					effects = append(effects, "将匹配通配记录 "+chosen.Name+"（"+displayView(chosen.View)+"）")
				} else if chosen.View != r.View {
					effects = append(effects, "将回退到默认视图")
				}
			}
			answered := false
			for _, item := range rs {
				t := after.byRR[item.rr].Type
				if t == r.Type || t == "CNAME" {
					answered = true
					break
				}
			}
			if !answered {
				effects = append(effects, r.Type+" 查询"+after.missing(r.Name, r.View, zone, rs, exists))
			}
			var examples []string
			count := 0
			for _, ref := range before.dependencies(r, now, live) {
				if ref.Type != "CNAME" && r.Type != "A" && r.Type != "AAAA" && r.Type != "CNAME" {
					continue
				}
				count++
				if len(examples) < 4 {
					examples = append(examples, ref.Name+" "+ref.Type+"（"+displayView(ref.View)+"）")
				}
			}
			if count > 0 {
				effects = append(effects, fmt.Sprintf("可能影响 %d 条引用记录，包括 %s", count, strings.Join(examples, "、")))
			}
		}
		if forceLost {
			effects = append(effects, "强制解析将失效，其他类型可能重新使用上游 DNS")
		}
		warnings = append(warnings, label+" "+strings.Join(effects, "。")+"。")
	}
	if skipped > 0 {
		warnings = append(warnings, fmt.Sprintf("另有 %d 个记录集受到影响，请分组预览以核对详细信息。", skipped))
	}
	return warnings
}
