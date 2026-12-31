// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

type BlockHour struct {
	Hour   int64  `json:"hour"`
	Direct uint64 `json:"direct"`
	CNAME  uint64 `json:"cname"`
}
type BlockHost struct {
	Name string `json:"name"`
	Hits uint64 `json:"hits"`
}
type RuleHits struct {
	ID         string      `json:"id,omitempty"`
	Name       string      `json:"name,omitempty"`
	View       string      `json:"view,omitempty"`
	Generation uint64      `json:"generation,omitempty"`
	Action     string      `json:"action,omitempty"`
	Hits       uint64      `json:"hits"`
	Direct     uint64      `json:"direct"`
	CNAME      uint64      `json:"cname"`
	LastHit    int64       `json:"last_hit"`
	Hours      []BlockHour `json:"hours,omitempty"`
	Top        []BlockHost `json:"top,omitempty"`
}
type BlockGateway struct {
	Gateway     string     `json:"gateway"`
	Cluster     string     `json:"cluster_id"`
	Version     string     `json:"version"`
	Expected    string     `json:"expected_version"`
	Revision    uint64     `json:"revision"`
	Applied     int64      `json:"applied_at"`
	Checked     int64      `json:"checked_at"`
	Started     int64      `json:"started_at"`
	Pending     bool       `json:"pending"`
	Healthy     bool       `json:"healthy"`
	Error       string     `json:"error"`
	Partial     bool       `json:"partial"`
	TopEnabled  bool       `json:"top_enabled"`
	Rules       []RuleHits `json:"rules,omitempty"`
	Unavailable bool       `json:"unavailable,omitempty"`
}
