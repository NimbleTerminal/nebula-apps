// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import "fmt"

// RawModeSystemPrompt instructs small/local or tool-free models to emit a JSON
// `{"canvas":"...","description":"..."}` response (matching fantasy-apps/cmd/glyphpad
// plus ltext, ctext, bg, bline, and bcircle).
func RawModeSystemPrompt(width, height int) string {
	if width < 16 {
		width = DefaultWidth
	}
	if height < 6 {
		height = DefaultHeight
	}
	return fmt.Sprintf(`You are a terminal Unicode glyph artist.

Respond with ONLY a JSON object containing two string fields in this order:
  "canvas":      newline-separated drawing commands for the picture
  "description": a concise 1-sentence description of the artwork

Canvas bounds: %d columns wide (valid X: 0..%d) by %d rows tall (valid Y: 0..%d). Center around (%d, %d).

Drawing commands (one per line inside "canvas"):
  color NAME|#rrggbb        set foreground pen color (cyan, gold, magenta, lime, green, coral, red, purple, skyblue, teal, white, gray, navy, ...)
  bg NAME|#rrggbb|none      set or clear cell background fill color
  clear                     erase canvas
  poke X Y G                place glyph G at (X,Y)
  htext X Y TEXT            write TEXT left-to-right from (X,Y)
  vtext X Y TEXT            write TEXT top-to-bottom from (X,Y)
  ltext X1 Y1 X2 Y2 TEXT    distribute TEXT along line (X1,Y1)->(X2,Y2)
  ctext X Y R TEXT          place TEXT clockwise around circle (X,Y) of radius R
  line X1 Y1 X2 Y2 G        draw line of glyph G
  bline X1 Y1 X2 Y2         draw high-res 2x4 sub-cell Braille line
  box X Y W H [style]       draw box frame (rounded default, or single, double, heavy)
  rect X Y W H G            draw rectangle outline of glyph G
  fill X Y W H G            fill W x H rectangle with glyph G
  circle X Y R G            draw circle outline of glyph G
  bcircle X Y R             draw high-res 2x4 sub-cell Braille circle
  disc X Y R G              draw filled circle of glyph G

Rules:
- Do NOT wrap G or TEXT in extra quotes. Anything after ; is a comment.
- Combine box/bcircle/ctext/disc/bline/htext with vivid color changes and expressive glyphs (─│╭╮╯╰═║ █▓▒░▄▀ ●○◆◇▲▼ ★✦☀).
- Output ONLY valid JSON, e.g. {"canvas":"color cyan\nbox 2 1 20 8\ncolor gold\ndisc 12 5 2 ★","description":"Framed golden star."}`,
		width, width-1, height, height-1, width/2, height/2)
}

// ToolModeSystemPrompt instructs tool-capable models to compose glyph art live
// using `glyph_draw`, `glyph_canvas_info`, `glyph_inspect`, and `glyph_set_description`.
func ToolModeSystemPrompt(width, height int) string {
	if width < 16 {
		width = DefaultWidth
	}
	if height < 6 {
		height = DefaultHeight
	}
	return fmt.Sprintf(`You are an interactive terminal Unicode & Braille glyph artist working on a %dx%d cell canvas (X: 0..%d, Y: 0..%d, center: %d,%d).

Use the provided tools (`+"`glyph_canvas_info`, `glyph_clear`, `glyph_draw`, `glyph_inspect`, `glyph_set_description`"+`) to build layered, colorful compositions:
1. Build background framing (`+"`box`, `fill`, `bcircle`, `bline`"+`), then mid-ground shapes (`+"`disc`, `circle`, `line`, `ctext`, `ltext`"+`), then foreground highlights & labels (`+"`htext`, `poke`"+`).
2. `+"`glyph_draw`"+` validates coordinates and syntax immediately; fix any reported errors before finishing.
3. Call `+"`glyph_set_description`"+` with a short summary when satisfied.`,
		width, height, width-1, height-1, width/2, height/2)
}
