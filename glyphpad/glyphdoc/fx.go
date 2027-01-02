// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"image/color"
	"math"

	fx "github.com/Gaurav-Gosain/tuiffects"
)

// FXModes lists all supported live terminal cell post-FX modes.
var FXModes = []string{
	"none",
	"decrypt",
	"scattered",
	"waves",
	"pour",
	"neon-pulse",
	"matrix-rain",
	"crt-amber",
	"glitch",
}

// TuiffectsAnimator runs a stateful tuiffects entrance animation over a CellGrid
// (preserving each cell's original multi-color pen via fx.DynamicExistingColors)
// followed by a subtle post-settlement shimmer.
type TuiffectsAnimator struct {
	preset string
	base   *CellGrid
	eng    *fx.Engine
	eff    fx.Effect
	done   bool
	ticks  int
}

// NewTuiffectsAnimator builds a TuiffectsAnimator for preset ("decrypt", "scattered",
// "waves", "pour") over base. Returns nil if preset is not a tuiffects entrance mode.
func NewTuiffectsAnimator(base *CellGrid, preset string, seed uint64) *TuiffectsAnimator {
	if base == nil || base.Width < 2 || base.Height < 2 {
		return nil
	}
	var eff fx.Effect
	switch preset {
	case "decrypt":
		c := fx.DefaultDecryptConfig()
		c.TypingSpeed = 4
		eff = fx.NewDecrypt(c)
	case "scattered":
		c := fx.DefaultScatteredConfig()
		c.MovementSpeed = 1.6
		eff = fx.NewScattered(c)
	case "waves":
		c := fx.DefaultWavesConfig()
		c.WaveCount = 2
		eff = fx.NewWaves(c)
	case "pour":
		c := fx.DefaultPourConfig()
		c.PourSpeed = 4
		eff = fx.NewPour(c)
	default:
		return nil
	}

	inCells := make([][]fx.InputCell, base.Height)
	for y := range base.Height {
		inCells[y] = make([]fx.InputCell, base.Width)
		for x := range base.Width {
			c := base.Cells[y][x]
			if c.WideContinuation || c.IsBlank() {
				continue
			}
			inCells[y][x] = fx.InputCell{
				Symbol: string(c.Rune),
				Fg:     fx.RGB(c.FG.R, c.FG.G, c.FG.B),
				HasFg:  c.HasFG,
				Bg:     fx.RGB(c.BG.R, c.BG.G, c.BG.B),
				HasBg:  c.HasBG,
				Bold:   c.Bold,
			}
		}
	}

	term := fx.NewTerminalFromCells(inCells, fx.TerminalConfig{
		Width:                 base.Width,
		Height:                base.Height,
		ExistingColorHandling: fx.DynamicExistingColors,
		AnchorText:            fx.AnchorNW,
	})
	if seed == 0 {
		seed = 42
	}
	eng := fx.NewEngine(term, fx.NewRng(seed))
	if eff.Build(eng) != nil {
		return nil
	}
	return &TuiffectsAnimator{
		preset: preset,
		base:   base.Clone(),
		eng:    eng,
		eff:    eff,
	}
}

// Step advances the tuiffects animation and returns the current frame as a CellGrid.
// Once the entrance completes, it transitions smoothly into a gentle neon-pulse shimmer.
func (a *TuiffectsAnimator) Step(tSec float64) *CellGrid {
	if a == nil {
		return NewGrid(DefaultWidth, DefaultHeight)
	}
	if !a.done {
		for range 2 {
			if !a.eff.Advance(a.eng) {
				a.done = true
				break
			}
		}
		a.ticks++
		if a.ticks > 160 {
			a.done = true
		}
	}
	if a.done {
		return ApplyCellFX(a.base, "neon-pulse", tSec)
	}

	rows := a.eng.FrameRows()
	out := NewGrid(a.base.Width, a.base.Height)
	for y := 0; y < len(rows) && y < out.Height; y++ {
		for x := 0; x < len(rows[y]) && x < out.Width; x++ {
			v := rows[y][x]
			if v == nil || v.Symbol == "" || v.Symbol == " " {
				continue
			}
			var fg, bg color.RGBA
			if v.Colors.HasFg {
				fg = color.RGBA{R: v.Colors.Fg.R, G: v.Colors.Fg.G, B: v.Colors.Fg.B, A: 255}
			} else {
				fg = DefaultPenColor
			}
			if v.Colors.HasBg {
				bg = color.RGBA{R: v.Colors.Bg.R, G: v.Colors.Bg.G, B: v.Colors.Bg.B, A: 255}
			}
			ru, _ := decodeUTF8Rune(v.Symbol)
			if out.SetRune(x, y, ru, fg, true, bg, v.Colors.HasBg) {
				out.Cells[y][x].Bold = v.Bold
			}
		}
	}
	return out
}

