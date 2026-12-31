// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/miekg/dns"
)

type Record struct {
	RRSet          RRSetOptions `json:"rrset,omitzero"`
	ReverseOf      string       `json:"reverse_of,omitempty"`
	CommonRecordID string       `json:"common_record_id,omitempty"`
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Type           string       `json:"type"`
	Value          string       `json:"value"`
	TTL            uint32       `json:"ttl"`
	View           string       `json:"view,omitempty"`
	Disabled       bool         `json:"disabled,omitempty"`
	ExpiresAt      int64        `json:"expires_at,omitempty"`
	ForceResolve   bool         `json:"force_resolve,omitempty"`
	Owner          string       `json:"owner,omitempty"`
	Project        string       `json:"project,omitempty"`
	Remark         string       `json:"remark,omitempty"`
	CreatedBy      string       `json:"created_by,omitempty"`
	CreatedAt      int64        `json:"created_at,omitempty"`
	UpdatedAt      int64        `json:"updated_at,omitempty"`
}
type Domain struct {
	Name   string            `json:"name"`
	Remark string            `json:"remark"`
	Tags   map[string]string `json:"tags"`
}
type Zone struct {
	ID        string   `json:"id,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
	Owner     string   `json:"owner,omitempty"`
	Project   string   `json:"project,omitempty"`
	Remark    string   `json:"remark,omitempty"`
	CreatedBy string   `json:"created_by,omitempty"`
	CreatedAt int64    `json:"created_at,omitempty"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
	SOA       *ZoneSOA `json:"soa,omitempty"`
	NS        []string `json:"ns,omitempty"`
	Name      string   `json:"name"`
	View      string   `json:"view,omitempty"`
}
type View struct {
	Name      string   `json:"name"`
	CIDRs     []string `json:"cidrs"`
	ID        string   `json:"id,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
	Owner     string   `json:"owner,omitempty"`
	Project   string   `json:"project,omitempty"`
	Remark    string   `json:"remark,omitempty"`
	CreatedBy string   `json:"created_by,omitempty"`
	CreatedAt int64    `json:"created_at,omitempty"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
}
type Group struct {
	ID                      string   `json:"id,omitempty"`
	Remark                  string   `json:"remark,omitempty"`
	Disabled                bool     `json:"disabled,omitempty"`
	DisabledServers         []string `json:"disabled_servers,omitempty"`
	DisabledFallbackServers []string `json:"disabled_fallback_servers,omitempty"`
	Name                    string   `json:"name"`
	Servers                 []string `json:"servers"`
	FallbackServers         []string `json:"fallback_servers,omitempty"`
	PrimaryTimeout          string   `json:"primary_timeout,omitempty"`
	ServerTimeout           string   `json:"server_timeout,omitempty"`
	FallbackServerTimeout   string   `json:"fallback_server_timeout,omitempty"`
}
type Forward struct {
	ID        string `json:"id,omitempty"`
	Remark    string `json:"remark,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
	ViewFirst bool   `json:"view_first,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	Suffix    string `json:"suffix"`
	View      string `json:"view,omitempty"`
	Group     string `json:"group"`
}

// DeletedRecord 保留删除时的记录快照，常用记录变更不改写回收站。
type DeletedRecord struct {
	ViewID    string `json:"view_id,omitempty"`
	Record    Record `json:"record"`
	DeletedAt int64  `json:"deleted_at"`
	DeletedBy string `json:"deleted_by"`
}

// 常用记录回收快照与域名回收快照独立保留，合并只记录去向，不改写历史域名。
type DeletedCommonRecord struct {
	Record    CommonRecord `json:"record"`
	DeletedAt int64        `json:"deleted_at"`
	DeletedBy string       `json:"deleted_by"`
	Reason    string       `json:"reason"`
	Target    string       `json:"target,omitempty"`
}

const DefaultRetentionDays = 30

func (s State) CommonRetention() int {
	if s.CommonRetentionDays == 0 {
		return DefaultRetentionDays
	}
	return s.CommonRetentionDays
}

func (s State) RecordRetention() int {
	if s.RetentionDays == 0 {
		return DefaultRetentionDays
	}
	return s.RetentionDays
}

