// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package model

import (
	"fmt"
	"time"
)

// Timeouts 返回两级上游的首选阶段、首选单次和备用单次超时。
func (g Group) Timeouts() (time.Duration, time.Duration, time.Duration, error) {
	values := []struct {
		name, raw string
		fallback  time.Duration
	}{
		{"primary_timeout", g.PrimaryTimeout, 2 * time.Second},
		{"server_timeout", g.ServerTimeout, time.Second},
		{"fallback_server_timeout", g.FallbackServerTimeout, 300 * time.Millisecond},
	}
	result := make([]time.Duration, len(values))
	for index, value := range values {
		result[index] = value.fallback
		if value.raw == "" {
			continue
		}
		duration, err := time.ParseDuration(value.raw)
		if err != nil || duration <= 0 {
			return 0, 0, 0, fmt.Errorf("%s 必须为正时间字符串，例如 1s 或 300ms", value.name)
		}
		result[index] = duration
	}
	return result[0], result[1], result[2], nil
}
