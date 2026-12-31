// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

func osResources(out map[string]any) float64 {
	if raw, e := os.ReadFile("/proc/self/status"); e == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if v, e := strconv.ParseUint(fields[1], 10, 64); e == nil {
						out["rss_bytes"] = v * 1024
					}
				}
			}
		}
	}
	if files, e := os.ReadDir("/proc/self/fd"); e == nil {
		out["fd_count"] = max(0, len(files)-1)
	}
	var limit syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit) == nil {
		out["fd_limit"] = limit.Cur
	}
	// 仅报告当前 cgroup 的限制，避免把宿主机总量当作容器预算。
	if cg, e := os.ReadFile("/proc/self/cgroup"); e == nil && strings.TrimSpace(string(cg)) == "0::/" {
		if raw, e := os.ReadFile("/sys/fs/cgroup/memory.max"); e == nil {
			if n, e := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); e == nil {
				out["cgroup_memory_bytes"] = n
			}
		}
		if raw, e := os.ReadFile("/sys/fs/cgroup/cpu.max"); e == nil {
			parts := strings.Fields(string(raw))
			if len(parts) == 2 {
				a, _ := strconv.ParseFloat(parts[0], 64)
				b, _ := strconv.ParseFloat(parts[1], 64)
				if a > 0 && b > 0 {
					out["cgroup_cpu_cores"] = a / b
				}
			}
		}
	}
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return -1
	}
	return float64(r.Utime.Nano()+r.Stime.Nano()) / 1e9
}
