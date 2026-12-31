// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"context"
	"sync"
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
	mu    sync.Mutex
	calls map[string]*flight
}

func (g *Flights) Do(ctx context.Context, key string, limit time.Duration, fn func(context.Context) (any, error)) (any, error, bool) {
	if ctx.Err() != nil {
		return nil, ctx.Err(), false
	}
	g.mu.Lock()
	if g.calls == nil {
		g.calls = map[string]*flight{}
	}
	f := g.calls[key]
	joined := f != nil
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
