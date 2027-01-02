// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	lua "github.com/yuin/gopher-lua"
)

// describeCalls runs every pattern function on s and p and describes what each
// returned, or that it failed.
const describeCalls = `
local function describe(...)
	local out = {select('#', ...)}
	for i = 1, select('#', ...) do
		local v = select(i, ...)
		out[#out + 1] = type(v) .. ':' .. tostring(v)
	end
	return table.concat(out, ',')
end
local function result(name, ok, ...)
	if not ok then
		return name .. (tostring((...)):find('out of range', 1, true) and ' crashed' or ' failed')
	end
	-- Lua's match returns nil when nothing matches. gopher-lua's returns nothing.
	if select('#', ...) == 0 then return name .. ' ' .. describe(nil) end
	return name .. ' ' .. describe(...)
end
local function call(name, f, ...) return result(name, pcall(f, ...)) end
local function each(s, p)
	local out = {}
	for a, b in s:gmatch(p) do
		out[#out + 1] = describe(a, b)
		if #out > 50 then break end
	end
	return table.concat(out, ';')
end
return {
	call('find', string.find, s, p),
	call('find from 3', string.find, s, p, 3),
	call('find from -2', string.find, s, p, -2),
	call('find plain', string.find, s, p, 1, true),
	call('match', string.match, s, p),
	call('match from 2', string.match, s, p, 2),
	call('gmatch', each, s, p),
	call('gsub text', string.gsub, s, p, '<%0|%1%%>'),
	call('gsub second', string.gsub, s, p, '%2'),
	call('gsub twice', string.gsub, s, p, '-', 2),
	call('gsub table', string.gsub, s, p, {a = 'A', b = false, ab = 7}),
	call('gsub function', string.gsub, s, p, function(x, y) if x ~= 'b' then return describe(x, y) end end),
}
`

func luaStringStates(t testing.TB) (stock, limited *lua.LState) {
	stock = lua.NewState()
	limited = lua.NewState()
	t.Cleanup(stock.Close)
	t.Cleanup(limited.Close)
	limitLuaStrings(limited)
	return stock, limited
}

func describePattern(t testing.TB, L *lua.LState, s, p string) (results []string) {
	t.Helper()
	L.SetGlobal("s", lua.LString(s))
	L.SetGlobal("p", lua.LString(p))
	if err := L.DoString(describeCalls); err != nil {
		t.Fatalf("s = %q, p = %q: %v", s, p, err)
	}
	defer L.Pop(1)
	L.CheckTable(-1).ForEach(func(_, v lua.LValue) { results = append(results, v.String()) })
	return results
}

// refersToOpenCapture reports whether p has a %n within capture n. That is an
// error in Lua. gopher-lua reads whatever the capture held before.
func refersToOpenCapture(p string) bool {
	pattern, err := compileLuaPattern(p)
	if err != nil {
		return false
	}
	open := map[int]bool{}
	for _, item := range pattern.items {
		switch item.kind {
		case luaItemOpen:
			open[item.n] = true
		case luaItemClose:
			delete(open, item.n)
		case luaItemBack:
			if open[item.n] {
				return true
			}
		}
	}
	return false
}

func comparePattern(t testing.TB, stock, limited *lua.LState, s, p string) {
	t.Helper()
	if refersToOpenCapture(p) {
		return
	}
	want, got := describePattern(t, stock, s, p), describePattern(t, limited, s, p)
	if len(got) != len(want) {
		t.Fatalf("s = %q, p = %q: %d results, want %d", s, p, len(got), len(want))
	}
	for i := range want {
		// gopher-lua slices out of range for a %1 that refers to a () at the end.
		if got[i] != want[i] && !strings.HasSuffix(want[i], " crashed") {
			t.Errorf("s = %q, p = %q\n got %s\nwant %s", s, p, got[i], want[i])
		}
	}
}

// The replacements have to match what gopher-lua's own functions match.
func TestStringFunctionsAgreeWithGopherLua(t *testing.T) {
	stock, limited := luaStringStates(t)
	for _, tc := range [][2]string{
		{"hello world", "o w"}, {"hello world", "(%w+) (%w+)"}, {"key = value", "^(%w+)%s*=%s*(%w+)$"},
		{"", ""}, {"abc", ""}, {"abc", "()"}, {"abc", "()b()"}, {"f(a(b)c)d", "%b()"}, {"aa bb", "(%a)%1"},
		{"a-b]c^", "[]^-]"}, {"x1y22", "[%a_][%d]*"}, {"aXb", "%u"}, {"a.b", "%."}, {"a+b", "a+b"}, {"a+b", "a%+b"},
		{"aaa", "a-"}, {"aaa", "a-$"}, {"aaa", "^a"}, {"a$b", "$b"}, {"a$", "%$$"}, {"tab\tnew\n", "%c"}, {"\x00\xff", "%z"},
		{"abc", "("}, {"abc", ")"}, {"abc", "["}, {"abc", "[a"}, {"abc", "%"}, {"abc", "[%"}, {"abc", "%1"}, {"abc", "(a)%2"},
		{"abc", "(a%1)"}, {"abc", "%b"}, {"abc", "%ba"}, {"abc", "*a"}, {"abc", "a**"}, {"abc", "^^a"}, {"abab", "(a)(b)%1%2"},
		{"abc", "[a-]"}, {"abc", "[^a]"}, {"abc", "[^]a]"}, {"abc", "[%w-c]"}, {"abc", "[c-a]"}, {"a b", "%S+"}, {"\x80\x90é", "%a"},
	} {
		comparePattern(t, stock, limited, tc[0], tc[1])
	}

	deadline := time.Now().Add(2 * time.Second)
	rng := rand.New(rand.NewPCG(1, 2))
	subject := []string{"a", "b", "ab", "1", " ", "(", ")", "-", "%", "$", "A", "\x00", "\xe9"}
	pattern := []string{"a", "b", ".", "%a", "%d", "%s", "%W", "%1", "%2", "%b()", "%bab", "(", ")", "()", "[ab]", "[^a]", "[a-b]", "[%d-]", "*", "+", "-", "?", "^", "$", "%", "[", "]", "%%", "%z", "A"}
	pick := func(parts []string, most int) string {
		var b strings.Builder
		for range rng.IntN(most + 1) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		return b.String()
	}
	n := 0
	for ; time.Now().Before(deadline) && !t.Failed(); n++ {
		comparePattern(t, stock, limited, pick(subject, 8), pick(pattern, 7))
	}
	t.Logf("compared %d random patterns", n)
}

func FuzzStringFunctionsAgreeWithGopherLua(f *testing.F) {
	f.Add("hello world", "(%w+) (%w+)")
	f.Add("f(a(b)c)d", "%b()")
	f.Add("a-b]c^", "[]^-]")
	f.Fuzz(func(t *testing.T, s, p string) {
		// gopher-lua's matcher cannot be stopped, so keep its work small.
		if len(s) > 12 || len(p) > 12 {
			return
		}
		stock, limited := luaStringStates(t)
		comparePattern(t, stock, limited, s, p)
	})
}