// ApplyCellFX applies a stateless continuous terminal cell shader ("none", "neon-pulse",
// "matrix-rain", "crt-amber", "glitch") to src at timestamp tSec.
func ApplyCellFX(src *CellGrid, mode string, tSec float64) *CellGrid {
	if src == nil {
		return NewGrid(DefaultWidth, DefaultHeight)
	}
	out := src.Clone()

	switch mode {
	case "", "none":
		return out

	case "neon-pulse":
		cx := float64(out.Width) * 0.5
		cy := float64(out.Height) * 0.5
		for y := range out.Height {
			for x := range out.Width {
				c := &out.Cells[y][x]
				if c.IsBlank() || c.WideContinuation {
					continue
				}
				dist := math.Hypot((float64(x)-cx)*0.5, float64(y)-cy)
				wave := 0.82 + 0.28*math.Sin(dist*0.45-tSec*3.4)
				shift := 24.0 * math.Sin(float64(x)*0.12+float64(y)*0.18-tSec*2.2)
				fg := c.FG
				if !c.HasFG {
					fg = DefaultPenColor
				}
				c.FG = color.RGBA{
					R: clampU8(float64(fg.R)*wave + shift),
					G: clampU8(float64(fg.G)*wave - shift*0.4),
					B: clampU8(float64(fg.B)*wave + math.Abs(shift)*0.6),
					A: 255,
				}
				c.HasFG = true
			}
		}
		return out

	case "matrix-rain":
		rainGlyphs := []rune("01アイウエオカキクケコ:;+·")
		for x := range out.Width {
			colSeed := uint32(x*2654435761 + 17)
			speed := 4.0 + float64(colSeed%7)*1.1
			headY := int(math.Floor(tSec*speed+float64(colSeed%31))) % (out.Height + 8)
			for y := range out.Height {
				c := &out.Cells[y][x]
				if !c.IsBlank() || c.WideContinuation {
					continue
				}
				d := headY - y
				if d >= 0 && d < 6 {
					fade := uint8(max(24, 150-d*24))
					g := rainGlyphs[(int(colSeed)+y+int(tSec*6))%len(rainGlyphs)]
					c.Rune = g
					if d == 0 {
						c.FG = color.RGBA{R: 180, G: 255, B: 195, A: 255}
					} else {
						c.FG = color.RGBA{R: 18, G: fade, B: 45, A: 255}
					}
					c.HasFG = true
				}
			}
		}
		return out

	case "crt-amber":
		sweepY := math.Mod(tSec*9.0, float64(max(1, out.Height)))
		for y := range out.Height {
			scan := 1.0
			if y%2 == 1 {
				scan = 0.76
			}
			beam := 1.0 + 0.25*math.Exp(-math.Abs(float64(y)-sweepY)*0.8)
			for x := range out.Width {
				c := &out.Cells[y][x]
				if c.WideContinuation {
					continue
				}
				if !c.IsBlank() {
					fg := c.FG
					if !c.HasFG {
						fg = DefaultPenColor
					}
					lum := (0.299*float64(fg.R) + 0.587*float64(fg.G) + 0.114*float64(fg.B)) * scan * beam
					c.FG = color.RGBA{
						R: clampU8(lum * 1.12),
						G: clampU8(lum * 0.76),
						B: clampU8(lum * 0.22),
						A: 255,
					}
					c.HasFG = true
				}
			}
		}
		return out

	case "glitch":
		phase := int(tSec * 8.0)
		for y := range out.Height {
			h := uint32(y*747796405 + phase*2891336453)
			if h%13 != 0 {
				continue
			}
			shift := int(h%3) - 1
			if shift == 0 {
				shift = 1
			}
			orig := append([]Cell(nil), out.Cells[y]...)
			for x := range out.Width {
				sx := (x - shift + out.Width) % out.Width
				out.Cells[y][x] = orig[sx]
				if !out.Cells[y][x].IsBlank() && !out.Cells[y][x].WideContinuation {
					out.Cells[y][x].FG.R = clampU8(float64(out.Cells[y][x].FG.R) + 50)
				}
			}
		}
		return out
	}
	return out
}

func clampU8(v float64) uint8 {
	return uint8(min(255, max(0, math.Round(v))))
}
