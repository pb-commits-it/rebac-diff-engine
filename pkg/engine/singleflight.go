package engine

import (
	"context"
	"fmt"
	"sync"
)

type sfCall struct {
	done chan struct{}
	val  CheckResponse
	err  error
}

// singleflightGroup deduplicates concurrent top-level Check() calls for the same key.
// It is NEVER invoked inside recursive eval() calls, eliminating cycle deadlocks.
// Followers respect their own context cancellation and always observe a non-nil error if fn panics.
type singleflightGroup struct {
	mu    sync.Mutex
	calls map[checkKey]*sfCall
}

func (g *singleflightGroup) Do(ctx context.Context, key checkKey, fn func() (CheckResponse, error)) (CheckResponse, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[checkKey]*sfCall)
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		select {
		case <-c.done:
			return c.val, c.err
		case <-ctx.Done():
			return CheckResponse{}, ctx.Err()
		}
	}
	c := &sfCall{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			c.val = CheckResponse{}
			c.err = fmt.Errorf("internal check panic: %v", r)
		}
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		close(c.done)
	}()

	c.val, c.err = fn()
	return c.val, c.err
}
