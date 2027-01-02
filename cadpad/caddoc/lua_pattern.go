// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"context"
	"errors"
	"strings"
)

// maxLuaPatternItems bounds the depth of the matcher's recursion.
const maxLuaPatternItems = 10_000

// luaPattern is a compiled Lua pattern. It accepts what gopher-lua's pm package
// accepts and matches the same text. pm cannot be stopped, and a pattern such as
// ("a*"):rep(30).."b" keeps it busy for longer than anybody will wait, so this
// matcher checks its context as it goes.
type luaPattern struct {
	items    []luaPatternItem
	captures int
	head     bool // ^: match only where the search starts.
	tail     bool // $: match only up to the end.
}

type luaPatternItem struct {
	kind   luaItemKind
	class  luaClass // luaItemChar
	repeat byte     // luaItemChar: 0, '?', '*', '+' or '-'
	n      int      // The capture of a luaItemOpen, Close, Position or Back.
	pair   [2]int   // The delimiters of a luaItemBalance, or -1.
}

type luaItemKind uint8

const (
	luaItemChar     luaItemKind = iota // One byte of a class, perhaps repeated.
	luaItemOpen                        // ( starts a capture.
	luaItemClose                       // ) ends it.
	luaItemPosition                    // () captures the position.
	luaItemBack                        // %1 matches an earlier capture again.
	luaItemBalance                     // %b() matches a balanced run.
)

// luaClass is a set of bytes.
type luaClass [4]uint64

func (c *luaClass) has(b byte) bool { return c[b>>6]&(1<<(b&63)) != 0 }
func (c *luaClass) add(b byte)      { c[b>>6] |= 1 << (b & 63) }

func (c *luaClass) addAll(o luaClass) {
	for i := range c {
		c[i] |= o[i]
	}
}

func (c luaClass) inverse() luaClass {
	for i := range c {
		c[i] = ^c[i]
	}
	return c
}

func luaByteClass(b byte) (c luaClass) {
	c.add(b)
	return c
}

// luaEscapeClass is the class %b stands for: %d, %S and so on. An escaped byte
// that names no class stands for itself.
func luaEscapeClass(b byte) (c luaClass) {
	var in func(b byte) bool
	between := func(lo, hi, b byte) bool { return lo <= b && b <= hi }
	letter := func(b byte) bool { return between('a', 'z', b|0x20) }
	digit := func(b byte) bool { return between('0', '9', b) }
	switch b | 0x20 {
	case 'a':
		in = letter
	case 'c':
		in = func(b byte) bool { return b < 0x20 || b == 0x7f }
	case 'd':
		in = digit
	case 'l':
		in = func(b byte) bool { return between('a', 'z', b) }
	case 'p':
		in = func(b byte) bool { return between(0x21, 0x7e, b) && !letter(b) && !digit(b) }
	case 's':
		in = func(b byte) bool { return b == ' ' || between('\t', '\r', b) }
	case 'u':
		in = func(b byte) bool { return between('A', 'Z', b) }
	case 'w':
		in = func(b byte) bool { return letter(b) || digit(b) }
	case 'x':
		in = func(b byte) bool { return digit(b) || between('a', 'f', b|0x20) }
	case 'z':
		in = func(b byte) bool { return b == 0 }
	}
	if in == nil || !letter(b) {
		return luaByteClass(b)
	}
	for i := range 256 {
		if in(byte(i)) {
			c.add(byte(i))
		}
	}
	if between('A', 'Z', b) {
		return c.inverse()
	}
	return c
}

