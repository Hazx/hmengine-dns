// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"testing"
	"time"
)

func TestBoundedWaitingAndCancel(t *testing.T) {
	var a, b Flights
	b.ShareWaitLimit(&a)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	fn := func(ctx context.Context) (any, error) {
		started <- struct{}{}
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	done := make(chan error, 3)
	for _, f := range []*Flights{&a, &b} {
		go func() { _, err, _ := f.DoBounded(t.Context(), "a", 3*time.Second, 1, 1, fn); done <- err }()
		<-started
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _, err, _ := a.DoBounded(ctx, "a", time.Second, 1, 1, fn); done <- err }()
	until := time.Now().Add(time.Second)
	for a.waiting.Load() != 1 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	for _, f := range []*Flights{&a, &b} {
		if _, err, _ := f.DoBounded(t.Context(), "a", time.Second, 1, 1, fn); err != ErrBusy {
			t.Fatal("超过合并上限", err)
		}
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if a.waiting.Load() != 0 {
		t.Fatal("未释放等待名额")
	}
}
