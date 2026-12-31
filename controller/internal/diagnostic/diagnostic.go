// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

// Package diagnostic 定义签名诊断请求与结果。各组件独立交付。
package diagnostic

import (
	"errors"
	"net/netip"
	"time"

	"github.com/miekg/dns"
)

type Request struct {
	Mode  string     `json:"mode"`
	Items []Question `json:"items"`
}
type Question struct {
	Wire   []byte  `json:"wire"`
	Source string  `json:"source,omitempty"`
	View   *string `json:"view,omitempty"`
}

func (q Question) Decode(remote netip.Addr) (*dns.Msg, netip.Addr, error) {
	m := new(dns.Msg)
	if len(q.Wire) > 1024 || m.Unpack(q.Wire) != nil || m.Response || m.Opcode != dns.OpcodeQuery || len(m.Question) != 1 || m.Question[0].Qclass != dns.ClassINET || len(m.Answer)+len(m.Ns) > 0 || len(m.Extra) > 1 || len(m.Extra) == 1 && (m.IsEdns0() == nil || len(m.IsEdns0().Option) != 0) {
		return nil, remote, errors.New("诊断查询报文无效")
	}
	if q.Source != "" {
		remote, _ = netip.ParseAddr(q.Source)
	}
	if !remote.IsValid() || remote.Zone() != "" {
		return nil, remote, errors.New("请输入有效的来源 IP")
	}
	return m, remote.Unmap(), nil
}

type Link struct {
	Page  string `json:"page"`
	ID    string `json:"id,omitempty"`
	Label string `json:"label"`
}
type Result struct {
	Source        string   `json:"source,omitempty"`
	View          string   `json:"view"`
	Origin        string   `json:"origin,omitempty"`
	Steps         []string `json:"steps,omitempty"`
	Links         []Link   `json:"links,omitempty"`
	Wire          []byte   `json:"wire,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	Group         string   `json:"group,omitempty"`
	Duration      int64    `json:"duration_us"`
	Version       string   `json:"version,omitempty"`
	Revision      uint64   `json:"revision,omitempty"`
	PolicyVersion string   `json:"policy_version,omitempty"`
	BlockVersion  string   `json:"block_version,omitempty"`
	Block         any      `json:"block,omitempty"`
	Attempts      any      `json:"attempts,omitempty"`
	LocalAnswers  int      `json:"local_answers,omitempty"`
	Gateway       any      `json:"gateway,omitempty"`
}

func (r *Result) Link(page, id, label string) {
	if r == nil || len(r.Links) >= 64 {
		return
	}
	l := Link{page, id, label}
	for _, x := range r.Links {
		if x == l {
			return
		}
	}
	r.Links = append(r.Links, l)
}
func (r *Result) Finish(m *dns.Msg, start time.Time) {
	if m != nil {
		raw, err := m.Pack()
		if err != nil || len(raw) > 65535 {
			r.Reason = "响应报文超出范围或编码失败"
		} else {
			r.Wire = raw
		}
	}
	r.Duration = time.Since(start).Microseconds()
}
