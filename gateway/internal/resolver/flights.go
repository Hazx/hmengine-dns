// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

type flight struct {
	wait   int
	done   chan struct{}
	cancel context.CancelFunc
	value  any
	err    error
}
type Flights struct {
	mu      sync.Mutex
	calls   map[string]*flight
	waiting atomic.Int64
	shared  *atomic.Int64
}

// ShareWaitLimit 只在初始化时调用。两层合并共用总等待预算。
func (g *Flights) ShareWaitLimit(other *Flights) { g.shared = &other.waiting }

func (g *Flights) Do(ctx context.Context, key string, limit time.Duration, fn func(context.Context) (any, error)) (any, error, bool) {
	return g.DoBounded(ctx, key, limit, 0, 0, fn)
}

var ErrBusy = errors.New("合并等待者达到上限")

func (g *Flights) DoBounded(ctx context.Context, key string, limit time.Duration, perKey, total int, fn func(context.Context) (any, error)) (any, error, bool) {
	if ctx.Err() != nil {
		return nil, ctx.Err(), false
	}
	g.mu.Lock()
	if g.calls == nil {
		g.calls = map[string]*flight{}
	}
	f := g.calls[key]
	joined := f != nil
	if joined {
		waiting := g.shared
		if waiting == nil {
			waiting = &g.waiting
		}
		count := waiting.Add(1)
		defer waiting.Add(-1)
		if perKey > 0 && f.wait-1 >= perKey || total > 0 && count > int64(total) {
			g.mu.Unlock()
			return nil, ErrBusy, false
		}
	}
	if !joined {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		f = &flight{done: make(chan struct{}), cancel: cancel}
		g.calls[key] = f
		go func() {
			defer cancel()
			f.value, f.err = fn(work)
			g.mu.Lock()
			if g.calls[key] == f {
				delete(g.calls, key)
			}
			close(f.done)
			g.mu.Unlock()
		}()
	}
	f.wait++
	g.mu.Unlock()
	select {
	case <-ctx.Done():
		g.mu.Lock()
		f.wait--
		if f.wait == 0 && g.calls[key] == f {
			delete(g.calls, key)
			f.cancel()
		}
		g.mu.Unlock()
		return nil, ctx.Err(), joined
	case <-f.done:
		return f.value, f.err, joined
	}
}
