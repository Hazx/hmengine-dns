// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

// CacheChange 只发布可证明的连续变化。缺少链路时整代失效。
type CacheChange struct {
	Policies bool     `json:"policies,omitempty"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Names    []string `json:"names,omitempty"`
	Zones    []string `json:"zones,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	Views    bool     `json:"views,omitempty"`
}
