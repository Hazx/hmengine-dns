// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"hmengine-dns/backend/internal/model"
)

// 原操作表和复制、快照均保留 hash。记录操作把它用作与用户和原请求绑定的回执，
// 无需在重试时重新展开已改变的配置，保持旧版复制日志、快照使用的摘要长度。
func recordReceipt(actor, fingerprint string) string {
	return model.Hash([3]string{"record/1", actor, fingerprint})
}

func (s *Store) RecordResult(id, actor, fingerprint string) (*Result, error) {
	if id == "" || actor == "" || len(id) > 128 || len(fingerprint) != 64 {
		return nil, errors.New("缺少操作标识、操作员或变更摘要")
	}
	var stored string
	var result Result
	err := s.ReadDB.QueryRow("SELECT hash,revision FROM operations WHERE id=?", id).Scan(&stored, &result.Revision)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if stored != recordReceipt(actor, fingerprint) {
		return &Result{Error: "操作标识已被其他请求使用"}, nil
	}
	return &result, nil
}

// CheckCapacity 按正式提交的版本、操作者与变更内容计算完整封装，绝不写库。
func (s *Store) CheckCapacity(c Command) error {
	old := s.State.Load()
	if c.Expected != old.Revision {
		return ErrConflict
	}
	raw, err := json.Marshal(c.State)
	if err != nil {
		return err
	}
	c.State = model.State{}
	if err = json.Unmarshal(raw, &c.State); err != nil {
		return err
	}
	if err = model.Normalize(&c.State); err != nil {
		return err
	}
	change, err := s.prepareChange(old, &c, commandHash(c))
	if err != nil {
		return err
	}
	if s.Replication {
		_, err = encodeReplicaEntry(change)
	}
	return err
}

