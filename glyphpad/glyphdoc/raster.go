// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/mattn/go-runewidth"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"nimbleterminal.dev/ntfonts"
)

const (
	glyphCellW  = 10
	glyphCellH  = 20
	glyphPadPx  = 12
	glyphFontPx = 14
)

var (
	canvasCardBG     = color.RGBA{R: 9, G: 13, B: 22, A: 255}
	canvasCardBorder = color.RGBA{R: 51, G: 65, B: 85, A: 255}
	rulerTextFG      = color.RGBA{R: 100, G: 116, B: 139, A: 255}
	rulerGridLine    = color.RGBA{R: 22, G: 31, B: 48, A: 255}

	glyphFontOnce sync.Once
	glyphFontMu   sync.Mutex
	glyphRegFace  font.Face
	glyphBoldFace font.Face
)

func initGlyphFaces() {
	glyphFontOnce.Do(func() {
		if raw, err := ntfonts.Embedded.Face("JetBrains Mono", "Regular"); err == nil {
			if parsed, pErr := opentype.Parse(raw); pErr == nil {
				glyphRegFace, _ = opentype.NewFace(parsed, &opentype.FaceOptions{
					Size:    glyphFontPx,
					DPI:     72,
					Hinting: font.HintingFull,
				})
			}
		}
		if raw, err := ntfonts.Embedded.Face("JetBrains Mono", "Bold"); err == nil {
			if parsed, pErr := opentype.Parse(raw); pErr == nil {
				glyphBoldFace, _ = opentype.NewFace(parsed, &opentype.FaceOptions{
					Size:    glyphFontPx,
					DPI:     72,
					Hinting: font.HintingFull,
				})
			}
		}
		if glyphRegFace == nil {
			glyphRegFace = basicfont.Face7x13
		}
		if glyphBoldFace == nil {
			glyphBoldFace = glyphRegFace
		}
	})
}

// RasterOptions controls RGBA8 bitmap rendering of a CellGrid.
type RasterOptions struct {
	ShowRulers bool
}

// RenderGridRGBA rasterizes g into a crisp RGBA8 image using embedded JetBrains Mono
// plus pixel-exact geometric primitives for box-drawing, block elements, Braille dots,
// circles/diamonds/stars, and optional X/Y coordinate rulers for multimodal vision critics.
func RenderGridRGBA(g *CellGrid, opts RasterOptions) *image.RGBA {
	if g == nil {
		g = NewGrid(DefaultWidth, DefaultHeight)
	}
	initGlyphFaces()

	rulerLeft := 0
	rulerTop := 0
	if opts.ShowRulers {
		rulerLeft = 28
		rulerTop = 18
	}

	gridPxW := g.Width * glyphCellW
	gridPxH := g.Height * glyphCellH
	imgW := rulerLeft + gridPxW + glyphPadPx*2
	imgH := rulerTop + gridPxH + glyphPadPx*2

	img := image.NewRGBA(image.Rect(0, 0, imgW, imgH))
	fillRect(img, 0, 0, imgW, imgH, canvasCardBG)

	originX := glyphPadPx + rulerLeft
	originY := glyphPadPx + rulerTop

	if opts.ShowRulers {
		for x := 0; x < g.Width; x += 10 {
			px := originX + x*glyphCellW
			fillRect(img, px, originY, 1, gridPxH, rulerGridLine)
		}
		for y := 0; y < g.Height; y += 5 {
			py := originY + y*glyphCellH
			fillRect(img, originX, py, gridPxW, 1, rulerGridLine)
		}
	}
	strokeRect(img, originX-1, originY-1, gridPxW+2, gridPxH+2, canvasCardBorder)

	glyphFontMu.Lock()
	defer glyphFontMu.Unlock()

	if opts.ShowRulers {
		for x := 0; x < g.Width; x += 10 {
			lbl := strconv.Itoa(x)
			drawMonoString(img, originX+x*glyphCellW, originY-5, lbl, rulerTextFG, false)
		}
		for y := 0; y < g.Height; y += 5 {
			lbl := fmt.Sprintf("%2d", y)
			drawMonoString(img, glyphPadPx+2, originY+y*glyphCellH+14, lbl, rulerTextFG, false)
		}
	}

	for y := range g.Height {
		py := originY + y*glyphCellH
		for x := range g.Width {
			c := g.Cells[y][x]
			if c.WideContinuation {
				continue
			}
			px := originX + x*glyphCellW
			cw := glyphCellW
			if runewidth.RuneWidth(c.Rune) == 2 {
				cw = glyphCellW * 2
			}
			if c.HasBG {
				fillRect(img, px, py, cw, glyphCellH, c.BG)
			}
			r := c.Rune
			if r == 0 || r == ' ' {
				continue
			}
			fg := c.FG
			if !c.HasFG {
				fg = DefaultPenColor
			}
			if drawGeometricGlyph(img, px, py, cw, glyphCellH, r, fg) {
				continue
			}
			drawMonoRune(img, px, py, r, fg, c.Bold)
		}
	}
	return img
}

