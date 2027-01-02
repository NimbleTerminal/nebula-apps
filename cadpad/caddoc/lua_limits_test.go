// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

const registerBox = "\nsdf.register('box', sdf.box(1, 1, 1, 0))"

// evalWithin fails the test if script still runs long after its context ended.
func evalWithin(t *testing.T, script string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := EvaluateLua(ctx, script)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the script outlived its time limit")
		return nil
	}
}

func TestTimeLimitStopsALoop(t *testing.T) {
	for name, script := range map[string]string{
		"loop":      "while true do end",
		"coroutine": "coroutine.resume(coroutine.create(function() while true do end end))",
	} {
		t.Run(name, func(t *testing.T) {
			if name == "coroutine" && runtime.GOOS == "js" {
				t.Skip("a busy coroutine still holds the only thread: see yieldingContext")
			}
			if err := evalWithin(t, script); err == nil {
				t.Fatal("the script finished; want a time limit error")
			}
		})
	}
}

// Scripts come from a model. One pattern can take longer than the universe has
// left, and the time limit has to hold inside the call, not only between calls.
func TestTimeLimitHoldsInsidePatternFunctions(t *testing.T) {
	const slow = "local s, p = ('a'):rep(300), ('a*'):rep(30) .. 'b'\n"
	for name, call := range map[string]string{
		"find":   "string.find(s, p)",
		"match":  "s:match(p)",
		"gmatch": "for _ in s:gmatch(p) do end",
		"gfind":  "for _ in string.gfind(s, p) do end",
		"gsub":   "s:gsub(p, '')",
		"pcall":  "while true do pcall(string.find, s, p) end",
	} {
		t.Run(name, func(t *testing.T) {
			if err := evalWithin(t, slow+call+registerBox); err == nil {
				t.Fatal("the script finished; want a time limit error")
			}
		})
	}
}

func TestLuaReportsAnOpenCaptureReference(t *testing.T) {
	if err := evalWithin(t, "('00'):find('(%A(%1))')"+registerBox); err == nil || !strings.Contains(err.Error(), "invalid capture index") {
		t.Fatalf("err = %v, want an invalid capture index error", err)
	}
}

func TestStringFunctionsRefuseHugeResults(t *testing.T) {
	for name, script := range map[string]string{
		"rep":         "local s = ('x'):rep(256 * 1024 * 1024)",
		"rep of many": "local s = ('xy'):rep(2^40)",
		"gsub":        "local s = ('x'):rep(100000):gsub('x', ('y'):rep(100000))",
		"concat":      "local s, t = ('x'):rep(1024 * 1024), {} for i = 1, 64 do t[i] = s end s = table.concat(t)",
		"separator":   "local s, t = ('x'):rep(1024 * 1024), {} for i = 1, 64 do t[i] = '' end s = table.concat(t, s)",
	} {
		t.Run(name, func(t *testing.T) {
			err := evalWithin(t, script+registerBox)
			if err == nil || !strings.Contains(err.Error(), "string too large") {
				t.Fatalf("err = %v, want a string too large error", err)
			}
		})
	}
	if err := evalWithin(t, "assert(#('ab'):rep(1000) == 2000); assert(('ab'):rep(0) == ''); assert(('ab'):rep(-1) == ''); assert((''):rep(2^31-1) == '')"+
		" assert(table.concat({1, 'b', 3}, ', ') == '1, b, 3'); assert(table.concat({1, 2, 3}, '', 2, 3) == '23'); assert(table.concat({}) == '')"+
		" assert(not pcall(table.concat, {1, {}, 3}))"+registerBox); err != nil {
		t.Fatal(err)
	}
}
