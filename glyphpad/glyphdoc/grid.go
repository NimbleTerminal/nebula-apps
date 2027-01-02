// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"fmt"
	"image/color"
	"strings"

	"github.com/mattn/go-runewidth"
)

// Cell represents a single terminal character cell with truecolor foreground and background.
type Cell struct {
	Rune             rune
	FG               color.RGBA
	BG               color.RGBA
	HasFG            bool
	HasBG            bool
	Bold             bool
	WideContinuation bool
}

// IsBlank reports whether c contains no visible glyph or background fill.
func (c Cell) IsBlank() bool {
	return !c.WideContinuation && (c.Rune == 0 || c.Rune == ' ') && !c.HasBG
}

// CellGrid is a fixed-dimension 2D terminal glyph buffer.
type CellGrid struct {
	Width  int
	Height int
	Cells  [][]Cell
}

// NewGrid allocates an empty CellGrid of dimensions w x h (clamped to valid bounds).
func NewGrid(w, h int) *CellGrid {
	if w < 1 {
		w = DefaultWidth
	}
	if w > MaxWidth {
		w = MaxWidth
	}
	if h < 1 {
		h = DefaultHeight
	}
	if h > MaxHeight {
		h = MaxHeight
	}
	cells := make([][]Cell, h)
	for y := range h {
		cells[y] = make([]Cell, w)
		for x := range w {
			cells[y][x] = Cell{Rune: ' '}
		}
	}
	return &CellGrid{Width: w, Height: h, Cells: cells}
}

// Clone returns a deep copy of g.
func (g *CellGrid) Clone() *CellGrid {
	if g == nil {
		return NewGrid(DefaultWidth, DefaultHeight)
	}
	cp := NewGrid(g.Width, g.Height)
	for y := range g.Height {
		copy(cp.Cells[y], g.Cells[y])
	}
	return cp
}

// Clear resets every cell in g back to a blank space.
func (g *CellGrid) Clear() {
	for y := range g.Height {
		for x := range g.Width {
			g.Cells[y][x] = Cell{Rune: ' '}
		}
	}
}

// InBounds reports whether (x, y) lies inside g.
func (g *CellGrid) InBounds(x, y int) bool {
	return x >= 0 && x < g.Width && y >= 0 && y < g.Height
}

// SetRune places r at (x, y) with the supplied pen colors, handling 2-column
// wide glyphs (such as emoji and CJK runes) cleanly without shifting row width.
func (g *CellGrid) SetRune(x, y int, r rune, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if !g.InBounds(x, y) {
		return false
	}
	if r == 0 || r == '\n' || r == '\r' || r == '\t' {
		r = ' '
	}
	rw := runewidth.RuneWidth(r)
	if rw <= 0 {
		return false
	}
	if rw == 2 && x+1 >= g.Width {
		return false
	}

	// Clear dangling halves if overwriting part of a previous wide glyph.
	if g.Cells[y][x].WideContinuation && x > 0 {
		g.Cells[y][x-1] = Cell{Rune: ' '}
	}
	if !g.Cells[y][x].WideContinuation && runewidth.RuneWidth(g.Cells[y][x].Rune) == 2 && x+1 < g.Width {
		g.Cells[y][x+1] = Cell{Rune: ' '}
	}

	g.Cells[y][x] = Cell{
		Rune:  r,
		FG:    fg,
		BG:    bg,
		HasFG: hasFG,
		HasBG: hasBG,
	}
	if rw == 2 {
		if x+2 < g.Width && g.Cells[y][x+2].WideContinuation {
			g.Cells[y][x+2] = Cell{Rune: ' '}
		}
		g.Cells[y][x+1] = Cell{
			Rune:             ' ',
			FG:               fg,
			BG:               bg,
			HasFG:            hasFG,
			HasBG:            hasBG,
			WideContinuation: true,
		}
	}
	return true
}