// ParseANSIToGrid parses an SGR-styled multi-line ANSI string into a CellGrid.
func ParseANSIToGrid(ansiStr string, minWidth, minHeight int) *CellGrid {
	rawLines := strings.Split(strings.TrimRight(strings.ReplaceAll(ansiStr, "\r\n", "\n"), "\n"), "\n")
	maxCols := max(1, minWidth)
	for _, ln := range rawLines {
		cols := visibleCellWidth(ln)
		if cols > maxCols {
			maxCols = cols
		}
	}
	rows := max(len(rawLines), max(1, minHeight))
	grid := NewGrid(min(MaxWidth, maxCols), min(MaxHeight, rows))

	var (
		fg    = DefaultPenColor
		bg    color.RGBA
		hasFG = false
		hasBG = false
		bold  = false
	)

	for y := 0; y < len(rawLines) && y < grid.Height; y++ {
		line := rawLines[y]
		col := 0
		for i := 0; i < len(line); {
			if line[i] == 0x1b && i+1 < len(line) && line[i+1] == '[' {
				end := i + 2
				for end < len(line) && (line[end] < 0x40 || line[end] > 0x7e) {
					end++
				}
				if end < len(line) {
					if line[end] == 'm' {
						applySGRParams(line[i+2:end], &fg, &hasFG, &bg, &hasBG, &bold)
					}
					i = end + 1
					continue
				}
			}
			ru, sz := decodeUTF8Rune(line[i:])
			i += sz
			rw := max(1, runewidth.RuneWidth(ru))
			if grid.SetRune(col, y, ru, fg, hasFG || ru != ' ', bg, hasBG) && col < grid.Width {
				grid.Cells[y][col].Bold = bold
			}
			col += rw
		}
	}
	return grid
}

// RenderANSIToRGBA parses an ANSI terminal frame and rasterizes it to RGBA8.
func RenderANSIToRGBA(ansiStr string, minWidth, minHeight int, opts RasterOptions) *image.RGBA {
	return RenderGridRGBA(ParseANSIToGrid(ansiStr, minWidth, minHeight), opts)
}

func visibleCellWidth(s string) int {
	cols := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			end := i + 2
			for end < len(s) && (s[end] < 0x40 || s[end] > 0x7e) {
				end++
			}
			if end < len(s) {
				i = end + 1
				continue
			}
		}
		ru, sz := decodeUTF8Rune(s[i:])
		i += sz
		cols += max(0, runewidth.RuneWidth(ru))
	}
	return cols
}

func decodeUTF8Rune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return ' ', 1
}

