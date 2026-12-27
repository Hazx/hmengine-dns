// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !windows

package main

import "os"

func publishBackup(src, dst string) error {
	return os.Link(src, dst)
}
