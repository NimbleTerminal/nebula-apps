// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"context"
	"runtime"
)

// yieldingContext is the context for a script in js/wasm. There, Go has one
// thread and can't interrupt a busy goroutine, so the timer behind a script's
// time limit never fires while the script runs, and the browser tab freezes.
// The Lua VM calls Done before every instruction, which is a place to yield.
//
// A coroutine has a context derived from this one, and doesn't yield.
type yieldingContext struct {
	context.Context
	calls *int
}

func scriptContext(ctx context.Context) context.Context {
	if runtime.GOOS != "js" {
		return ctx
	}
	return yieldingContext{ctx, new(int)}
}

func (c yieldingContext) Done() <-chan struct{} {
	if *c.calls++; *c.calls%(1<<12) == 0 {
		runtime.Gosched()
	}
	return c.Context.Done()
}

// Err always yields, because its callers check it only now and then.
func (c yieldingContext) Err() error {
	runtime.Gosched()
	return c.Context.Err()
}
