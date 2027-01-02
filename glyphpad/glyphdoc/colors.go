// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package glyphdoc implements the line-oriented Unicode/Braille cell-drawing DSL,
// incremental JSON/script parser, stroke-by-stroke step debugger, terminal cell
// post-FX shaders, JetBrains Mono RGBA8 rasterizer, and Fantasy LLM tools for glyphpad.
package glyphdoc

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"
)

// DefaultWidth and DefaultHeight define the default glyph canvas dimensions in cells.
const (
	DefaultWidth  = 64
	DefaultHeight = 24
	MaxWidth      = 240
	MaxHeight     = 120
)

var namedColors = map[string]color.RGBA{
	"black":     {R: 0x00, G: 0x00, B: 0x00, A: 0xff},
	"white":     {R: 0xf8, G: 0xfa, B: 0xfc, A: 0xff},
	"gray":      {R: 0x88, G: 0x88, B: 0x88, A: 0xff},
	"grey":      {R: 0x88, G: 0x88, B: 0x88, A: 0xff},
	"darkgray":  {R: 0x47, G: 0x55, B: 0x69, A: 0xff},
	"slate":     {R: 0x64, G: 0x74, B: 0x8b, A: 0xff},
	"silver":    {R: 0xc0, G: 0xc0, B: 0xc0, A: 0xff},
	"red":       {R: 0xff, G: 0x55, B: 0x55, A: 0xff},
	"crimson":   {R: 0xdc, G: 0x14, B: 0x3c, A: 0xff},
	"maroon":    {R: 0x88, G: 0x33, B: 0x44, A: 0xff},
	"orange":    {R: 0xff, G: 0xb8, B: 0x6c, A: 0xff},
	"amber":     {R: 0xf5, G: 0x9e, B: 0x0b, A: 0xff},
	"coral":     {R: 0xff, G: 0x7f, B: 0x50, A: 0xff},
	"brown":     {R: 0xaa, G: 0x66, B: 0x44, A: 0xff},
	"gold":      {R: 0xff, G: 0xd7, B: 0x00, A: 0xff},
	"yellow":    {R: 0xf1, G: 0xfa, B: 0x8c, A: 0xff},
	"lime":      {R: 0xaa, G: 0xff, B: 0x44, A: 0xff},
	"green":     {R: 0x50, G: 0xfa, B: 0x7b, A: 0xff},
	"emerald":   {R: 0x10, G: 0xb9, B: 0x81, A: 0xff},
	"mint":      {R: 0x6e, G: 0xe7, B: 0xb7, A: 0xff},
	"teal":      {R: 0x44, G: 0xdd, B: 0xbb, A: 0xff},
	"turquoise": {R: 0x40, G: 0xe0, B: 0xd0, A: 0xff},
	"cyan":      {R: 0x8b, G: 0xe9, B: 0xfd, A: 0xff},
	"skyblue":   {R: 0x88, G: 0xcc, B: 0xff, A: 0xff},
	"blue":      {R: 0x55, G: 0x99, B: 0xff, A: 0xff},
	"navy":      {R: 0x22, G: 0x44, B: 0x88, A: 0xff},
	"indigo":    {R: 0x66, G: 0x33, B: 0xcc, A: 0xff},
	"purple":    {R: 0xbd, G: 0x93, B: 0xf9, A: 0xff},
	"violet":    {R: 0xbd, G: 0x93, B: 0xf9, A: 0xff},
	"lavender":  {R: 0xc8, G: 0xb8, B: 0xf0, A: 0xff},
	"magenta":   {R: 0xff, G: 0x79, B: 0xc6, A: 0xff},
	"pink":      {R: 0xff, G: 0x92, B: 0xdf, A: 0xff},
	"rose":      {R: 0xfb, G: 0x71, B: 0x85, A: 0xff},
}

// DefaultPenColor is the initial foreground pen color before any `color` command.
var DefaultPenColor = color.RGBA{R: 0xe2, G: 0xe8, B: 0xf0, A: 0xff}

// ParseColor resolves a friendly color name ("cyan", "gold"), #rgb / #rrggbb hex,
// or 0..255 ANSI palette index into an opaque color.RGBA.
func ParseColor(token string) (color.RGBA, bool) {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(token), `"'`))
	if s == "" {
		return color.RGBA{}, false
	}
	if c, ok := namedColors[s]; ok {
		return c, true
	}
	if strings.HasPrefix(s, "#") {
		hex := s[1:]
		switch len(hex) {
		case 3:
			r, e1 := strconv.ParseUint(string(hex[0])+string(hex[0]), 16, 8)
			g, e2 := strconv.ParseUint(string(hex[1])+string(hex[1]), 16, 8)
			b, e3 := strconv.ParseUint(string(hex[2])+string(hex[2]), 16, 8)
			if e1 == nil && e2 == nil && e3 == nil {
				return color.RGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 0xff}, true
			}
		case 6:
			v, err := strconv.ParseUint(hex, 16, 32)
			if err == nil {
				return color.RGBA{
					R: uint8((v >> 16) & 0xff),
					G: uint8((v >> 8) & 0xff),
					B: uint8(v & 0xff),
					A: 0xff,
				}, true
			}
		}
		return color.RGBA{}, false
	}
	if idx, err := strconv.Atoi(s); err == nil && idx >= 0 && idx <= 255 {
		return ansi256ToRGBA(uint8(idx)), true
	}
	return color.RGBA{}, false
}

// FormatHex formats c as `#rrggbb`.
func FormatHex(c color.RGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

func ansi256ToRGBA(idx uint8) color.RGBA {
	std16 := [16]color.RGBA{
		{0x00, 0x00, 0x00, 0xff}, {0xcd, 0x31, 0x31, 0xff}, {0x0d, 0xbc, 0x79, 0xff}, {0xe5, 0xe5, 0x10, 0xff},
		{0x24, 0x72, 0xc8, 0xff}, {0xbc, 0x3f, 0xbc, 0xff}, {0x11, 0xa8, 0xcd, 0xff}, {0xe5, 0xe5, 0xe5, 0xff},
		{0x66, 0x66, 0x66, 0xff}, {0xf1, 0x4c, 0x4c, 0xff}, {0x23, 0xd1, 0x8b, 0xff}, {0xf5, 0xf5, 0x43, 0xff},
		{0x3b, 0x8e, 0xea, 0xff}, {0xd6, 0x70, 0xd6, 0xff}, {0x29, 0xb8, 0xdb, 0xff}, {0xff, 0xff, 0xff, 0xff},
	}
	if idx < 16 {
		return std16[idx]
	}
	if idx >= 232 {
		v := 8 + (idx-232)*10
		return color.RGBA{R: v, G: v, B: v, A: 0xff}
	}
	n := idx - 16
	levels := [6]uint8{0, 95, 135, 175, 215, 255}
	return color.RGBA{
		R: levels[(n/36)%6],
		G: levels[(n/6)%6],
		B: levels[n%6],
		A: 0xff,
	}
}