func compileLuaPattern(src string) (*luaPattern, error) {
	p := &luaPattern{}
	i := 0
	if strings.HasPrefix(src, "^") {
		p.head = true
		i++
	}
	var open []int
	char := func(c luaClass, size int) {
		p.items = append(p.items, luaPatternItem{kind: luaItemChar, class: c})
		i += size
	}
	for i < len(src) {
		if len(p.items) >= maxLuaPatternItems {
			return nil, errors.New("pattern too complex")
		}
		switch b := src[i]; b {
		case '%':
			switch {
			case i+1 == len(src):
				char(luaClass{}, 1)
			case src[i+1] == '0':
				return nil, errors.New("invalid capture index")
			case src[i+1] >= '1' && src[i+1] <= '9':
				p.items = append(p.items, luaPatternItem{kind: luaItemBack, n: int(src[i+1]-'0') - 1})
				i += 2
			case src[i+1] == 'b':
				pair := [2]int{-1, -1}
				for k := range pair {
					if i+2+k < len(src) {
						pair[k] = int(src[i+2+k])
					}
				}
				p.items = append(p.items, luaPatternItem{kind: luaItemBalance, pair: pair})
				i += 4
			default:
				char(luaEscapeClass(src[i+1]), 2)
			}
		case '.':
			char(luaClass{}.inverse(), 1)
		case '[':
			class, size, err := compileLuaSet(src[i:])
			if err != nil {
				return nil, err
			}
			char(class, size)
		case '(':
			if strings.HasPrefix(src[i:], "()") {
				p.items = append(p.items, luaPatternItem{kind: luaItemPosition, n: p.captures})
				i += 2
			} else {
				p.items = append(p.items, luaPatternItem{kind: luaItemOpen, n: p.captures})
				open = append(open, p.captures)
				i++
			}
			p.captures++
		case ')':
			if len(open) == 0 {
				return nil, errors.New("invalid ')'")
			}
			p.items = append(p.items, luaPatternItem{kind: luaItemClose, n: open[len(open)-1]})
			open = open[:len(open)-1]
			i++
		case '*', '+', '-', '?':
			if last := len(p.items) - 1; last >= 0 && p.items[last].kind == luaItemChar && p.items[last].repeat == 0 {
				p.items[last].repeat = b
				i++
			} else {
				char(luaByteClass(b), 1)
			}
		case '$':
			if i == len(src)-1 && len(open) == 0 {
				p.tail = true
				i++
			} else {
				char(luaByteClass(b), 1)
			}
		default:
			char(luaByteClass(b), 1)
		}
	}
	if len(open) > 0 {
		return nil, errors.New("unfinished capture")
	}
	return p, nil
}

// compileLuaSet compiles the [set] that src starts with and returns its length.
func compileLuaSet(src string) (class luaClass, size int, err error) {
	i, inverse := 1, false
	if strings.HasPrefix(src[i:], "^") {
		inverse = true
		i++
	}
	var (
		member  luaClass // The newest member, which a - may turn into a range.
		first   = -1     // The byte such a range starts with, or -1 after %d or a range.
		empty   = true
		ranging = false
	)
	for {
		if i >= len(src) {
			return class, 0, errors.New("missing ']' in a pattern")
		}
		b := src[i]
		if b == ']' && !empty {
			i++
			break
		}
		if b == '-' && !empty {
			ranging = true
			i++
			continue
		}
		next, last := luaByteClass(b), int(b)
		i++
		if b == '%' {
			if i == len(src) {
				return class, 0, errors.New("missing ']' in a pattern")
			}
			next, last = luaEscapeClass(src[i]), -1
			i++
		}
		if ranging {
			// A range with %d at either end matches nothing, as in gopher-lua.
			member = luaClass{}
			if first >= 0 && last >= 0 {
				for c := first; c <= last; c++ {
					member.add(byte(c))
				}
			}
			first, ranging = -1, false
			continue
		}
		class.addAll(member)
		member, first, empty = next, last, false
	}
	class.addAll(member)
	if ranging {
		class.add('-')
	}
	if inverse {
		class = class.inverse()
	}
	return class, i, nil
}

// luaCapture is the text src[start:end], or a position when end is luaPositionEnd.
type luaCapture struct{ start, end int }

const (
	luaOpenEnd     = -1
	luaPositionEnd = -2
)

// luaMatcher searches src for a pattern until ctx ends.
type luaMatcher struct {
	*luaPattern
	ctx   context.Context
	src   string
	caps  []luaCapture
	err   error
	steps int
}

func newLuaMatcher(ctx context.Context, pattern, src string) (*luaMatcher, error) {
	p, err := compileLuaPattern(pattern)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &luaMatcher{luaPattern: p, ctx: ctx, src: src, caps: make([]luaCapture, p.captures)}, nil
}

