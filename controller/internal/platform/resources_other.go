// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux

package platform

func osResources(out map[string]any) float64 { return -1 }