func applySGRParams(params string, fg *color.RGBA, hasFG *bool, bg *color.RGBA, hasBG *bool, bold *bool) {
	if params == "" {
		*fg = DefaultPenColor
		*hasFG = false
		*hasBG = false
		*bold = false
		return
	}
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		code, err := strconv.Atoi(parts[i])
		if err != nil {
			continue
		}
		switch code {
		case 0:
			*fg = DefaultPenColor
			*hasFG = false
			*hasBG = false
			*bold = false
		case 1:
			*bold = true
		case 22:
			*bold = false
		case 39:
			*fg = DefaultPenColor
			*hasFG = false
		case 49:
			*hasBG = false
		case 38:
			if i+4 < len(parts) && parts[i+1] == "2" {
				r, _ := strconv.Atoi(parts[i+2])
				g, _ := strconv.Atoi(parts[i+3])
				b, _ := strconv.Atoi(parts[i+4])
				*fg = color.RGBA{R: uint8(clampByte(r)), G: uint8(clampByte(g)), B: uint8(clampByte(b)), A: 255}
				*hasFG = true
				i += 4
			} else if i+2 < len(parts) && parts[i+1] == "5" {
				idx, _ := strconv.Atoi(parts[i+2])
				*fg = ansi256ToRGBA(uint8(clampByte(idx)))
				*hasFG = true
				i += 2
			}
		case 48:
			if i+4 < len(parts) && parts[i+1] == "2" {
				r, _ := strconv.Atoi(parts[i+2])
				g, _ := strconv.Atoi(parts[i+3])
				b, _ := strconv.Atoi(parts[i+4])
				*bg = color.RGBA{R: uint8(clampByte(r)), G: uint8(clampByte(g)), B: uint8(clampByte(b)), A: 255}
				*hasBG = true
				i += 4
			} else if i+2 < len(parts) && parts[i+1] == "5" {
				idx, _ := strconv.Atoi(parts[i+2])
				*bg = ansi256ToRGBA(uint8(clampByte(idx)))
				*hasBG = true
				i += 2
			}
		default:
			if code >= 30 && code <= 37 {
				*fg = ansi256ToRGBA(uint8(code - 30))
				*hasFG = true
			} else if code >= 90 && code <= 97 {
				*fg = ansi256ToRGBA(uint8(code - 90 + 8))
				*hasFG = true
			} else if code >= 40 && code <= 47 {
				*bg = ansi256ToRGBA(uint8(code - 40))
				*hasBG = true
			}
		}
	}
}

func clampByte(v int) int { return min(255, max(0, v)) }

