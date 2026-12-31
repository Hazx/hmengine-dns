// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"encoding/binary"
	"encoding/json"
	"errors"

	"github.com/miekg/dns"
)

// 版本 2 的签名正文为元数据长度（网络字节序）、元数据、原始 DNS 报文。
// 旧版仍可独立使用 application/dns-message，不把动态 JSON 塞进新协议头。
const (
	ResolveMedia     = "application/vnd.hmengine.dns.resolve-v2"
	ResolveMetaLimit = 64 << 10
	ResolveMaxBytes  = 4 + ResolveMetaLimit + dns.MaxMsgSize
)

type ResolveMeta struct {
	Schema    int           `json:"schema"`
	Backend   string        `json:"name"`
	Instance  string        `json:"instance_id"`
	Cluster   string        `json:"cluster_id"`
	Version   string        `json:"version"`
	Published uint64        `json:"published_revision"`
	View      string        `json:"view,omitempty"`
	Receipt   AccessReceipt `json:"access"`
	Rule      *BlockRule    `json:"rule,omitempty"`
}

func (m ResolveMeta) valid() bool {
	return m.Schema == 2 && m.Instance != "" && m.Backend != "" && m.Cluster != "" && m.Version != "" && m.Receipt.CacheStamp != "" && m.Receipt.Version != ""
}
func (m ResolveMeta) Pack(wire []byte) ([]byte, error) {
	if !m.valid() || len(wire) < 12 || len(wire) > dns.MaxMsgSize {
		return nil, errors.New("解析元数据或 DNS 报文无效")
	}
	head, err := json.Marshal(m)
	if err != nil || len(head) > ResolveMetaLimit {
		return nil, errors.New("解析元数据编码失败或过大")
	}
	body := make([]byte, 4, 4+len(head)+len(wire))
	binary.BigEndian.PutUint32(body, uint32(len(head)))
	body = append(body, head...)
	return append(body, wire...), nil
}
func UnpackResolve(body []byte) (ResolveMeta, []byte, error) {
	var m ResolveMeta
	if len(body) < 4+12 || len(body) > ResolveMaxBytes {
		return m, nil, errors.New("解析应答长度无效")
	}
	size := binary.BigEndian.Uint32(body)
	if size > ResolveMetaLimit || int(size) > len(body)-4-12 || len(body)-4-int(size) > dns.MaxMsgSize {
		return m, nil, errors.New("解析元数据长度无效")
	}
	if json.Unmarshal(body[4:4+size], &m) != nil || !m.valid() {
		return m, nil, errors.New("解析元数据无效")
	}
	m.Receipt.PublishedRevision = m.Published
	return m, body[4+size:], nil
}
