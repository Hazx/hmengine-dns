// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/miekg/dns"
	"golang.org/x/net/idna"
)

type Block struct {
	EditRevision uint64 `json:"edit_revision,omitempty"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	View         string `json:"view,omitempty"`
	Remark       string `json:"remark,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
	CreatedBy    string `json:"created_by,omitempty"`
	CreatedAt    int64  `json:"created_at,omitempty"`
	UpdatedAt    int64  `json:"updated_at,omitempty"`
	Action       string `json:"action,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	Generation   uint64 `json:"generation,omitempty"`
	Category     string `json:"category,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Source       string `json:"source,omitempty"`
	SourceID     string `json:"source_id,omitempty"`
	OtherSources string `json:"other_sources,omitempty"`
	Batch        string `json:"batch,omitempty"`
}

// BlockName 保留匹配方式，将国际化域名转换为 DNS 使用的 ASCII 形式。
func BlockName(input string) (string, error) {
	s := strings.TrimSpace(input)
	prefix := ""
	for _, p := range []string{"**.", "*."} {
		if strings.HasPrefix(s, p) {
			prefix = p
			s = s[len(p):]
			break
		}
	}
	if strings.ContainsAny(s, "*\\") {
		return "", errors.New("仅支持域名、*.域名 或 **.域名")
	}
	ascii, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return "", fmt.Errorf("无效的屏蔽域名 %q", input)
	}
	name := strings.ToLower(dns.Fqdn(ascii))
	if _, ok := dns.IsDomainName(name); !ok || name == "." || len(name) > 254 || strings.Contains(name, "..") {
		return "", fmt.Errorf("无效的屏蔽域名 %q", input)
	}
	return prefix + name, nil
}

func normalizeBlocks(blocks []Block, views map[string]bool) error {
	if len(blocks) > 100000 {
		return errors.New("屏蔽规则数量超过 100000")
	}
	ids := make(map[string]bool, len(blocks))
	keys := make(map[[2]string]bool, len(blocks))
	for i := range blocks {
		b := &blocks[i]
		name, err := BlockName(b.Name)
		if err != nil {
			return err
		}
		b.Name = name
		if err := validateBlock(*b); err != nil {
			return err
		}
		key := [2]string{b.View, name}
		if ids[b.ID] || !views[b.View] {
			return fmt.Errorf("屏蔽规则 %s 的 ID、视图、备注或时间无效", name)
		}
		if keys[key] {
			return fmt.Errorf("同一视图已存在屏蔽规则 %s", name)
		}
		keys[key], ids[b.ID] = true, true
	}
	return nil
}

type BlockOption struct {
	Name     string `json:"name"`
	Disabled bool   `json:"disabled"`
}

type DeletedBlock struct {
	ViewID    string `json:"view_id,omitempty"`
	Rule      Block  `json:"rule"`
	DeletedAt int64  `json:"deleted_at"`
	DeletedBy string `json:"deleted_by"`
}

type BlockBatch struct {
	ID        string           `json:"id"`
	Actor     string           `json:"actor"`
	Source    string           `json:"source,omitempty"`
	Time      int64            `json:"time"`
	Added     int              `json:"added"`
	Updated   int              `json:"updated"`
	Unchanged int              `json:"unchanged"`
	Removed   int              `json:"removed"`
	Skipped   int              `json:"skipped"`
	UndoneAt  int64            `json:"undone_at,omitempty"`
	Items     []BlockBatchItem `json:"items,omitempty"`
}

// 批次依据独立于审计保留期，记录实际变更的前后快照。省略未修改的规则。
type BlockBatchItem struct {
	// 记录本批次自行切换启停状态的版本，仍允许再次切换或撤销。独立编辑不更新此依据。
	ToggleRevision uint64 `json:"toggle_revision,omitempty"`
	ID             string `json:"id"`
	Before         *Block `json:"before,omitempty"`
	After          *Block `json:"after,omitempty"`
}

func (s State) BlockRetention() int {
	if s.BlockRetentionDays == 0 {
		return DefaultRetentionDays
	}
	return s.BlockRetentionDays
}

func (s State) EffectiveBlockCategories() []BlockOption {
	if len(s.BlockCategories) > 0 {
		return slices.Clone(s.BlockCategories)
	}
	return blockOptions("恶意软件", "钓鱼与欺诈", "勒索软件", "僵尸网络", "恶意控制服务器", "DNS 日志平台", "广告与跟踪", "非授权服务", "企业访问限制", "临时管控", "其他")
}

func (s State) EffectiveBlockSources() []BlockOption {
	if len(s.BlockSources) > 0 {
		return slices.Clone(s.BlockSources)
	}
	return blockOptions("手动添加", "企业内部", "CERT Polska", "外部威胁情报", "安全部门下发", "其他来源")
}

func blockOptions(names ...string) []BlockOption {
	out := make([]BlockOption, len(names))
	for i, v := range names {
		out[i].Name = v
	}
	return out
}

// 主来源和附加来源分开存放，便于按来源移除而不影响其他名单。
// 名称不允许换行，附加来源使用分行文本以保持 Block 值可比较、可独立复制。
func (b Block) SourceNames() []string {
	if b.OtherSources == "" {
		if b.Source == "" {
			return nil
		}
		return []string{b.Source}
	}
	return append([]string{b.Source}, strings.Split(b.OtherSources, "\n")...)
}

func (b Block) Active(now int64) bool {
	return !b.Disabled && (b.ExpiresAt == 0 || b.ExpiresAt > now)
}

func (s *State) PreserveBlockSettings(current State) {
	s.BlockCategories, s.BlockSources = current.BlockCategories, current.BlockSources
	s.BlockRecycleBin, s.BlockRetentionDays = current.BlockRecycleBin, current.BlockRetentionDays
	s.BlockBatches = current.BlockBatches
}

