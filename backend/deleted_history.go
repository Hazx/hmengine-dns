// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

func liveIDs(s model.State, kind string) map[string]bool {
	ids := map[string]bool{}
	switch kind {
	case "zone":
		for _, v := range s.Zones {
			ids[model.ZoneKey(v)] = true
		}
	case "view":
		for _, v := range s.Views {
			ids[model.ViewKey(v)] = true
		}
	case "source_rule":
		for _, v := range s.Sources() {
			ids[v.ID] = true
		}
	case "policy":
		for _, v := range model.AccessIDs(s.Policies) {
			ids[v.ID] = true
		}
	case "forward", "group":
		cfg := routingPart(s)
		cfg.RoutingIDs()
		if kind == "forward" {
			for _, v := range cfg.Forwards {
				ids[v.ID] = true
			}
		} else {
			for _, v := range cfg.Groups {
				ids[v.ID] = true
			}
		}
	}
	return ids
}

func (b *Backend) deletedList(w http.ResponseWriter, r *http.Request, s model.State, kind string, page int, present bool) {
	rows, err := b.Store.Deletions(r.Context(), kind, liveIDs(s, kind), present, page)
	if err != nil {
		platform.Error(w, 400, err)
		return
	}
	libraryResponse(w, map[string]any{"revision": s.Revision, "items": rows[:min(25, len(rows))], "more": len(rows) > 25})
}

func deletedConfig[T any](b *Backend, ctx context.Context, s model.State, kind, event, id string) (T, error) {
	var v T
	if id == "" || event == "" || liveIDs(s, kind)[id] {
		return v, errors.New("对象已存在或删除依据无效，请刷新后在变更历史中比较当前配置")
	}
	raw, err := b.Store.DeletedValue(ctx, kind, event, id)
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	return v, err
}

// 从后端保留的删除原文构造配置，拒绝把恢复与客户端提交的其他修改合并。
func (b *Backend) deletedRouting(ctx context.Context, old model.State, q *routingRequest) error {
	if q.Config != nil || q.Kind != "group" && q.Kind != "forward" {
		return errors.New("请单独恢复已删除的上游组或条件转发")
	}
	cur := routingPart(old)
	cur.RoutingIDs()
	cfg := &routingConfig{Groups: slices.Clone(cur.Groups), Forwards: append([]model.Forward{}, cur.Forwards...), Bootstrap: cur.BootstrapDNS}
	if q.Kind == "group" {
		g, err := deletedConfig[model.Group](b, ctx, old, q.Kind, q.Event, q.Target)
		if err != nil {
			return err
		}
		if g.Name == "default" || slices.ContainsFunc(cur.Groups, func(x model.Group) bool { return x.Name == g.Name }) {
			return errors.New("默认组或同名上游组不能恢复，请先核对当前配置")
		}
		cfg.Groups = append(cfg.Groups, g)
	} else {
		f, err := deletedConfig[model.Forward](b, ctx, old, q.Kind, q.Event, q.Target)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(cur.Forwards, func(x model.Forward) bool { return x.View == f.View && x.Suffix == f.Suffix }) {
			return errors.New("已有相同后缀和视图的条件转发，请先核对现有规则")
		}
		if !slices.ContainsFunc(cur.Groups, func(x model.Group) bool { return x.Name == f.Group && (f.Disabled || !x.Disabled) }) {
			return errors.New("请先恢复或启用原上游组 " + f.Group)
		}
		if f.View != "" && old.ViewID(f.View) == "" {
			return errors.New("原视图已不存在，请先恢复视图")
		}
		cfg.Forwards = append(cfg.Forwards, f)
	}
	q.Config = cfg
	return nil
}

func policyHistoryKind(kind string) string {
	switch kind {
	case "source":
		return "source_rule"
	case "domain":
		return "policy"
	}
	return ""
}
