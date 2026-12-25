// Package flight shares one fetch among the callers that need its result at the same time.
package flight

import (
	"context"
	"fmt"
	"runtime/debug"
	"time"

	"golang.org/x/sync/singleflight"
)

// Group shares fetches by key. The zero value is ready to use.
type Group[T any] struct {
	fetches singleflight.Group
}

// Do returns what cached finds or, if it finds nothing, the result of one fetch for all
// callers of the same key. The fetch belongs to all of them and not to the caller that began
// it:
//
//   - It goes on when that caller leaves, for at most limit in all. A caller that leaves
//     stops waiting.
//   - It begins only if cached still finds nothing, because another fetch can have ended
//     since the caller looked.
//   - If it panics, each caller gets an error. The process goes on.
//
// The fetch stores its result where cached finds it.
func (g *Group[T]) Do(ctx context.Context, key string, limit time.Duration, cached func() (T, bool), fetch func(context.Context) (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	if value, ok := cached(); ok {
		return value, nil
	}
	done := g.fetches.DoChan(key, func() (value any, err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("the shared fetch panicked: %v\n%s", p, debug.Stack())
			}
		}()
		if value, ok := cached(); ok {
			return value, nil
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		defer cancel()
		return fetch(ctx)
	})
	select {
	case r := <-done:
		if r.Err != nil {
			return none, r.Err
		}
		value, _ := r.Val.(T)
		return value, nil
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// Forget makes the next caller of key begin a fetch of its own, even while one is running.
func (g *Group[T]) Forget(key string) { g.fetches.Forget(key) }
