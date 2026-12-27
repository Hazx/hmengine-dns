// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"errors"
	"fmt"
	"strings"

	"github.com/miekg/dns"
	"golang.org/x/net/idna"
)

type Block struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	View      string `json:"view,omitempty"`
	Remark    string `json:"remark,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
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
		key := [2]string{b.View, name}
		if b.ID == "" || len(b.ID) > 128 || ids[b.ID] || !views[b.View] || len(b.Remark) > 4096 || b.CreatedAt < 0 || b.UpdatedAt < 0 {
			return fmt.Errorf("屏蔽规则 %s 的 ID、视图、备注或时间无效", name)
		}
		if keys[key] {
			return fmt.Errorf("同一视图已存在屏蔽规则 %s", name)
		}
		keys[key], ids[b.ID] = true, true
	}
	return nil
}