type State struct {
	SourceDefault       string                `json:"source_default,omitempty"`
	SourceRules         []Policy              `json:"source_rules,omitempty"`
	BlockCategories     []BlockOption         `json:"block_categories,omitempty"`
	BlockSources        []BlockOption         `json:"block_sources,omitempty"`
	BlockBatches        []BlockBatch          `json:"block_batches,omitempty"`
	BlockRecycleBin     []DeletedBlock        `json:"block_recycle_bin,omitempty"`
	BlockRetentionDays  int                   `json:"block_retention_days,omitempty"`
	CommonRecycleBin    []DeletedCommonRecord `json:"common_recycle_bin,omitempty"`
	CommonRetentionDays int                   `json:"common_retention_days,omitempty"`
	RecycleBin          []DeletedRecord       `json:"recycle_bin,omitempty"`
	RetentionDays       int                   `json:"record_retention_days,omitempty"`
	CommonRecords       []CommonRecord        `json:"common_records,omitempty"`
	Blocks              []Block               `json:"blocks,omitempty"`
	Revision            uint64                `json:"revision"`
	DNSRevision         uint64                `json:"dns_revision"`
	Records             []Record              `json:"records"`
	Domains             []Domain              `json:"domains"`
	TagTypes            []string              `json:"tag_types"`
	Zones               []Zone                `json:"zones"`
	Views               []View                `json:"views"`
	Groups              []Group               `json:"groups"`
	Forwards            []Forward             `json:"forwards"`
	Policies            []Policy              `json:"policies"`
	AllowedCIDRs        []string              `json:"allowed_cidrs"`
	BootstrapDNS        BootstrapList         `json:"bootstrap_dns,omitzero"`
}

type Backup struct {
	Meta   *BackupMeta `json:"meta,omitempty"`
	Format string      `json:"format"`
	State  State       `json:"state"`
	SHA256 string      `json:"sha256"`
}

type Command struct {
	CommonIncluded bool   `json:"common_records_included,omitempty"`
	BlocksIncluded bool   `json:"blocks_included,omitempty"`
	ID             string `json:"id"`
	Actor          string `json:"actor"`
	Time           int64  `json:"time"`
	Expected       uint64 `json:"expected"`
	State          State  `json:"state"`
}

func (b *Backup) Validate() error {
	if !b.validBackupDigest() {
		return errors.New("备份格式或 SHA-256 校验失败")
	}
	MigrateLegacyRemarks(&b.State)
	return Normalize(&b.State)
}