// SetString writes s left-to-right starting at (x, y), advancing by each rune's
// terminal cell width. Returns true if at least one rune landed inside g.
func (g *CellGrid) SetString(x, y int, s string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if y < 0 || y >= g.Height || s == "" {
		return false
	}
	drew := false
	cx := x
	for _, r := range s {
		rw := max(1, runewidth.RuneWidth(r))
		if g.SetRune(cx, y, r, fg, hasFG, bg, hasBG) {
			drew = true
		}
		cx += rw
	}
	return drew
}

// SetBrailleDot turns on one sub-cell dot inside g's 2*Width x 4*Height Braille
// subpixel space (sx in 0..2*Width-1, sy in 0..4*Height-1), OR-ing onto any
// existing Braille rune in that cell.
func (g *CellGrid) SetBrailleDot(sx, sy int, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if sx < 0 || sy < 0 {
		return false
	}
	cx, cy := sx/2, sy/4
	if !g.InBounds(cx, cy) {
		return false
	}
	dx, dy := sx%2, sy%4
	var mask rune
	switch {
	case dx == 0 && dy == 0:
		mask = 0x01
	case dx == 0 && dy == 1:
		mask = 0x02
	case dx == 0 && dy == 2:
		mask = 0x04
	case dx == 1 && dy == 0:
		mask = 0x08
	case dx == 1 && dy == 1:
		mask = 0x10
	case dx == 1 && dy == 2:
		mask = 0x20
	case dx == 0 && dy == 3:
		mask = 0x40
	case dx == 1 && dy == 3:
		mask = 0x80
	}
	cur := g.Cells[cy][cx].Rune
	base := rune(0x2800)
	if cur >= 0x2800 && cur <= 0x28ff {
		base = cur
	}
	return g.SetRune(cx, cy, base|mask, fg, hasFG, bg, hasBG)
}

// ActiveCount returns the number of non-blank cells in g.
func (g *CellGrid) ActiveCount() int {
	n := 0
	for y := range g.Height {
		for x := range g.Width {
			if !g.Cells[y][x].IsBlank() && !g.Cells[y][x].WideContinuation {
				n++
			}
		}
	}
	return n
}

// RenderPlain returns the unstyled multi-line text representation of g.
func (g *CellGrid) RenderPlain() string {
	var b strings.Builder
	for y := range g.Height {
		if y > 0 {
			b.WriteByte('\n')
		}
		for x := range g.Width {
			c := g.Cells[y][x]
			if c.WideContinuation {
				continue
			}
			r := c.Rune
			if r == 0 {
				r = ' '
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// RenderANSI renders g into a deterministic 24-bit truecolor ANSI string of
// exact Width x Height cell dimensions.
func (g *CellGrid) RenderANSI() string {
	var b strings.Builder
	b.Grow(g.Width * g.Height * 8)

	for y := range g.Height {
		if y > 0 {
			b.WriteByte('\n')
		}
		var (
			curFG    color.RGBA
			curBG    color.RGBA
			activeFG bool
			activeBG bool
			activeBd bool
		)
		for x := range g.Width {
			c := g.Cells[y][x]
			if c.WideContinuation {
				continue
			}
			r := c.Rune
			if r == 0 {
				r = ' '
			}

			wantFG := c.HasFG && r != ' '
			wantBG := c.HasBG
			wantBd := c.Bold && r != ' '

			if (activeFG && !wantFG) || (activeBG && !wantBG) || (activeBd && !wantBd) {
				b.WriteString("\x1b[0m")
				activeFG, activeBG, activeBd = false, false, false
			}
			if wantBd && !activeBd {
				b.WriteString("\x1b[1m")
				activeBd = true
			}
			if wantFG && (!activeFG || curFG != c.FG) {
				fmt.Fprintf(&b, "\x1b[38;2;%d;%d;%dm", c.FG.R, c.FG.G, c.FG.B)
				curFG = c.FG
				activeFG = true
			}
			if wantBG && (!activeBG || curBG != c.BG) {
				fmt.Fprintf(&b, "\x1b[48;2;%d;%d;%dm", c.BG.R, c.BG.G, c.BG.B)
				curBG = c.BG
				activeBG = true
			}
			b.WriteRune(r)
		}
		if activeFG || activeBG || activeBd {
			b.WriteString("\x1b[0m")
		}
	}
	return b.String()
}
