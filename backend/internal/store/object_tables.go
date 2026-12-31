// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"hmengine-dns/backend/internal/model"
)

// 只拆分本节点的物理存储。复制、配置摘要、备份仍使用有序的完整 State。
type objectTable struct {
	name  string
	strip func(*model.State)
	save  func(*sql.Tx, *model.State, *model.State) error
	read  func(*sql.Tx, *model.State) error
}

var objectTables = []objectTable{
	simpleTable("domain_blocks", func(s *model.State) *[]model.Block { return &s.Blocks }, func(v model.Block) string { return v.ID }),
	simpleTable("common_records", func(s *model.State) *[]model.CommonRecord { return &s.CommonRecords }, func(v model.CommonRecord) string { return v.ID }),
	simpleTable("dns_records", func(s *model.State) *[]model.Record { return &s.Records }, func(v model.Record) string { return v.ID }),
	simpleTable("record_recycle", func(s *model.State) *[]model.DeletedRecord { return &s.RecycleBin }, func(v model.DeletedRecord) string { return v.Record.ID }),
	simpleTable("common_recycle", func(s *model.State) *[]model.DeletedCommonRecord { return &s.CommonRecycleBin }, func(v model.DeletedCommonRecord) string { return v.Record.ID }),
	simpleTable("block_recycle", func(s *model.State) *[]model.DeletedBlock { return &s.BlockRecycleBin }, func(v model.DeletedBlock) string { return v.Rule.ID }),
	simpleTable("block_sources", func(s *model.State) *[]model.BlockOption { return &s.BlockSources }, func(v model.BlockOption) string { return v.Name }),
	simpleTable("block_categories", func(s *model.State) *[]model.BlockOption { return &s.BlockCategories }, func(v model.BlockOption) string { return v.Name }),
	table("block_batches", func(s *model.State) *[]model.BlockBatch { return &s.BlockBatches }, func(v model.BlockBatch) string { return v.ID }, equalObjects),
	table("dns_zones", func(s *model.State) *[]model.Zone { return &s.Zones }, func(v model.Zone) string { return v.ID }, equalObjects),
	table("dns_views", func(s *model.State) *[]model.View { return &s.Views }, func(v model.View) string { return v.ID }, equalObjects),
	table("upstream_groups", func(s *model.State) *[]model.Group { return &s.Groups }, func(v model.Group) string { return v.ID }, equalObjects),
	simpleTable("forward_rules", func(s *model.State) *[]model.Forward { return &s.Forwards }, func(v model.Forward) string { return v.ID }),
	table("source_rules", func(s *model.State) *[]model.Policy { return &s.SourceRules }, func(v model.Policy) string { return v.ID }, equalObjects),
	table("domain_policies", func(s *model.State) *[]model.Policy { return &s.Policies }, func(v model.Policy) string { return v.ID }, equalObjects),
}

func equalObjects[T any](a, b T) bool { return reflect.DeepEqual(a, b) }

func simpleTable[T comparable](name string, field func(*model.State) *[]T, id func(T) string) objectTable {
	return table(name, field, id, func(a, b T) bool { return a == b })
}

func table[T any](name string, field func(*model.State) *[]T, id func(T) string, equal func(T, T) bool) objectTable {
	// 旧式转发、策略等允许省略 ID 甚至同键多条，保留其匹配次序，不反写生成的 ID。
	key := func(v T, i int) string {
		if k := id(v); k != "" {
			return k
		}
		return "\x00legacy:" + strconv.Itoa(i) + ":" + model.Hash(v)
	}
	return objectTable{name: name, strip: func(st *model.State) {
		list := field(st)
		// 保持摘要中的 null 与 [] 语义。
		*list = (*list)[:0:0]
	}, save: func(tx *sql.Tx, st, prev *model.State) error {
		return persistRows(tx, name, *field(st), *field(prev), key, equal)
	}, read: func(tx *sql.Tx, st *model.State) error {
		list := field(st)
		if len(*list) != 0 {
			return fmt.Errorf("%w: %s 同时出现于主状态和对象表", ErrStorageMismatch, name)
		}
		rows, err := tx.Query("SELECT id,data FROM " + name + " ORDER BY position")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var raw []byte
			var v T
			if err = rows.Scan(&k, &raw); err != nil {
				return err
			}
			if err = json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("%w: %s 对象格式无效", ErrStorageMismatch, name)
			}
			if k != key(v, len(*list)) {
				return fmt.Errorf("%w: %s 行标识与对象不一致", ErrStorageMismatch, name)
			}
			*list = append(*list, v)
		}
		return rows.Err()
	}}
}

