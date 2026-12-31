// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !windows

package main

import "errors"

func haDiskCapacity(dir string) (uint64, uint64, error) {
	return 0, 0, errors.New("此系统无法查询磁盘容量")
}
