// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"strconv"
	"strings"

	lua "github.com/yuin/gopher-lua"
)

// MaxLuaStringBytes bounds the string that one call of string.rep, string.gsub or
// table.concat returns.
const MaxLuaStringBytes = 4 << 20

// limitLuaStrings replaces the string functions that can run for any length of
// time, or return a string of any length, within one call. The VM checks a
// script's time limit only between its own instructions.
//
// It does not bound the memory of a script as a whole: one that keeps growing a
// table, or doubling a string with .., does so until the time limit.
func limitLuaStrings(L *lua.LState) {
	lib, ok := L.GetGlobal(lua.StringLibName).(*lua.LTable)
	if !ok {
		return
	}
	for name, fn := range map[string]lua.LGFunction{
		"rep":    luaStringRep,
		"find":   luaStringFind,
		"match":  luaStringMatch,
		"gmatch": luaStringGmatch,
		"gfind":  luaStringGmatch,
		"gsub":   luaStringGsub,
	} {
		lib.RawSetString(name, L.NewFunction(fn))
	}
	if lib, ok := L.GetGlobal(lua.TabLibName).(*lua.LTable); ok {
		if concat, ok := lib.RawGetString("concat").(*lua.LFunction); ok && concat.IsG {
			lib.RawSetString("concat", L.NewFunction(luaTableConcat(concat.GFunction)))
		}
	}
}

// luaTableConcat checks the size of what concat will return before calling it.
func luaTableConcat(concat lua.LGFunction) lua.LGFunction {
	return func(L *lua.LState) int {
		t, separator := L.CheckTable(1), L.OptString(2, "")
		first, last := max(L.OptInt(3, 1), 1), min(L.OptInt(4, t.Len()), t.Len())
		size := 0
		for i := first; i <= last; i++ {
			size += len(lua.LVAsString(t.RawGetInt(i)))
			if i < last {
				size += len(separator)
			}
			if size > MaxLuaStringBytes {
				L.RaiseError("resulting string too large")
			}
		}
		return concat(L)
	}
}

func luaStringRep(L *lua.LState) int {
	s, n := L.CheckString(1), L.CheckInt(2)
	if n <= 0 || s == "" {
		L.Push(lua.LString(""))
		return 1
	}
	if n > MaxLuaStringBytes/len(s) {
		L.RaiseError("resulting string too large")
	}
	L.Push(lua.LString(strings.Repeat(s, n)))
	return 1
}

// luaMatcherArgs returns a matcher for the string and pattern in arguments 1 and 2.
func luaMatcherArgs(L *lua.LState) *luaMatcher {
	src, pattern := L.CheckString(1), L.CheckString(2)
	m, err := newLuaMatcher(L.Context(), pattern, src)
	if err != nil {
		L.RaiseError("%s", err.Error())
	}
	return m
}

func luaFind(L *lua.LState, m *luaMatcher, from int) (start, end int, ok bool) {
	start, end, ok = m.find(from)
	if m.err != nil {
		L.RaiseError("%s", m.err.Error())
	}
	return start, end, ok
}

// luaStart converts the optional position in argument n to an index.
func luaStart(L *lua.LState, n, size int) int {
	at := L.OptInt(n, 1)
	if at < 0 {
		at += size
	} else if at > 0 {
		at--
	}
	return max(at, 0)
}

func (m *luaMatcher) value(c luaCapture) lua.LValue {
	if c.end == luaPositionEnd {
		return lua.LNumber(c.start + 1)
	}
	return lua.LString(m.src[c.start:c.end])
}

// pushCaptures pushes the captures of a match, or the whole match if the pattern
// has none.
func (m *luaMatcher) pushCaptures(L *lua.LState, start, end int) int {
	if len(m.caps) == 0 {
		L.Push(lua.LString(m.src[start:end]))
		return 1
	}
	for _, c := range m.caps {
		L.Push(m.value(c))
	}
	return len(m.caps)
}