// find returns the first match at or after from.
func (m *luaMatcher) find(from int) (start, end int, ok bool) {
	for start = from; start <= len(m.src); start++ {
		if end, ok = m.match(0, start); ok || m.err != nil || m.head {
			return start, end, ok && m.err == nil
		}
	}
	return 0, 0, false
}

// spend counts work, and every so often checks that there is time for more.
func (m *luaMatcher) spend(steps int) bool {
	m.steps += steps
	if m.steps >= 1<<14 {
		m.steps = 0
		m.err = m.ctx.Err()
	}
	return m.err == nil
}

// match matches the items from i on against src from pos on. Once m.err is set,
// every call in progress returns.
func (m *luaMatcher) match(i, pos int) (end int, ok bool) {
	for ; i < len(m.items); i++ {
		if !m.spend(1) {
			return 0, false
		}
		item := &m.items[i]
		switch item.kind {
		case luaItemChar:
			if item.repeat != 0 {
				return m.matchRepeat(item, i+1, pos)
			}
			if pos >= len(m.src) || !item.class.has(m.src[pos]) {
				return 0, false
			}
			pos++
		case luaItemOpen, luaItemClose:
			was := m.caps[item.n]
			if item.kind == luaItemOpen {
				m.caps[item.n] = luaCapture{pos, luaOpenEnd}
			} else {
				m.caps[item.n].end = pos
			}
			if end, ok = m.match(i+1, pos); !ok {
				m.caps[item.n] = was
			}
			return end, ok
		case luaItemPosition:
			m.caps[item.n] = luaCapture{pos, luaPositionEnd}
		case luaItemBack:
			text, err := m.backReference(i, item.n)
			if err != nil {
				m.err = err
				return 0, false
			}
			if !m.spend(len(text)) || !strings.HasPrefix(m.src[pos:], text) {
				return 0, false
			}
			pos += len(text)
		case luaItemBalance:
			if pos = m.matchBalance(item, pos); pos < 0 {
				return 0, false
			}
		}
	}
	return pos, !m.tail || pos == len(m.src)
}

func (m *luaMatcher) matchRepeat(item *luaPatternItem, next, pos int) (end int, ok bool) {
	here := func(at int) bool { return at < len(m.src) && item.class.has(m.src[at]) }
	switch item.repeat {
	case '-':
		for {
			if end, ok = m.match(next, pos); ok || m.err != nil {
				return end, ok
			}
			if !m.spend(1) || !here(pos) {
				return 0, false
			}
			pos++
		}
	case '?':
		if here(pos) {
			if end, ok = m.match(next, pos+1); ok || m.err != nil {
				return end, ok
			}
		}
		return m.match(next, pos)
	}
	least, most := pos, pos
	if item.repeat == '+' {
		least++
	}
	for here(most) {
		most++
	}
	if !m.spend(most - pos) {
		return 0, false
	}
	for ; most >= least; most-- {
		if end, ok = m.match(next, most); ok || m.err != nil {
			return end, ok
		}
	}
	return 0, false
}

// matchBalance returns the end of the balanced run at pos, or -1.
func (m *luaMatcher) matchBalance(item *luaPatternItem, pos int) int {
	if pos >= len(m.src) || int(m.src[pos]) != item.pair[0] {
		return -1
	}
	depth := 1
	for at := pos + 1; at < len(m.src); at++ {
		switch int(m.src[at]) {
		case item.pair[1]:
			if depth--; depth == 0 {
				m.spend(at - pos)
				return at + 1
			}
		case item.pair[0]:
			depth++
		}
	}
	m.spend(len(m.src) - pos)
	return -1
}

// backReference returns the text of capture n for the %n at item i.
func (m *luaMatcher) backReference(i, n int) (string, error) {
	for _, earlier := range m.items[:i] {
		if earlier.n != n {
			continue
		}
		switch earlier.kind {
		case luaItemPosition:
			return "", nil
		case luaItemClose:
			return m.src[m.caps[n].start:m.caps[n].end], nil
		}
	}
	return "", errors.New("invalid capture index")
}
