package main

import (
	"fmt"
	"time"

	"tenaxfer/internal/engine"
)

// within: fn, but the window gets an answer after at most d. A disk, share or Windows call that does not
// answer (a sleeping drive, a dead network path) must never leave the window waiting forever – the call keeps
// running in the background and its late result is dropped. The first such hang per name goes to the log.
func within[T any](d time.Duration, what string, fn func() (T, error)) (T, error) {
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := fn()
		ch <- res{v, err}
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		engine.Log.Printf("%s: no answer within %v", what, d)
		var zero T
		return zero, fmt.Errorf("%s: %w", what, engine.Err("no answer – the disk or folder does not respond"))
	}
}