func Default() State {
	return State{BootstrapDNS: DefaultBootstrap(), Groups: []Group{{Name: "default", Servers: []string{"udp://223.5.5.5:53", "tcp://223.5.5.5:53"}}}}
}
func Name(s string) string { return strings.ToLower(dns.Fqdn(strings.TrimSpace(s))) }
func Under(name, zone string) bool {
	return name == zone || strings.HasSuffix(name, "."+zone) || zone == "."
}
func ValidName(s string) bool {
	_, ok := dns.IsDomainName(s)
	return ok && !strings.ContainsAny(s, " \t\r\n")
}
func Hash(v any) string {
	b, _ := json.Marshal(v)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
func DNSHash(s State) string {
	s.clearRoutingMetadata()
	s.clearZoneMetadata()
	s.clearAccessMetadata()
	s.Views = ActiveViews(s.Views)
	s.PreserveBlockSettings(State{})
	s.CommonRecycleBin = nil
	s.CommonRetentionDays = 0
	s.RecycleBin = nil
	s.RetentionDays = 0
	s.BootstrapDNS = s.EffectiveBootstrap()
	s.CommonRecords = nil
	s.Revision = 0
	s.DNSRevision = 0
	s.Domains = nil
	s.TagTypes = nil
	s.Blocks = slices.Clone(s.Blocks)
	for i := range s.Blocks {
		b := &s.Blocks[i]
		*b = Block{ID: b.ID, Name: b.Name, View: b.View, Disabled: b.Disabled, Action: b.Action, ExpiresAt: b.ExpiresAt, Generation: b.Generation}
	}
	s.Records = slices.Clone(s.Records)
	for i := range s.Records {
		r := &s.Records[i]
		r.CommonRecordID = ""
		r.ReverseOf = ""
		r.Owner, r.Project, r.Remark, r.CreatedBy = "", "", "", ""
		r.CreatedAt, r.UpdatedAt = 0, 0
	}
	return Hash(s)
}

// MigrateLegacyRemarks moves the old domain remark to each corresponding record.
// Remarks without matching records stay available for a later import or write.
func MigrateLegacyRemarks(s *State) bool {
	if s.Domains == nil && s.TagTypes == nil {
		return false
	}
	remarks := make(map[string]string, len(s.Domains))
	for _, domain := range s.Domains {
		if domain.Remark != "" {
			remarks[Name(domain.Name)] = domain.Remark
		}
	}
	matched := make(map[string]bool, len(remarks))
	for i := range s.Records {
		record := &s.Records[i]
		name := Name(record.Name)
		if remark, ok := remarks[name]; ok {
			matched[name] = true
			if record.Remark == "" {
				record.Remark = remark
			}
		}
	}
	changed := s.TagTypes != nil || (s.Domains != nil && len(s.Domains) == 0)
	s.TagTypes = nil
	kept := make([]Domain, 0, len(s.Domains))
	for _, domain := range s.Domains {
		if domain.Remark == "" || matched[Name(domain.Name)] {
			changed = true
			continue
		}
		if domain.Tags != nil {
			changed = true
			domain.Tags = nil
		}
		kept = append(kept, domain)
	}
	s.Domains = nil
	if len(kept) > 0 {
		s.Domains = kept
	}
	return changed
}
func RR(r Record) (dns.RR, error) {
	return dns.NewRR(fmt.Sprintf("%s %d IN %s %s", r.Name, r.TTL, r.Type, r.Value))
}

func Normalize(s *State) error {
	if err := s.validateBlockSettings(); err != nil {
		return err
	}
	if s.CommonRetentionDays < 0 || s.CommonRetentionDays > 3650 {
		return errors.New("常用记录回收站保留天数须为 1 至 3650 天")
	}
	if len(s.CommonRecycleBin) > 0 {
		// 回收条目不参与关联展开，仅按普通常用记录的格式校验。
		deleted := make(map[string]bool, len(s.CommonRecycleBin))
		archived := State{CommonRecords: make([]CommonRecord, 0, len(s.CommonRecycleBin))}
		for _, item := range s.CommonRecycleBin {
			r := item.Record
			if item.DeletedAt <= 0 || item.DeletedBy == "" || len(item.Target) > 128 || item.Target == r.ID ||
				(item.Reason != "merge" && item.Reason != "delete") || (item.Reason == "merge") != (item.Target != "") {
				return errors.New("常用记录回收站的删除或合并信息无效")
			}
			deleted[r.ID] = true
			archived.CommonRecords = append(archived.CommonRecords, r)
		}
		if err := expandCommon(&archived); err != nil {
			return fmt.Errorf("常用记录回收站：%w", err)
		}
		for _, v := range s.CommonRecords {
			if deleted[v.ID] {
				return errors.New("该常用记录 ID 仍在回收站，请先恢复或使用新 ID")
			}
		}
	}
	if s.RetentionDays < 0 || s.RetentionDays > 3650 {
		return errors.New("记录回收站保留天数须为 1 至 3650 天")
	}
	if len(s.RecycleBin) > 0 {
		deleted := make(map[string]bool, len(s.RecycleBin))
		for _, item := range s.RecycleBin {
			r := item.Record
			if item.DeletedAt <= 0 || item.DeletedBy == "" || r.ID == "" || len(r.ID) > 128 || deleted[r.ID] || !ValidName(r.Name) || !supportedType(r.Type) || r.ExpiresAt < 0 {
				return errors.New("回收站记录或删除信息无效")
			}
			if _, err := RR(r); err != nil {
				return fmt.Errorf("回收站记录 %s 无效", r.Name)
			}
			deleted[r.ID] = true
		}
		for _, r := range s.Records {
			if deleted[r.ID] {
				return errors.New("记录 ID 与回收站重复，请从回收站恢复原记录")
			}
		}
	}
	if err := s.normalizeBootstrap(); err != nil {
		return err
	}
	if len(s.Records) > 100000 || len(s.Domains) > 100000 {
		return errors.New("记录或域名数量超过 100000")
	}
	views := map[string]bool{"": true}
	viewIDs := map[string]bool{}
	groups := map[string]bool{}
	ids := map[string]bool{}
	for i := range s.Views {
		v := &s.Views[i]
		id := ViewKey(*v)
		if viewIDs[id] || len(v.ID) > 128 || v.CreatedAt < 0 || v.UpdatedAt < 0 {
			return errors.New("视图 ID 重复或管理字段无效")
		}
		viewIDs[id] = true
		if v.Name == "" || views[v.Name] || (!v.Disabled && len(v.CIDRs) == 0) {
			return errors.New("视图名称重复、为空或未配置来源网段")
		}
		views[v.Name] = true
		for _, c := range v.CIDRs {
			if _, e := netip.ParsePrefix(c); e != nil {
				return fmt.Errorf("视图网段: %w", e)
			}
		}
	}
	if err := normalizeBlocks(s.Blocks, views); err != nil {
		return err
	}
	for _, c := range s.AllowedCIDRs {
		if _, e := netip.ParsePrefix(c); e != nil {
			return e
		}
	}
	for i := range s.Groups {
		g := &s.Groups[i]
		if g.Name == "" || groups[g.Name] || len(g.Servers) == 0 || len(g.Servers) > 32 || len(g.FallbackServers) > 32 {
			return errors.New("上游组名称重复或服务器数量无效")
		}
		groups[g.Name] = true
		if _, _, _, err := g.Timeouts(); err != nil {
			return fmt.Errorf("上游组 %s: %w", g.Name, err)
		}
		for _, raw := range append(append([]string{}, g.Servers...), g.FallbackServers...) {
			u, e := url.Parse(raw)
			if e != nil || u.Hostname() == "" || u.User != nil {
				return errors.New("上游地址无效")
			}
			switch u.Scheme {
			case "udp", "tcp", "tls":
				if _, e := netip.ParseAddr(u.Hostname()); e != nil && (u.Scheme != "tls" || !ValidName(u.Hostname())) {
					return errors.New("UDP/TCP 上游必须使用 IP 地址，DoT 可使用域名")
				}
				if u.Port() == "" {
					return errors.New("上游地址必须包含端口")
				}
			case "https":
			default:
				return errors.New("上游支持 udp、tcp、tls、https 协议")
			}
		}
	}
	if !groups["default"] {
		return errors.New("必须提供 default 上游组")
	}
	for i := range s.Forwards {
		f := &s.Forwards[i]
		if strings.TrimSpace(f.Suffix) == "" {
			return errors.New("条件转发后缀不能为空")
		}
		f.Suffix = Name(f.Suffix)
		if !ValidName(f.Suffix) || !views[f.View] || !groups[f.Group] {
			return errors.New("条件转发的域名、视图或上游组无效")
		}
	}
	if err := s.validateRoutingFields(); err != nil {
		return err
	}
	zoneKeys := map[[2]string]bool{}
	zoneIDs := map[string]bool{}
	for i := range s.Zones {
		z := &s.Zones[i]
		if strings.TrimSpace(z.Name) == "" {
			return errors.New("区域名称不能为空")
		}
		z.Name = Name(z.Name)
		k := [2]string{z.View, z.Name}
		if !ValidName(z.Name) || !views[z.View] || zoneKeys[k] {
			return errors.New("区域或视图无效、重复")
		}
		zoneKeys[k] = true
		if zoneIDs[ZoneKey(*z)] {
			return errors.New("区域标识重复")
		}
		zoneIDs[ZoneKey(*z)] = true
		if err := z.ValidateSettings(); err != nil {
			return err
		}
	}
	if err := expandCommon(s); err != nil {
		return err
	}
	cnames := map[string]bool{}
	others := map[string]bool{}
	rrsets := map[string]uint32{}
	records := map[string]bool{}
	linkedSets := map[string]bool{}
	for _, r := range s.Records {
		if !r.Disabled && r.CommonRecordID != "" {
			linkedSets[r.View+"/"+Name(r.Name)+"/"+strings.ToUpper(r.Type)] = true
		}
	}
	for i := range s.Records {
		r := &s.Records[i]
		r.Name = Name(r.Name)
		r.Type = strings.ToUpper(r.Type)
		if r.ID == "" || len(r.ID) > 128 || ids[r.ID] || !ValidName(r.Name) || !views[r.View] || r.ExpiresAt < 0 {
			return errors.New("记录 ID、域名、视图或到期时间无效")
		}
		ids[r.ID] = true
		if len(r.Owner) > 4096 || len(r.Project) > 4096 || len(r.Remark) > 4096 {
			return fmt.Errorf("记录 %s 的负责人、项目或备注过长", r.Name)
		}
		if r.CreatedAt < 0 || r.UpdatedAt < 0 {
			return fmt.Errorf("记录 %s 的时间无效", r.Name)
		}
		if !supportedType(r.Type) {
			return fmt.Errorf("不支持的记录类型 %s", r.Type)
		}
		rr, e := RR(*r)
		if e != nil {
			return fmt.Errorf("记录 %s: %w", r.ID, e)
		}
		if rr == nil {
			return fmt.Errorf("记录 %s 的值无效", r.Name)
		}
		if r.Disabled {
			continue
		}
		key := r.View + "/" + r.Name
		if r.Type == "CNAME" {
			if cnames[key] {
				return fmt.Errorf("同一名称只能有一条 CNAME：%s", r.Name)
			}
			cnames[key] = true
		} else {
			others[key] = true
		}
		set := key + "/" + r.Type
		if ttl, ok := rrsets[set]; ok && ttl != r.TTL {
			return errors.New("同一记录集必须使用相同 TTL")
		}
		rrsets[set] = r.TTL
		value := r.Value
		if linkedSets[set] {
			value = canonicalRRValue(rr)
		}
		rk := set + "/" + value
		if records[rk] {
			return fmt.Errorf("重复 DNS 记录：%s %s %s（视图 %q）", r.Name, r.Type, r.Value, r.View)
		}
		records[rk] = true
	}
	if err := normalizeSets(s.Records); err != nil {
		return err
	}
	for k := range cnames {
		if others[k] {
			return fmt.Errorf("CNAME 不能与同名其他记录共存：%s", k)
		}
	}
	domains := map[string]bool{}
	for i := range s.Domains {
		d := &s.Domains[i]
		d.Name = Name(d.Name)
		if !ValidName(d.Name) || domains[d.Name] || len(d.Remark) > 4096 {
			return errors.New("域名备注无效、重复或过长")
		}
		domains[d.Name] = true
	}
	s.Policies = slices.Clone(s.Policies)
	s.SourceRules = slices.Clone(s.SourceRules)
	if err := s.validateAccess(views); err != nil {
		return err
	}
	return nil
}

func SelectView(s State, ip netip.Addr) string {
	idx, _ := CompileViews(ActiveViews(s.Views))
	return idx.Match(ip)
}
func Allowed(cidrs []string, ip netip.Addr) bool {
	if len(cidrs) == 0 {
		return true
	}
	for _, c := range cidrs {
		p, e := netip.ParsePrefix(c)
		if e == nil && p.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}
func ExpiryVersion(s State, now time.Time) string {
	var ids []string
	for _, r := range s.Records {
		if !r.Disabled && r.ExpiresAt > 0 && r.ExpiresAt <= now.Unix() {
			ids = append(ids, r.ID)
		}
	}
	sort.Strings(ids)
	return fmt.Sprintf("%d:%s", s.DNSRevision, Hash(ids))
}

type Change struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Before any    `json:"before,omitempty"`
	After  any    `json:"after,omitempty"`
}

func Diff(a, b State) []Change {
	var out []Change
	entity := func(kind string, x, y any) {
		am := map[string]json.RawMessage{}
		bm := map[string]json.RawMessage{}
		toMap := func(v any, m map[string]json.RawMessage) {
			raw, _ := json.Marshal(v)
			var rows []map[string]json.RawMessage
			_ = json.Unmarshal(raw, &rows)
			for _, r := range rows {
				key := ""
				for _, k := range []string{"id", "name", "suffix"} {
					if r[k] != nil {
						key += string(r[k]) + "/"
					}
				}
				if r["view"] != nil {
					key += string(r["view"])
				}
				if kind == "block" || kind == "common_record" || kind == "group" || kind == "forward" || kind == "zone" || kind == "view" || kind == "policy" || kind == "source_rule" {
					key = string(r["id"])
				}
				val, _ := json.Marshal(r)
				m[key] = val
			}
		}
		toMap(x, am)
		toMap(y, bm)
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		for k := range keys {
			if string(am[k]) != string(bm[k]) {
				out = append(out, Change{kind, k, am[k], bm[k]})
			}
		}
	}
	// 记录本体的变更单独审计，回收站记录删除信息和快照摘要，避免大批删除时重复写入原值。
	if a.RecordRetention() != b.RecordRetention() {
		out = append(out, Change{"record_retention_days", "", a.RecordRetention(), b.RecordRetention()})
	}
	if !slices.Equal(a.RecycleBin, b.RecycleBin) {
		type tombstone struct {
			Snapshot  string `json:"snapshot"`
			ID        string `json:"id"`
			DeletedAt int64  `json:"deleted_at"`
			DeletedBy string `json:"deleted_by"`
		}
		meta := func(items []DeletedRecord) []tombstone {
			rows := make([]tombstone, len(items))
			for i, v := range items {
				rows[i] = tombstone{Hash([]any{v.Record, v.ViewID}), v.Record.ID, v.DeletedAt, v.DeletedBy}
			}
			return rows
		}
		entity("recycle_bin", meta(a.RecycleBin), meta(b.RecycleBin))
	}
	if a.CommonRetention() != b.CommonRetention() {
		out = append(out, Change{"common_retention_days", "", a.CommonRetention(), b.CommonRetention()})
	}
	if !slices.Equal(a.CommonRecycleBin, b.CommonRecycleBin) {
		type commonTombstone struct {
			ID        string `json:"id"`
			Snapshot  string `json:"snapshot"`
			DeletedAt int64  `json:"deleted_at"`
			DeletedBy string `json:"deleted_by"`
			Reason    string `json:"reason"`
			Target    string `json:"target,omitempty"`
		}
		meta := func(items []DeletedCommonRecord) []commonTombstone {
			rows := make([]commonTombstone, len(items))
			for i, v := range items {
				rows[i] = commonTombstone{v.Record.ID, Hash(v.Record), v.DeletedAt, v.DeletedBy, v.Reason, v.Target}
			}
			return rows
		}
		entity("common_recycle_bin", meta(a.CommonRecycleBin), meta(b.CommonRecycleBin))
	}
	entity("record", a.Records, b.Records)
	entity("common_record", a.CommonRecords, b.CommonRecords)
	if !slices.Equal(a.Blocks, b.Blocks) {
		entity("block", a.Blocks, b.Blocks)
	}
	out = append(out, blockMetadataDiff(a, b, entity)...)
	entity("domain", a.Domains, b.Domains)
	entity("zone", ZoneIDs(a.Zones), ZoneIDs(b.Zones))
	entity("view", ViewSnapshots(a.Views), ViewSnapshots(b.Views))
	a.RoutingIDs()
	b.RoutingIDs()
	entity("group", a.Groups, b.Groups)
	entity("forward", a.Forwards, b.Forwards)
	entity("policy", AccessIDs(a.Policies), AccessIDs(b.Policies))
	entity("source_rule", a.Sources(), b.Sources())
	if a.SourceAction() != b.SourceAction() {
		out = append(out, Change{"source_default", "source-default", Policy{ID: "source-default", Action: a.SourceAction()}, Policy{ID: "source-default", Action: b.SourceAction()}})
	}
	if Hash(a.TagTypes) != Hash(b.TagTypes) {
		out = append(out, Change{"tag_types", "", a.TagTypes, b.TagTypes})
	}
	if !slices.Equal(a.EffectiveBootstrap(), b.EffectiveBootstrap()) {
		out = append(out, Change{"bootstrap_dns", "", a.EffectiveBootstrap(), b.EffectiveBootstrap()})
	}
	if a.SourceDefault == "" && b.SourceDefault == "" && Hash(a.AllowedCIDRs) != Hash(b.AllowedCIDRs) {
		out = append(out, Change{"allowed_cidrs", "", a.AllowedCIDRs, b.AllowedCIDRs})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind+out[i].ID < out[j].Kind+out[j].ID })
	return out
}