func drawGeometricGlyph(img *image.RGBA, px, py, cw, ch int, r rune, fg color.RGBA) bool {
	// Braille patterns U+2800..U+28FF
	if r >= 0x2800 && r <= 0x28ff {
		bits := r - 0x2800
		dots := [8]struct {
			bit rune
			dx  int
			dy  int
		}{
			{0x01, cw / 4, ch / 8},
			{0x02, cw / 4, (ch * 3) / 8},
			{0x04, cw / 4, (ch * 5) / 8},
			{0x40, cw / 4, (ch * 7) / 8},
			{0x08, (cw * 3) / 4, ch / 8},
			{0x10, (cw * 3) / 4, (ch * 3) / 8},
			{0x20, (cw * 3) / 4, (ch * 5) / 8},
			{0x80, (cw * 3) / 4, (ch * 7) / 8},
		}
		for _, d := range dots {
			if bits&d.bit != 0 {
				fillRect(img, px+d.dx-1, py+d.dy-1, 3, 3, fg)
			}
		}
		return true
	}

	mx := px + cw/2
	my := py + ch/2

	switch r {
	case '█':
		fillRect(img, px, py, cw, ch, fg)
		return true
	case '▀':
		fillRect(img, px, py, cw, ch/2, fg)
		return true
	case '▄':
		fillRect(img, px, py+ch/2, cw, ch-ch/2, fg)
		return true
	case '▌':
		fillRect(img, px, py, cw/2, ch, fg)
		return true
	case '▐':
		fillRect(img, px+cw/2, py, cw-cw/2, ch, fg)
		return true
	case '▓':
		fillShade(img, px, py, cw, ch, fg, 0.75)
		return true
	case '▒':
		fillShade(img, px, py, cw, ch, fg, 0.50)
		return true
	case '░':
		fillShade(img, px, py, cw, ch, fg, 0.25)
		return true
	case '─', '━', '═':
		th := 2
		if r == '━' || r == '═' {
			th = 3
		}
		fillRect(img, px, my-th/2, cw, th, fg)
		return true
	case '│', '┃', '║':
		th := 2
		if r == '┃' || r == '║' {
			th = 3
		}
		fillRect(img, mx-th/2, py, th, ch, fg)
		return true
	case '╭', '┌', '┏', '╔':
		fillRect(img, mx-1, my-1, px+cw-(mx-1), 2, fg)
		fillRect(img, mx-1, my-1, 2, py+ch-(my-1), fg)
		return true
	case '╮', '┐', '┓', '╗':
		fillRect(img, px, my-1, mx+1-px, 2, fg)
		fillRect(img, mx-1, my-1, 2, py+ch-(my-1), fg)
		return true
	case '╰', '└', '┗', '╚':
		fillRect(img, mx-1, my-1, px+cw-(mx-1), 2, fg)
		fillRect(img, mx-1, py, 2, my+1-py, fg)
		return true
	case '╯', '┘', '┛', '╝':
		fillRect(img, px, my-1, mx+1-px, 2, fg)
		fillRect(img, mx-1, py, 2, my+1-py, fg)
		return true
	case '┼', '╋', '╬':
		fillRect(img, px, my-1, cw, 2, fg)
		fillRect(img, mx-1, py, 2, ch, fg)
		return true
	case '●', '◉':
		drawFilledDisc(img, mx, my, min(cw, ch)/2-1, fg)
		return true
	case '○':
		drawRingDisc(img, mx, my, min(cw, ch)/2-1, fg)
		return true
	case '◆', '★', '✦':
		rad := min(cw, ch)/2 - 1
		for dy := -rad; dy <= rad; dy++ {
			for dx := -rad; dx <= rad; dx++ {
				if absInt(dx)+absInt(dy) <= rad {
					img.SetRGBA(mx+dx, my+dy, fg)
				}
			}
		}
		return true
	}
	return false
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func fillShade(img *image.RGBA, x, y, w, h int, fg color.RGBA, alpha float64) {
	for py := y; py < y+h; py++ {
		for px := x; px < x+w; px++ {
			if !image.Pt(px, py).In(img.Bounds()) {
				continue
			}
			cur := img.RGBAAt(px, py)
			blended := color.RGBA{
				R: uint8(float64(cur.R)*(1-alpha) + float64(fg.R)*alpha),
				G: uint8(float64(cur.G)*(1-alpha) + float64(fg.G)*alpha),
				B: uint8(float64(cur.B)*(1-alpha) + float64(fg.B)*alpha),
				A: 255,
			}
			img.SetRGBA(px, py, blended)
		}
	}
}

func drawFilledDisc(img *image.RGBA, cx, cy, rad int, fg color.RGBA) {
	r2 := float64(rad*rad) + 0.5
	for dy := -rad; dy <= rad; dy++ {
		for dx := -rad; dx <= rad; dx++ {
			if float64(dx*dx+dy*dy) <= r2 && image.Pt(cx+dx, cy+dy).In(img.Bounds()) {
				img.SetRGBA(cx+dx, cy+dy, fg)
			}
		}
	}
}

func drawRingDisc(img *image.RGBA, cx, cy, rad int, fg color.RGBA) {
	for dy := -rad; dy <= rad; dy++ {
		for dx := -rad; dx <= rad; dx++ {
			d := math.Hypot(float64(dx), float64(dy))
			if math.Abs(d-float64(rad)) <= 1.1 && image.Pt(cx+dx, cy+dy).In(img.Bounds()) {
				img.SetRGBA(cx+dx, cy+dy, fg)
			}
		}
	}
}

func fillRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	r := image.Rect(x, y, x+w, y+h).Intersect(img.Bounds())
	for py := r.Min.Y; py < r.Max.Y; py++ {
		off := img.PixOffset(r.Min.X, py)
		for px := r.Min.X; px < r.Max.X; px++ {
			img.Pix[off] = c.R
			img.Pix[off+1] = c.G
			img.Pix[off+2] = c.B
			img.Pix[off+3] = 255
			off += 4
		}
	}
}

func strokeRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	fillRect(img, x, y, w, 1, c)
	fillRect(img, x, y+h-1, w, 1, c)
	fillRect(img, x, y, 1, h, c)
	fillRect(img, x+w-1, y, 1, h, c)
}

func drawMonoRune(img *image.RGBA, px, py int, r rune, fg color.RGBA, bold bool) {
	face := glyphRegFace
	if bold && glyphBoldFace != nil {
		face = glyphBoldFace
	}
	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(fg),
		Face: face,
		Dot:  fixed.P(px+1, py+glyphCellH-5),
	}
	d.DrawString(string(r))
}

func drawMonoString(img *image.RGBA, px, py int, s string, fg color.RGBA, bold bool) {
	face := glyphRegFace
	if bold && glyphBoldFace != nil {
		face = glyphBoldFace
	}
	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(fg),
		Face: face,
		Dot:  fixed.P(px, py),
	}
	d.DrawString(s)
}

// EncodePNG encodes img as PNG bytes.
func EncodePNG(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("glyphdoc: nil image")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