var ErrStorageMismatch = errors.New("业务持久化内容与已确认状态不一致")

func requireRow(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w，预期影响 1 行，实际 %d 行", ErrStorageMismatch, n)
	}
	return nil
}

func persistState(tx *sql.Tx, st model.State, previous *model.State) error {
	return persistVersion(tx, st, previous, model.Hash(*previous), model.Hash(st))
}

func persistVersion(tx *sql.Tx, st model.State, previous *model.State, before, after string) error {
	if err := requireRow(tx.Exec("UPDATE business_head SET digest='' WHERE id=1 AND revision=? AND dns_revision=? AND digest=?", previous.Revision, previous.DNSRevision, before)); err != nil {
		return err
	}
	meta := st
	for _, t := range objectTables {
		if err := t.save(tx, &st, previous); err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		t.strip(&meta)
	}
	// 新表结构不能被旧程序误识别成缺少域名的旧版全量状态。
	raw, err := json.Marshal([1]model.State{meta})
	if err != nil {
		return err
	}
	if err = requireRow(tx.Exec("UPDATE state SET data=? WHERE id=1", raw)); err != nil {
		return err
	}
	return requireRow(tx.Exec("UPDATE business_head SET revision=?,dns_revision=?,digest=? WHERE id=1 AND digest=''", st.Revision, st.DNSRevision, after))
}

// 已有行的 position 无需连续。修改只更新对应行，删除留下空位；
// 追加由 SQLite 分配行号。显式重排或整库替换时才重新追加顺序变化的后缀。
func persistRows[T any](tx *sql.Tx, name string, next, prior []T, key func(T, int) string, equal func(T, T) bool) error {
	if slices.EqualFunc(next, prior, equal) {
		return nil
	}
	remaining := make(map[string]int, len(prior))
	for i, v := range prior {
		remaining[key(v, i)] = i
	}
	pos, last := 0, -1
	for pos < len(next) {
		k := key(next[pos], pos)
		i, ok := remaining[k]
		if !ok || i <= last {
			break
		}
		if !equal(prior[i], next[pos]) {
			raw, err := json.Marshal(next[pos])
			if err != nil {
				return err
			}
			if err = requireRow(tx.Exec("UPDATE "+name+" SET data=? WHERE id=?", raw, k)); err != nil {
				return err
			}
		}
		delete(remaining, k)
		last = i
		pos++
	}
	if len(remaining) > 0 {
		remove, err := tx.Prepare("DELETE FROM " + name + " WHERE id=?")
		if err != nil {
			return err
		}
		defer remove.Close()
		for k := range remaining {
			if err = requireRow(remove.Exec(k)); err != nil {
				return err
			}
		}
	}
	if pos == len(next) {
		return nil
	}
	insert, err := tx.Prepare("INSERT INTO " + name + "(id,data) VALUES(?,?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	for i := pos; i < len(next); i++ {
		raw, err := json.Marshal(next[i])
		if err != nil {
			return err
		}
		if err = requireRow(insert.Exec(key(next[i], i), raw)); err != nil {
			return err
		}
	}
	return nil
}

func readState(tx *sql.Tx) (*model.State, error) {
	var raw []byte
	var revision, dns uint64
	var digest string
	if err := tx.QueryRow("SELECT state.data,h.revision,h.dns_revision,h.digest FROM state JOIN business_head h ON state.id=h.id WHERE h.id=1").Scan(&raw, &revision, &dns, &digest); err != nil {
		return nil, err
	}
	var meta []model.State
	if json.Unmarshal(raw, &meta) != nil || len(meta) != 1 || meta[0].Revision != revision || meta[0].DNSRevision != dns || digest == "" {
		return nil, ErrStorageMismatch
	}
	st := &meta[0]
	for _, t := range objectTables {
		if err := t.read(tx, st); err != nil {
			return nil, err
		}
	}
	if model.Hash(*st) != digest {
		return nil, ErrStorageMismatch
	}
	if err := model.Normalize(st); err != nil {
		return nil, err
	}
	if model.Hash(*st) != digest {
		return nil, ErrStorageMismatch
	}
	return st, nil
}
