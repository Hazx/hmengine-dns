// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "golang.org/x/sys/windows"

func haDiskCapacity(dir string) (uint64, uint64, error) {
	var available, total, free uint64
	p, e := windows.UTF16PtrFromString(dir)
	if e != nil {
		return 0, 0, e
	}
	e = windows.GetDiskFreeSpaceEx(p, &available, &total, &free)
	return total, available, e
}