func validateBlock(b Block) error {
	switch b.Action {
	case "", "block":
	case "allow":
		if strings.HasPrefix(b.Name, "*") {
			return errors.New("放行例外仅允许精确域名")
		}
	default:
		return errors.New("无效的屏蔽动作")
	}
	if b.ID == "" || len(b.ID) > 128 || len(b.Remark) > 4096 || b.CreatedAt < 0 || b.UpdatedAt < 0 || b.ExpiresAt < 0 || b.ExpiresAt > 253402300799 || len(b.Batch) > 128 || len(b.Owner) > 256 || len(b.SourceID) > 512 || len(b.OtherSources) > 4096 {
		return fmt.Errorf("屏蔽规则 %s 的标识、负责人、备注或时间无效", b.Name)
	}
	if b.Category != "" && !validBlockOption(b.Category) {
		return errors.New("屏蔽分类名称无效")
	}
	sources := b.SourceNames()
	for i, name := range sources {
		if !validBlockOption(name) || slices.Contains(sources[:i], name) {
			return errors.New("屏蔽来源名称重复或无效")
		}
	}
	return nil
}

// 单行导入也使用正式提交的语法和视图校验，以便定位有问题的行。
func NormalizeBlock(b *Block, views map[string]bool) error {
	v := []Block{*b}
	if err := normalizeBlocks(v, views); err != nil {
		return err
	}
	*b = v[0]
	return nil
}

func validBlockOption(v string) bool {
	return v != "" && len(v) <= 128 && v == strings.TrimSpace(v) && !strings.ContainsAny(v, "\r\n\x00")
}

func (s State) validateBlockSettings() error {
	if s.BlockRetentionDays < 0 || s.BlockRetentionDays > 3650 {
		return errors.New("屏蔽回收站保留天数应为 1 至 3650")
	}
	for _, opts := range [][]BlockOption{s.BlockCategories, s.BlockSources} {
		seen := map[string]bool{}
		for _, opt := range opts {
			if !validBlockOption(opt.Name) || seen[opt.Name] {
				return errors.New("屏蔽分类或来源重复、为空或名称无效")
			}
			seen[opt.Name] = true
		}
	}
	validSnapshot := func(b Block) bool {
		name, err := BlockName(b.Name)
		return err == nil && name == b.Name && validateBlock(b) == nil
	}
	if len(s.BlockRecycleBin) > 0 {
		ids := make(map[string]bool, len(s.BlockRecycleBin))
		for _, d := range s.BlockRecycleBin {
			b := d.Rule
			if !validSnapshot(b) || ids[b.ID] || d.DeletedBy == "" || d.DeletedAt <= 0 {
				return errors.New("屏蔽回收站快照无效或重复")
			}
			ids[b.ID] = true
		}
		for _, b := range s.Blocks {
			if ids[b.ID] {
				return errors.New("屏蔽规则 ID 与回收站重复")
			}
		}
	}
	batches := make(map[string]bool, len(s.BlockBatches))
	for _, batch := range s.BlockBatches {
		if batch.ID == "" || len(batch.ID) > 128 || batches[batch.ID] || batch.Actor == "" || batch.Time <= 0 || batch.UndoneAt < 0 || batch.Added < 0 || batch.Updated < 0 || batch.Unchanged < 0 || batch.Removed < 0 || batch.Skipped < 0 {
			return errors.New("屏蔽批次信息无效或重复")
		}
		batches[batch.ID] = true
		seen := make(map[string]bool, len(batch.Items))
		for _, item := range batch.Items {
			if seen[item.ID] || item.Before == nil && item.After == nil {
				return errors.New("屏蔽批次条目重复或为空")
			}
			seen[item.ID] = true
			for _, b := range []*Block{item.Before, item.After} {
				if b != nil && (b.ID != item.ID || !validSnapshot(*b)) {
					return errors.New("屏蔽批次快照无效")
				}
			}
		}
	}
	return nil
}

// 规则本体由 block 变更审计，回收站和批次另记元数据，避免重复写入完整名单。
func blockMetadataDiff(a, b State, entity func(string, any, any)) []Change {
	if !slices.Equal(a.BlockCategories, b.BlockCategories) {
		entity("block_category", a.EffectiveBlockCategories(), b.EffectiveBlockCategories())
	}
	if !slices.Equal(a.BlockSources, b.BlockSources) {
		entity("block_source", a.EffectiveBlockSources(), b.EffectiveBlockSources())
	}
	if !slices.Equal(a.BlockRecycleBin, b.BlockRecycleBin) {
		tombstones := func(items []DeletedBlock) []map[string]any {
			rows := make([]map[string]any, len(items))
			for i, v := range items {
				rows[i] = map[string]any{"id": v.Rule.ID, "snapshot": Hash([]any{v.Rule, v.ViewID}), "deleted_at": v.DeletedAt, "deleted_by": v.DeletedBy}
			}
			return rows
		}
		entity("block_recycle_bin", tombstones(a.BlockRecycleBin), tombstones(b.BlockRecycleBin))
	}
	if len(a.BlockBatches)+len(b.BlockBatches) > 0 {
		summaries := func(items []BlockBatch) []BlockBatch {
			rows := slices.Clone(items)
			for i := range rows {
				rows[i].Items = nil
			}
			return rows
		}
		entity("block_batch", summaries(a.BlockBatches), summaries(b.BlockBatches))
	}
	if a.BlockRetention() != b.BlockRetention() {
		return []Change{{"block_retention_days", "", a.BlockRetention(), b.BlockRetention()}}
	}
	return nil
}
