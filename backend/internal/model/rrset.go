// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"net/url"
	"strings"
)

// RRSetOptions 属于同视图、同名称和同类型的整个地址记录集。零值为固定顺序、不探测。
type RRSetOptions struct {
	Order     string `json:"order,omitempty"`
	Check     string `json:"check,omitempty"`
	Port      int    `json:"port,omitempty"`
	Path      string `json:"path,omitempty"`
	Interval  int    `json:"interval,omitempty"`
	Timeout   int    `json:"timeout,omitempty"`
	Failures  int    `json:"failures,omitempty"`
	Successes int    `json:"successes,omitempty"`
	AllDown   string `json:"all_down,omitempty"`
}

func (o *RRSetOptions) Normalize() error {
	if o.Order == "fixed" {
		o.Order = ""
	}
	switch o.Order {
	case "", "rotate", "random", "source":
	default:
		return errors.New("记录集响应顺序无效")
	}
	if o.Check == "" || o.Check == "off" {
		*o = RRSetOptions{Order: o.Order}
		return nil
	}
	switch o.Check {
	case "tcp":
		o.Path = ""
	case "http", "https":
		if o.Path == "" {
			o.Path = "/"
		}
		p, e := url.ParseRequestURI(o.Path)
		if e != nil || p.IsAbs() || p.Host != "" || !strings.HasPrefix(o.Path, "/") || strings.HasPrefix(o.Path, "//") || strings.ContainsAny(o.Path, "?#\\\r\n") || len(o.Path) > 512 {
			return errors.New("健康检查只允许站内绝对路径，不含查询串")
		}
	default:
		return errors.New("不支持的健康检查类型")
	}
	if o.Interval == 0 {
		o.Interval = 30
	}
	if o.Timeout == 0 {
		o.Timeout = 2
	}
	if o.Failures == 0 {
		o.Failures = 3
	}
	if o.Successes == 0 {
		o.Successes = 2
	}
	if o.Port < 1 || o.Port > 65535 || o.Interval < 5 || o.Interval > 3600 || o.Timeout < 1 || o.Timeout > 10 || o.Timeout >= o.Interval || o.Failures < 1 || o.Failures > 10 || o.Successes < 1 || o.Successes > 10 {
		return errors.New("请检查端口、探测间隔、超时和连续次数")
	}
	if o.AllDown == "" {
		o.AllDown = "all"
	}
	if o.AllDown != "all" && o.AllDown != "servfail" {
		return errors.New("全部异常处理方式无效")
	}
	return nil
}
func (r Record) SetKey() string { return r.View + "/" + Name(r.Name) + "/" + strings.ToUpper(r.Type) }
func normalizeSets(rows []Record) error {
	sets := map[string]RRSetOptions{}
	for j := range rows {
		r := &rows[j]
		if err := r.RRSet.Normalize(); err != nil {
			return err
		}
		if r.RRSet == (RRSetOptions{}) {
			continue
		}
		if r.Type != "A" && r.Type != "AAAA" {
			return errors.New("仅 A 和 AAAA 可配置记录集策略")
		}
		if prior, ok := sets[r.SetKey()]; ok && prior != r.RRSet {
			return errors.New("同一地址记录集的响应顺序和检查配置必须一致")
		}
		sets[r.SetKey()] = r.RRSet
	}
	if len(sets) > 0 {
		for i, r := range rows {
			if r.Type == "A" || r.Type == "AAAA" {
				rows[i].RRSet = sets[r.SetKey()]
			}
		}
	}
	return nil
}
