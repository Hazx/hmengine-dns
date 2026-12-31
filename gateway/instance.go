// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 持久身份与每次进程的 boot_id 分开。写入完成前不发布，绝不替换已有身份。
func (g *Gateway) bindInstance() error {
	path := g.Config.InstanceFile
	if path == "" {
		return errors.New("请指定网关 instance_id_file")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		var nonce [16]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			return err
		}
		// 独占创建，无需文件系统支持硬链接。中断产生的残缺文件须显式核实。
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e == nil {
			_, e = f.WriteString(hex.EncodeToString(nonce[:]) + "\n")
			if e = errors.Join(e, f.Sync(), f.Close()); e != nil {
				return e
			}
		} else if !os.IsExist(e) {
			return e
		}
	}
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 34 {
		return errors.New("网关实例文件必须是普通文件")
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, 36))
	if e != nil {
		return e
	}
	id := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if _, e = hex.DecodeString(id); e != nil || len(id) != 32 || id != strings.ToLower(id) {
		return errors.New("网关持久实例标识无效，禁止以新实例替代")
	}
	g.Links.SetInstance(id)
	return nil
}
