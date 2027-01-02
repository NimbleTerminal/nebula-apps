// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import "strings"

// Starters returns curated built-in Unicode/Braille glyph art presets showcasing
// color pens, rounded/double boxes, circles, Braille curves, ltext, and ctext.
func Starters() []Preset {
	return []Preset{
		{
			Name:        "solar-orrery",
			Width:       64,
			Height:      24,
			Description: "Heliocentric celestial orrery with Braille orbital rings, planets, and ctext zodiac markers.",
			Canvas: `color navy
box 1 0 62 24 double
color cyan
htext 4 0 ╡ CELESTIAL ORRERY · SOL-III ╞
color slate
bcircle 32 12 9
bcircle 32 12 6
bcircle 32 12 3
color purple
ctext 32 12 10 ✦ARIES✦TAURUS✦GEMINI✦LEO✦
color gold
disc 32 12 1 ☀
poke 32 12 ★
color coral
poke 35 12 ●
htext 37 12 MERCURY
color emerald
poke 26 10 ◉
htext 18 10 TERRA
color skyblue
poke 41 12 ●
htext 43 12 NEPTUNE
color yellow
poke 8 4 ✦
poke 55 5 ★
poke 10 19 ✦
poke 53 20 ✧`,
		},
		{
			Name:        "cyber-owl",
			Width:       64,
			Height:      24,
			Description: "Neon synth-owl sentinel perched on an illuminated data bus.",
			Canvas: `color indigo
box 2 0 60 24
color magenta
htext 5 0 ╭─ NEON OWL SENTINEL v4 ─╮
color purple
box 20 3 24 14 heavy
color cyan
circle 26 8 2 ●
circle 37 8 2 ●
color yellow
poke 26 8 ◉
poke 37 8 ◉
color orange
poke 31 10 ▼
poke 32 10 ▼
color lavender
htext 24 13 ░░░░▓▓▓▓░░░░
htext 24 14 ░░▓▓▓▓▓▓▓▓░░
color teal
line 10 18 53 18 ═
color lime
poke 27 17 ╨
poke 36 17 ╨
color skyblue
ltext 12 21 51 21 ·:·SIGNAL·LOCKED·98.4%·:·`,
		},
		{
			Name:        "synth-citadel",
			Width:       64,
			Height:      24,
			Description: "Outrun sunset horizon with retro sun disc, skyline towers, and perspective grid.",
			Canvas: `color purple
box 1 0 62 24
color gold
disc 32 8 5 █
color crimson
line 26 7 38 7 ▀
line 25 9 39 9 ▀
line 26 11 38 11 ▀
color navy
fill 8 11 6 5 █
fill 15 9 7 7 █
fill 42 10 6 6 █
fill 49 12 6 4 █
color cyan
line 3 16 60 16 ━
bline 32 16 6 22
bline 32 16 18 22
bline 32 16 32 22
bline 32 16 46 22
bline 32 16 58 22
color magenta
line 5 18 58 18 ─
line 3 20 60 20 ─
color white
htext 22 2 ✦ SYNTH CITADEL ✦`,
		},
		{
			Name:        "circuit-mandala",
			Width:       64,
			Height:      24,
			Description: "Symmetrical silicon die mandala with radial traces and corner pads.",
			Canvas: `color teal
box 4 1 56 22 double
color emerald
box 18 5 28 14
color cyan
bcircle 32 12 7
color gold
ctext 32 12 5 ◆◇◆◇◆◇◆◇
color magenta
disc 32 12 1 ❖
color lime
line 8 12 18 12 ─
line 46 12 56 12 ─
line 32 2 32 5 │
line 32 19 32 22 │
color yellow
poke 8 4 ▣
poke 55 4 ▣
poke 8 19 ▣
poke 55 19 ▣
htext 23 22 ╡ SILICON CORE ╞`,
		},
	}
}

// StarterByName looks up a built-in glyph starter preset case-insensitively.
func StarterByName(name string) (Preset, bool) {
	q := strings.ToLower(strings.TrimSpace(name))
	for _, s := range Starters() {
		if strings.ToLower(s.Name) == q {
			return s, true
		}
	}
	return Preset{}, false
}
