// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"hmengine-dns/backend/internal/model"
)

func ptrOptions(s model.State, row *model.Record, out map[string]any) {
	choices := []model.Zone{}
	for _, z := range s.Zones {
		if !z.Disabled && zoneType(z) != "forward" {
			choices = append(choices, model.Zone{Name: z.Name, View: z.View})
		}
	}
	out["reverse_zones"] = choices
	if row == nil {
		return
	}
	for _, r := range s.Records {
		if r.ReverseOf == row.ID && r.Type == "PTR" {
			out["linked_ptr"] = r
			break
		}
	}
}

func sameBinding(a, b model.Record) bool {
	return model.Name(a.Name) == model.Name(b.Name) && a.Type == b.Type && a.Value == b.Value && a.View == b.View
}

// 只有由该正向记录创建的反向记录可联动。手工 PTR 和其他同 IP 记录保持独立。
func patchPTR(old model.State, next *model.State, q recordRequest, p *recordPreview, now int64) error {
	if q.PTRMode != "" && q.PTRMode != "sync" && q.PTRMode != "delete" && q.PTRMode != "detach" && q.PTRMode != "follow" {
		return errors.New("未知的 PTR 动作")
	}
	if q.PTRMode == "sync" && q.Action != "create" && q.Action != "edit" || q.PTRMode == "delete" && q.Action != "delete" || q.PTRNetwork != "" && q.PTRMode != "sync" {
		return errors.New("当前操作不能联动 PTR")
	}
	needed := q.PTRMode != ""
	if !needed {
		for _, r := range next.Records {
			if r.ReverseOf != "" {
				needed = true
				break
			}
		}
	}
	if !needed {
		return nil
	}
	zones := model.IndexZones(next.Zones)
	byID := map[string]model.Record{}
	for _, r := range old.Records {
		byID[r.ID] = r
	}
	positions := map[string]int{}
	for i, r := range next.Records {
		positions[r.ID] = i
	}
	selected := recordSelection(q.IDs)
	links := map[string]int{}
	removed := map[string]bool{}
	for i := range next.Records {
		ptr := &next.Records[i]
		prev, exists := byID[ptr.ID]
		if q.Action == "create" || q.Action == "edit" || q.Action == "restore" || q.Action == "import" {
			ptr.ReverseOf = prev.ReverseOf
		}
		if ptr.ReverseOf == "" {
			continue
		}
		if !exists || ptr.Type != "PTR" || !sameBinding(prev, *ptr) {
			p.Warnings = append(p.Warnings, "手动修改或恢复 PTR 后将作为独立记录保留。")
			ptr.ReverseOf = ""
			continue
		}
		if _, ok := positions[ptr.ReverseOf]; !ok {
			if q.Action == "delete" && selected[ptr.ReverseOf] {
				p.Linked = append(p.Linked, *ptr)
				if q.PTRMode == "delete" {
					removed[ptr.ID] = true
					next.RecycleBin = append(next.RecycleBin, model.DeletedRecord{Record: *ptr, DeletedBy: q.Actor, DeletedAt: now})
					continue
				}
				p.Warnings = append(p.Warnings, ptr.Name+" 将解除关联并保留为独立 PTR。")
			}
			ptr.ReverseOf = ""
			continue
		}
		if at, ok := links[ptr.ReverseOf]; ok && at != i {
			return errors.New("存在多条关联 PTR，请先检查反向记录")
		}
		links[ptr.ReverseOf] = i
		source := next.Records[positions[ptr.ReverseOf]]
		if q.PTRMode == "sync" && source.ID == q.Record.ID {
			continue
		}
		prior := byID[source.ID]
		if q.Action != "edit" && q.Action != "create" && (!sameBinding(source, prior) || source.Disabled != prior.Disabled || source.ExpiresAt != prior.ExpiresAt || source.TTL != prior.TTL) {
			p.Follow++
			if q.PTRMode == "follow" {
				name := reverseName(source)
				if name == "" || zones.Match(name, source.View) == nil || strings.Contains(source.Name, "*") {
					return fmt.Errorf("无法同步 %s，请先核对有效的反向区域和地址", source.Name)
				}
				ptr.Name, ptr.View, ptr.Value = name, source.View, model.Name(source.Name)
				ptr.Disabled, ptr.ExpiresAt, ptr.TTL = source.Disabled, source.ExpiresAt, source.TTL
				p.Warnings = append(p.Warnings, "同步 PTR · "+name+" → "+ptr.Value)
				continue
			}
			if sameBinding(source, prior) {
				p.Warnings = append(p.Warnings, ptr.Name+" 将保留原状态、有效期及 TTL。")
			}
		}
		if !sameBinding(source, prior) || q.PTRMode == "detach" && source.ID == q.Record.ID {
			p.Warnings = append(p.Warnings, ptr.Name+" 未同步，将保留原值并解除关联。")
			ptr.ReverseOf = ""
		}
	}
	if len(removed) > 0 {
		kept := next.Records[:0]
		for _, v := range next.Records {
			if !removed[v.ID] {
				kept = append(kept, v)
			}
		}
		next.Records = kept
	}
	if q.PTRMode != "sync" {
		return nil
	}
	at, ok := positions[q.Record.ID]
	if !ok {
		return errors.New("正向记录不存在")
	}
	source := next.Records[at]
	name := reverseName(source)
	if name == "" || strings.Contains(source.Name, "*") {
		return errors.New("仅支持具体域名的 A 和 AAAA 记录创建 PTR")
	}
	idx := model.IndexZones(next.Zones)
	zone := idx.Match(name, source.View)
	if q.PTRNetwork != "" {
		network, err := model.ReverseZone(q.PTRNetwork)
		if err != nil {
			return err
		}
		if zone != nil || !model.Under(name, network) {
			return errors.New("已有反向区域或地址不属于所选网段，请核对")
		}
		z := model.Zone{Name: network, View: source.View, CreatedBy: q.Actor, ID: "z-" + model.Hash([]string{q.ID, "reverse"})[:24]}
		next.Zones = append(next.Zones, z)
		p.NewZone = z.Name
		p.Warnings = append(p.Warnings, "同时创建反向区域 "+network+"，该区域内缺失名称将不再转发。")
		zone = &z
	}
	if zone == nil {
		return errors.New("缺少匹配视图的反向区域，请先创建或填写反向网段")
	}
	addr, _ := netip.ParseAddr(source.Value)
	index, linked := links[source.ID]
	ptr := model.Record{ID: "ptr-" + model.Hash([]string{q.ID, source.ID})[:24], ReverseOf: source.ID, Type: "PTR", Owner: source.Owner, Project: source.Project}
	if linked {
		ptr = next.Records[index]
	}
	ptr.Name, ptr.View, ptr.Value = name, source.View, model.Name(source.Name)
	ptr.TTL, ptr.Disabled, ptr.ExpiresAt = source.TTL, source.Disabled, source.ExpiresAt
	for _, v := range next.Records {
		if v.ID == ptr.ID || v.Type != "PTR" || v.Name != ptr.Name || v.View != ptr.View {
			continue
		}
		if model.Name(v.Value) == ptr.Value {
			return fmt.Errorf("%s 已有指向 %s 的 PTR，保留原记录，不自动覆盖", addr, ptr.Value)
		}
		if !v.Disabled {
			ptr.TTL = v.TTL
		}
		p.Warnings = append(p.Warnings, addr.String()+" 已有 PTR 指向 "+v.Value+"，本次将并存，不覆盖原记录。")
	}
	if linked {
		next.Records[index] = ptr
	} else {
		next.Records = append(next.Records, ptr)
	}
	p.Warnings = append(p.Warnings, "同步 PTR · "+ptr.Name+" → "+ptr.Value+" · 区域 "+zone.Name)
	return nil
}