func luaStringFind(L *lua.LState) int {
	src, pattern := L.CheckString(1), L.CheckString(2)
	from := luaStart(L, 3, len(src))
	switch {
	case pattern == "":
		L.Push(lua.LNumber(1))
		L.Push(lua.LNumber(0))
		return 2
	case L.ToBool(4):
		at := strings.Index(src[min(from, len(src)):], pattern)
		if at < 0 {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LNumber(from + at + 1))
		L.Push(lua.LNumber(from + at + len(pattern)))
		return 2
	}
	m := luaMatcherArgs(L)
	start, end, ok := luaFind(L, m, from)
	if !ok {
		L.Push(lua.LNil)
		return 1
	}
	L.Push(lua.LNumber(start + 1))
	L.Push(lua.LNumber(end))
	if len(m.caps) == 0 {
		return 2
	}
	return 2 + m.pushCaptures(L, start, end)
}

func luaStringMatch(L *lua.LState) int {
	m := luaMatcherArgs(L)
	start, end, ok := luaFind(L, m, luaStart(L, 3, len(m.src)))
	if !ok {
		L.Push(lua.LNil)
		return 1
	}
	return m.pushCaptures(L, start, end)
}

// next returns where to search after a match, which may be empty.
func (m *luaMatcher) next(start, end int) int {
	if m.head {
		return len(m.src) + 1
	}
	return max(start+1, end)
}

func luaStringGmatch(L *lua.LState) int {
	m := luaMatcherArgs(L)
	from := 0
	L.Push(L.NewFunction(func(L *lua.LState) int {
		m.ctx = L.Context()
		start, end, ok := luaFind(L, m, from)
		if !ok {
			from = len(m.src) + 1
			L.Push(lua.LNil)
			return 1
		}
		from = m.next(start, end)
		return m.pushCaptures(L, start, end)
	}))
	return 1
}

func luaStringGsub(L *lua.LState) int {
	m := luaMatcherArgs(L)
	L.CheckTypes(3, lua.LTString, lua.LTNumber, lua.LTTable, lua.LTFunction)
	replacement := L.Get(3)
	limit := L.OptInt(4, -1)

	var out strings.Builder
	write := func(s string) {
		if out.Len()+len(s) > MaxLuaStringBytes {
			L.RaiseError("resulting string too large")
		}
		out.WriteString(s)
	}
	count, from, copied := 0, 0, 0
	for count != limit {
		start, end, ok := luaFind(L, m, from)
		if !ok {
			break
		}
		count++
		from = m.next(start, end)
		var with lua.LValue
		switch r := replacement.(type) {
		case *lua.LTable:
			if len(m.caps) > 0 {
				with = L.GetTable(r, m.value(m.caps[0]))
			} else {
				with = L.GetTable(r, lua.LString(m.src[start:end]))
			}
		case *lua.LFunction:
			captures := append([]luaCapture(nil), m.caps...)
			L.Push(r)
			L.Call(m.pushCaptures(L, start, end), 1)
			with = L.Get(-1)
			L.Pop(1)
			copy(m.caps, captures)
		default:
			write(m.src[copied:start])
			m.expand(L, lua.LVAsString(r), start, end, write)
			copied = end
			continue
		}
		if lua.LVIsFalse(with) {
			continue
		}
		write(m.src[copied:start])
		write(lua.LVAsString(with))
		copied = end
	}
	if copied == 0 && out.Len() == 0 {
		L.Push(lua.LString(m.src))
	} else {
		write(m.src[copied:])
		L.Push(lua.LString(out.String()))
	}
	L.Push(lua.LNumber(count))
	return 2
}

// expand writes a gsub replacement string with its %0 to %9 filled in.
func (m *luaMatcher) expand(L *lua.LState, s string, start, end int, write func(string)) {
	for {
		at := strings.IndexByte(s, '%')
		if at < 0 || at == len(s)-1 {
			write(s)
			return
		}
		write(s[:at])
		b := s[at+1]
		switch n := int(b - '1'); {
		case b == '%':
			write("%")
		case b == '0', b == '1' && len(m.caps) == 0:
			write(m.src[start:end])
		case b < '1' || b > '9':
			write(s[at : at+2])
		case n >= len(m.caps):
			L.RaiseError("invalid capture index")
		case m.caps[n].end == luaPositionEnd:
			write(strconv.Itoa(m.caps[n].start + 1))
		default:
			write(m.src[m.caps[n].start:m.caps[n].end])
		}
		s = s[at+2:]
	}
}
