//go:build !linux && !windows

package main

import "os"

func publishBackup(src, dst string) error {
	return os.Link(src, dst)
}
