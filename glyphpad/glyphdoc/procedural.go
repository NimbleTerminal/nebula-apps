// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
)

// ProceduralPreset deterministically synthesizes a rich, bounded `.glyph` Preset
// tailored to prompt and (width, height) for offline `--no-engine` / `mock` runs.
func ProceduralPreset(prompt string, width, height int) Preset {
	if width <= 0 {
		width = DefaultWidth
	}
	if height <= 0 {
		height = DefaultHeight
	}
	lp := strings.ToLower(prompt)
	cx, cy := width/2, height/2
	maxR := max(2, min(cx-6, cy-3))

	h := fnv.New32a()
	_, _ = h.Write([]byte(lp))
	seed := h.Sum32()

	palettes := [][4]string{
		{"cyan", "magenta", "gold", "purple"},
		{"emerald", "teal", "yellow", "skyblue"},
		{"coral", "gold", "crimson", "indigo"},
		{"purple", "cyan", "pink", "lime"},
	}
	pal := palettes[seed%uint32(len(palettes))]

	switch {
	case strings.Contains(lp, "owl") || strings.Contains(lp, "robot") || strings.Contains(lp, "bot") || strings.Contains(lp, "cat"):
		bw := min(26, max(12, width/2))
		bh := min(14, max(8, height-6))
		bx := max(2, cx-bw/2)
		by := max(2, cy-bh/2)
		canvas := fmt.Sprintf(`color %s
box 1 0 %d %d
color %s
htext 4 0 ╡ GLYPHPAD · CYBER COMPANION ╞
color %s
box %d %d %d %d heavy
color cyan
circle %d %d 2 ●
circle %d %d 2 ●
color gold
poke %d %d ◉
poke %d %d ◉
color coral
htext %d %d ▲▼▲
color %s
ltext %d %d %d %d ✦·ONLINE·READY·✦`,
			pal[3], width-2, height,
			pal[1],
			pal[0], bx, by, bw, bh,
			cx-5, cy-2,
			cx+5, cy-2,
			cx-5, cy-2,
			cx+5, cy-2,
			cx-1, cy+1,
			pal[2], max(3, cx-8), min(height-2, by+bh+1), min(width-4, cx+8), min(height-2, by+bh+1),
		)
		return Preset{
			Name:        "cyber-companion",
			Width:       width,
			Height:      height,
			Canvas:      canvas,
			Description: "Procedural cybernetic character portrait rendered with box-drawing frames and glowing eyes.",
		}

	case strings.Contains(lp, "city") || strings.Contains(lp, "horizon") || strings.Contains(lp, "sunset") || strings.Contains(lp, "synth"):
		hy := max(4, (height*2)/3)
		sunR := min(4, max(2, hy/3))
		canvas := fmt.Sprintf(`color %s
box 1 0 %d %d
color gold
disc %d %d %d █
color crimson
line %d %d %d %d ▀
color navy
fill %d %d 5 4 █
fill %d %d 6 5 █
color %s
line 2 %d %d %d ━
bline %d %d 4 %d
bline %d %d %d %d
bline %d %d %d %d
color %s
htext %d 2 ✦ NEON HORIZON ✦`,
			pal[3], width-2, height,
			cx, max(3, hy-sunR-1), sunR,
			max(3, cx-sunR), max(3, hy-sunR), min(width-4, cx+sunR), max(3, hy-sunR),
			max(4, cx-14), max(2, hy-4),
			min(width-10, cx+9), max(2, hy-5),
			pal[0], hy, width-3, hy,
			cx, hy, height-2,
			cx, hy, cx, height-2,
			cx, hy, width-5, height-2,
			pal[1], max(3, cx-8),
		)
		return Preset{
			Name:        "neon-horizon",
			Width:       width,
			Height:      height,
			Canvas:      canvas,
			Description: "Procedural outrun horizon with solar disc, skyline towers, and Braille perspective rays.",
		}

	default:
		rOuter := max(3, min(8, maxR))
		rInner := max(2, rOuter/2)
		title := strings.ToUpper(strings.TrimSpace(prompt))
		if len(title) > 22 {
			title = title[:22]
		}
		if title == "" {
			title = "ASTROLDBE"
		}
		canvas := fmt.Sprintf(`color %s
box 1 0 %d %d double
color %s
htext 4 0 ╡ %s ╞
color %s
bcircle %d %d %d
bcircle %d %d %d
color %s
ctext %d %d %d ✦·◆·✦·◆·✦·◆·
color gold
disc %d %d 1 ★
color %s
bline 5 %d %d %d
bline %d %d %d %d
poke 6 3 ✦
poke %d 3 ✧
poke 6 %d ✧
poke %d %d ✦`,
			pal[3], width-2, height,
			pal[0], title,
			pal[1], cx, cy, rOuter, cx, cy, rInner,
			pal[2], cx, cy, max(2, rOuter-1),
			cx, cy,
			pal[0], cy, max(6, cx-rOuter-2), cy,
			min(width-6, cx+rOuter+2), cy, width-6, cy,
			width-7, height-3, width-7, height-3,
		)
		return Preset{
			Name:        "celestial-sigil",
			Width:       width,
			Height:      height,
			Canvas:      canvas,
			Description: "Procedural celestial astrolabe combining double-line framing, Braille rings, and radial ctext markers.",
		}
	}
}

// ProceduralJSON encodes ProceduralPreset as `{"canvas":"...","description":"..."}` JSON.
func ProceduralJSON(prompt string, width, height int) string {
	p := ProceduralPreset(prompt, width, height)
	out := struct {
		Canvas      string `json:"canvas"`
		Description string `json:"description"`
	}{
		Canvas:      p.Canvas,
		Description: p.Description,
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}
