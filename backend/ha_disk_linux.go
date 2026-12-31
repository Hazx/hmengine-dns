// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "golang.org/x/sys/unix"

func haDiskCapacity(dir string) (uint64, uint64, error) {
	var st unix.Statfs_t
	err := unix.Statfs(dir, &st)
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), err
}