// 预览和提交共用本函数，保障记录创建者、时间戳、审计和复制依据的计算一致。
func (s *Store) prepareChange(old *model.State, c *Command, fingerprint string) (ReplicaEntry, error) {
	// 兼容通过全量配置提交删除的客户端。回放旧日志和恢复完整快照沿用原语义。
	if c.RecycleOmitted && !c.Restore {
		c.State.PreserveBlockSettings(*old)
		c.State.BlockRecycleBin = slices.Clone(old.BlockRecycleBin)
		active := make(map[string]bool, len(c.State.Blocks))
		for _, b := range c.State.Blocks {
			active[b.ID] = true
		}
		for _, b := range old.Blocks {
			if !active[b.ID] {
				c.State.BlockRecycleBin = append(c.State.BlockRecycleBin, model.DeletedBlock{Rule: b, DeletedAt: c.Time, DeletedBy: c.Actor})
			}
		}
		present := make(map[string]bool, len(c.State.CommonRecords))
		for _, v := range c.State.CommonRecords {
			present[v.ID] = true
		}
		c.State.CommonRecycleBin = slices.Clone(old.CommonRecycleBin)
		c.State.CommonRetentionDays = old.CommonRetentionDays
		for _, v := range old.CommonRecords {
			if !present[v.ID] {
				c.State.CommonRecycleBin = append(c.State.CommonRecycleBin, model.DeletedCommonRecord{Record: v, DeletedAt: c.Time, DeletedBy: c.Actor, Reason: "delete"})
			}
		}
		existing := make(map[string]bool, len(c.State.Records))
		for _, v := range c.State.Records {
			existing[v.ID] = true
		}
		c.State.RecycleBin = slices.Clone(old.RecycleBin)
		c.State.RetentionDays = old.RetentionDays
		for _, v := range old.Records {
			if !existing[v.ID] {
				c.State.RecycleBin = append(c.State.RecycleBin, model.DeletedRecord{Record: v, DeletedBy: c.Actor, DeletedAt: c.Time})
			}
		}
	}
	if !c.Restore {
		validate := model.ValidateCommonChange
		if c.CommonAction == "merge" {
			validate = model.ValidateCommonMerge
		}
		if err := validate(*old, c.State); err != nil {
			return ReplicaEntry{}, err
		}
	}
	model.MigrateLegacyRemarks(&c.State)
	if c.TrackRecordHistory && !c.Restore {
		applyRecordHistory(&c.State, old, c.Actor, c.Time)
		applyBlockHistory(&c.State, old, c)
		applyCommonHistory(&c.State, old, c.Actor, c.Time)
	}
	if e := model.Normalize(&c.State); e != nil {
		return ReplicaEntry{}, e
	}
	c.State.Revision = old.Revision + 1
	c.State.DNSRevision = old.DNSRevision
	if model.DNSChanged(*old, c.State, c.CommonAction != "") {
		c.State.DNSRevision++
	}
	action := "state.replace"
	if c.RecordAction != "" {
		action = "record." + c.RecordAction
	}
	if c.PolicyAction != "" {
		action = "policy." + c.PolicyAction
	}
	if c.ViewAction != "" {
		action = "view." + c.ViewAction
	}
	if c.ZoneAction != "" {
		action = "zone." + c.ZoneAction
	}
	if c.Routing {
		action = "routing.update"
	}
	if c.BlockAction != "" {
		action = "block." + c.BlockAction
	}
	if c.CommonAction != "" {
		action = "common." + c.CommonAction
	}
	if c.RecoveryKind != "" {
		action = c.RecoveryKind + ".restore"
	}
	if c.Restore {
		action = "backup.restore"
	}
	ev := Event{DNSRevision: &c.State.DNSRevision, Executor: c.Executor, Origin: c.Origin, Related: c.Related, CommonTarget: c.CommonTarget, ID: c.ID, Actor: c.Actor, Time: c.Time, Revision: c.State.Revision, Action: action, Changes: model.Diff(*old, c.State), Result: "success"}
	if c.HighRisk {
		ev.Risk = "high"
	}
	ev.AffectedRecords = model.CommonImpact(*old, c.State)
	if c.BlockAction != "" {
		ev.AffectedRecords = c.BlockImpact
	}
	if c.CommonAction != "" && len(old.Records) == len(c.State.Records) {
		ev.AffectedRecords = 0
		for i, r := range old.Records {
			v := c.State.Records[i]
			if v.CommonRecordID != r.CommonRecordID || v.Value != r.Value {
				ev.AffectedRecords++
			}
		}
	}

	// 业务状态只序列化一次，复用原文计算摘要和恢复请求大小。旧版未配置引导 DNS 时，
	// 仅补算导出时展开默认值所产生的差额，保留原有业务与复制摘要。
	raw, err := json.Marshal(c.State)
	if err != nil {
		return ReplicaEntry{}, err
	}
	payloadSize := backupWireSize(c.State, len(raw))
	if payloadSize > (8<<20)-1024 {
		return ReplicaEntry{}, fmt.Errorf("变更后完整备份为 %.3f MB，超出 8 MB 恢复请求容量（含封装）。请先清理无用数据、精简记录内容或减小导入量", float64(payloadSize)/(1<<20))
	}
	event, err := json.Marshal(ev)
	if err != nil {
		return ReplicaEntry{}, err
	}
	entry := ReplicaEntry{State: c.State, Operation: Operation{RequestHash: c.RequestHash, ID: c.ID, Hash: fingerprint, Revision: c.State.Revision}, Event: event}
	entry.Before, entry.After = s.Digest(old), digest(raw)
	return entry, nil
}

// 用相同的编码器测量固定封装及结尾换行，避免与备份字段标签脱节。
var backupOverhead = func() int {
	var empty model.State
	encoded, _ := json.Marshal(empty)
	wrapped, _ := json.Marshal(model.Backup{Format: "hmengine-dns/1", State: empty, SHA256: model.Hash(empty)})
	return len(wrapped) + 1 - len(encoded)
}()

func backupWireSize(st model.State, rawSize int) int {
	size := rawSize + backupOverhead
	if st.BootstrapDNS == nil {
		base, _ := json.Marshal(model.State{})
		withBootstrap, _ := json.Marshal(model.State{BootstrapDNS: st.EffectiveBootstrap()})
		size += len(withBootstrap) - len(base)
	}
	return size
}
