// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/NimbleMarkets/ntcharts/v2/canvas"
	"github.com/NimbleMarkets/ntcharts/v2/canvas/graph"
)

// MaxScriptBytes bounds incoming glyph scripts or JSON responses.
const MaxScriptBytes = 256 * 1024

// Preset is the portable glyph art document format, backward-compatible with
// fantasy-apps/cmd/glyphpad's `{"canvas":"...","description":"..."}` JSON object.
type Preset struct {
	Name        string `json:"name,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	Canvas      string `json:"canvas"`
	Description string `json:"description,omitempty"`
}

// Metadata summarizes a validated Document for JSON telemetry and Experience UI.
type Metadata struct {
	Name         string   `json:"name"`
	Hash         string   `json:"hash"`
	Width        int      `json:"width"`
	Height       int      `json:"height"`
	CommandCount int      `json:"command_count"`
	DrawOpsCount int      `json:"draw_ops_count"`
	ActiveCells  int      `json:"active_cells"`
	OutOfBounds  int      `json:"out_of_bounds"`
	ColorsUsed   []string `json:"colors_used,omitempty"`
	Description  string   `json:"description,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// Command represents one parsed line in a `.glyph` script.
type Command struct {
	LineNo int
	Raw    string
	Op     string
	Nums   []int
	Arg    string
}

// Document is an immutable, validated glyph canvas program + rendered final CellGrid.
type Document struct {
	Preset   Preset
	Width    int
	Height   int
	Lines    []string
	Commands []Command
	Grid     *CellGrid
	ANSI     string
	Hash     string
	Metadata Metadata
}

// RenderStep executes up to `step` parsed commands (`step < 0` or `step >= len(Commands)`
// executes all commands) onto a fresh CellGrid for stroke-by-stroke debugging.
func (d *Document) RenderStep(step int) *CellGrid {
	if d == nil {
		return NewGrid(DefaultWidth, DefaultHeight)
	}
	if step < 0 || step >= len(d.Commands) {
		return d.Grid.Clone()
	}
	g, _, _ := executeCommands(d.Width, d.Height, d.Commands[:step])
	return g
}

// StreamParser incrementally extracts `canvas`, `description`, and `<think>` text
// from a streaming LLM response (supporting both `{"canvas":"...","description":"..."}`
// JSON and raw line-oriented `.glyph` scripts).
type StreamParser struct {
	raw strings.Builder
}

// NewStreamParser returns an empty StreamParser.
func NewStreamParser() *StreamParser { return &StreamParser{} }

// Reset clears accumulated stream bytes.
func (p *StreamParser) Reset() { p.raw.Reset() }

// Feed appends delta to the stream buffer.
func (p *StreamParser) Feed(delta string) { p.raw.WriteString(delta) }

// Snapshot returns the currently extracted (canvasScript, description, thinkText).
func (p *StreamParser) Snapshot() (canvasScript, desc, think string) {
	full := p.raw.String()
	body, thinkText := splitThinkBlocks(full)
	cand, err := ParseCandidate(body, "")
	if err == nil && strings.TrimSpace(cand.Canvas) != "" {
		return cand.Canvas, cand.Description, thinkText
	}
	// Incremental partial JSON `{"canvas":"...` extraction while tokens are still streaming.
	if partialCanvas, partialDesc, ok := extractPartialGlyphJSON(body); ok {
		return partialCanvas, partialDesc, thinkText
	}
	return "", "", thinkText
}

func splitThinkBlocks(s string) (rest, think string) {
	var th strings.Builder
	cur := s
	for {
		openIdx := strings.Index(cur, "<think>")
		if openIdx < 0 {
			break
		}
		closeIdx := strings.Index(cur[openIdx+7:], "</think>")
		if closeIdx < 0 {
			th.WriteString(cur[openIdx+7:])
			cur = cur[:openIdx]
			break
		}
		th.WriteString(cur[openIdx+7 : openIdx+7+closeIdx])
		th.WriteByte('\n')
		cur = cur[:openIdx] + cur[openIdx+7+closeIdx+8:]
	}
	return strings.TrimSpace(cur), strings.TrimSpace(th.String())
}

func extractPartialGlyphJSON(s string) (canvasOut, descOut string, ok bool) {
	idx := strings.Index(s, `"canvas"`)
	if idx < 0 {
		return "", "", false
	}
	rem := s[idx+len(`"canvas"`):]
	colon := strings.IndexByte(rem, ':')
	if colon < 0 {
		return "", "", false
	}
	rem = strings.TrimLeft(rem[colon+1:], " \t\r\n")
	if len(rem) == 0 || rem[0] != '"' {
		return "", "", false
	}
	canvasVal, after, _ := scanPartialJSONString(rem[1:])
	if dIdx := strings.Index(after, `"description"`); dIdx >= 0 {
		dRem := after[dIdx+len(`"description"`):]
		if dc := strings.IndexByte(dRem, ':'); dc >= 0 {
			dRem = strings.TrimLeft(dRem[dc+1:], " \t\r\n")
			if len(dRem) > 0 && dRem[0] == '"' {
				descOut, _, _ = scanPartialJSONString(dRem[1:])
			}
		}
	}
	return canvasVal, descOut, true
}

func scanPartialJSONString(s string) (decoded, remainder string, closed bool) {
	var out strings.Builder
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			switch c {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case 'r':
			case '"', '\\', '/':
				out.WriteByte(c)
			case 'u':
				if i+4 < len(s) {
					if code, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
						out.WriteRune(rune(code))
						i += 4
						continue
					}
				}
				out.WriteByte('u')
			default:
				out.WriteByte(c)
			}
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			return out.String(), s[i+1:], true
		}
		out.WriteByte(c)
	}
	return out.String(), "", false
}

// ParseCandidate extracts a Preset from either a JSON `{"canvas":"...","description":"..."}`
// response, markdown code fences, or a raw line-oriented `.glyph` script.
func ParseCandidate(raw string, defaultName string) (Preset, error) {
	if len(raw) > MaxScriptBytes {
		return Preset{}, fmt.Errorf("glyphdoc: input exceeds max %d bytes", MaxScriptBytes)
	}
	cleaned, _ := splitThinkBlocks(raw)
	cleaned = stripCodeFences(cleaned)
	if strings.TrimSpace(cleaned) == "" {
		return Preset{}, fmt.Errorf("glyphdoc: empty response (expected JSON {\"canvas\":\"...\",\"description\":\"...\"} or glyph drawing commands)")
	}

	// 1. Try full JSON object (or JSON object embedded in prose).
	if start := strings.IndexByte(cleaned, '{'); start >= 0 {
		if end := strings.LastIndexByte(cleaned, '}'); end > start {
			var p Preset
			if err := json.Unmarshal([]byte(cleaned[start:end+1]), &p); err == nil && strings.TrimSpace(p.Canvas) != "" {
				if p.Name == "" {
					p.Name = defaultName
				}
				return p, nil
			}
		}
	}

	// 2. Try partial JSON extraction (e.g. truncated closing brace).
	if cv, desc, ok := extractPartialGlyphJSON(cleaned); ok && strings.TrimSpace(cv) != "" {
		return Preset{
			Name:        defaultName,
			Canvas:      cv,
			Description: desc,
		}, nil
	}

	// 3. Raw line-oriented `.glyph` script (`; @name ...`, `; @desc ...`, plus ops).
	var name, desc string
	var bodyLines []string
	for _, line := range strings.Split(strings.ReplaceAll(cleaned, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "; @name ") {
			name = strings.TrimSpace(strings.TrimPrefix(trimmed, "; @name "))
			continue
		}
		if strings.HasPrefix(trimmed, "; @desc ") {
			desc = strings.TrimSpace(strings.TrimPrefix(trimmed, "; @desc "))
			continue
		}
		bodyLines = append(bodyLines, line)
	}
	if name == "" {
		name = defaultName
	}
	return Preset{
		Name:        name,
		Canvas:      strings.Join(bodyLines, "\n"),
		Description: desc,
	}, nil
}

func stripCodeFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return strings.Trim(s, "`")
	}
	body := s[nl+1:]
	if end := strings.LastIndex(body, "```"); end >= 0 {
		body = body[:end]
	}
	return strings.TrimSpace(body)
}

// Compile parses, validates, and executes raw (JSON or `.glyph` commands) onto a
// width x height CellGrid, returning line-mapped diagnostics when malformed or blank.
func Compile(raw string, width, height int) (*Document, error) {
	cand, err := ParseCandidate(raw, "untitled")
	if err != nil {
		return nil, err
	}
	if width > 0 {
		cand.Width = width
	}
	if height > 0 {
		cand.Height = height
	}
	return CompilePreset(cand)
}

// CompilePreset validates and executes p onto a CellGrid.
func CompilePreset(p Preset) (*Document, error) {
	w := p.Width
	if w <= 0 {
		w = DefaultWidth
	}
	w = min(MaxWidth, max(8, w))

	h := p.Height
	if h <= 0 {
		h = DefaultHeight
	}
	h = min(MaxHeight, max(4, h))

	p.Width = w
	p.Height = h
	if strings.TrimSpace(p.Name) == "" {
		p.Name = "untitled"
	}

	normalized := strings.ReplaceAll(p.Canvas, "\r\n", "\n")
	rawLines := strings.Split(strings.TrimRight(normalized, "\n"), "\n")

	var (
		cmds       []Command
		parseErrs  []string
		drawOpSeen int
		colorsSeen []string
	)

	for idx, rawLine := range rawLines {
		lineNo := idx + 1
		stripped := stripComment(rawLine)
		if strings.TrimSpace(stripped) == "" {
			continue
		}
		cmd, isDraw, colHex, cErr := parseCommandLine(lineNo, rawLine, stripped)
		if cErr != nil {
			parseErrs = append(parseErrs, cErr.Error())
			continue
		}
		cmds = append(cmds, cmd)
		if isDraw {
			drawOpSeen++
		}
		if colHex != "" && !slices.Contains(colorsSeen, colHex) {
			colorsSeen = append(colorsSeen, colHex)
		}
	}

	if len(cmds) == 0 || drawOpSeen == 0 {
		if len(parseErrs) > 0 {
			return nil, fmt.Errorf("glyphdoc: invalid glyph commands for %dx%d canvas:\n  %s",
				w, h, strings.Join(parseErrs, "\n  "))
		}
		return nil, fmt.Errorf("glyphdoc: no drawing commands found (canvas is %dx%d; emit commands such as `color cyan`, `box 2 1 %d %d`, `htext 6 3 hello`, `circle %d %d 5 ●`)",
			w, h, max(4, w-4), max(3, h-2), w/2, h/2)
	}

	// Surface syntax errors when >50% of lines were malformed so the repair loop fixes broken syntax,
	// while tolerating minor occasional typos on otherwise rich drawings (matching original glyphpad).
	if len(parseErrs) > 0 && len(parseErrs) >= drawOpSeen {
		return nil, fmt.Errorf("glyphdoc: %d malformed command(s) on %dx%d canvas:\n  %s",
			len(parseErrs), w, h, strings.Join(parseErrs[:min(6, len(parseErrs))], "\n  "))
	}

	grid, appliedOps, oobOps := executeCommands(w, h, cmds)
	active := grid.ActiveCount()
	if appliedOps == 0 || active == 0 {
		return nil, fmt.Errorf(
			"glyphdoc: 0 cells landed inside %dx%d canvas bounds (valid X is 0..%d, valid Y is 0..%d; %d command(s) were out of bounds)",
			w, h, w-1, h-1, oobOps,
		)
	}

	canonLines := make([]string, len(cmds))
	for i, c := range cmds {
		canonLines[i] = strings.TrimRight(c.Raw, " \t")
	}
	p.Canvas = strings.Join(canonLines, "\n")

	ansiStr := grid.RenderANSI()
	sum := sha256.Sum256([]byte(fmt.Sprintf("%dx%d\n%s\n---\n%s", w, h, p.Description, p.Canvas)))
	hash := hex.EncodeToString(sum[:8])

	meta := Metadata{
		Name:         p.Name,
		Hash:         hash,
		Width:        w,
		Height:       h,
		CommandCount: len(cmds),
		DrawOpsCount: drawOpSeen,
		ActiveCells:  active,
		OutOfBounds:  oobOps,
		ColorsUsed:   colorsSeen,
		Description:  p.Description,
		Warnings:     parseErrs,
	}

	return &Document{
		Preset:   p,
		Width:    w,
		Height:   h,
		Lines:    canonLines,
		Commands: cmds,
		Grid:     grid,
		ANSI:     ansiStr,
		Hash:     hash,
		Metadata: meta,
	}, nil
}

func parseCommandLine(lineNo int, rawLine, stripped string) (cmd Command, isDraw bool, colHex string, err error) {
	opTok, rest := cutField(stripped)
	op := strings.ToLower(opTok)
	cmd = Command{LineNo: lineNo, Raw: rawLine, Op: op}

	switch op {
	case "color":
		tok, _ := cutField(rest)
		tok = strings.ToLower(strings.Trim(tok, `"'`))
		if tok == "" {
			return cmd, false, "", fmt.Errorf("line %d: `color` requires NAME or #rrggbb", lineNo)
		}
		if tok == "default" || tok == "reset" || tok == "none" {
			cmd.Arg = "reset"
			return cmd, false, "", nil
		}
		c, ok := ParseColor(tok)
		if !ok {
			return cmd, false, "", fmt.Errorf("line %d: unknown color %q (use cyan, gold, magenta, green, red, white, or #rrggbb)", lineNo, tok)
		}
		hexStr := FormatHex(c)
		cmd.Arg = hexStr
		return cmd, false, hexStr, nil

	case "bg":
		tok, _ := cutField(rest)
		tok = strings.ToLower(strings.Trim(tok, `"'`))
		if tok == "" || tok == "default" || tok == "reset" || tok == "none" || tok == "clear" {
			cmd.Arg = "none"
			return cmd, false, "", nil
		}
		c, ok := ParseColor(tok)
		if !ok {
			return cmd, false, "", fmt.Errorf("line %d: unknown bg color %q", lineNo, tok)
		}
		hexStr := FormatHex(c)
		cmd.Arg = hexStr
		return cmd, false, hexStr, nil

	case "clear":
		return cmd, false, "", nil

	case "poke", "htext", "vtext":
		nums, rem, ok := cutInts(rest, 2)
		g := cleanGlyph(rem)
		if !ok || g == "" {
			return cmd, false, "", fmt.Errorf("line %d: `%s` expects `X Y TEXT`, got %q", lineNo, op, stripped)
		}
		cmd.Nums = nums
		cmd.Arg = g
		return cmd, true, "", nil

	case "circle", "disc":
		nums, rem, ok := cutInts(rest, 3)
		if !ok || nums[2] < 0 {
			return cmd, false, "", fmt.Errorf("line %d: `%s` expects `X Y R [G]`, got %q", lineNo, op, stripped)
		}
		def := "●"
		if op == "disc" {
			def = "█"
		}
		cmd.Nums = nums
		cmd.Arg = glyphOr(rem, def)
		return cmd, true, "", nil

	case "ctext":
		nums, rem, ok := cutInts(rest, 3)
		g := cleanGlyph(rem)
		if !ok || nums[2] < 1 || g == "" {
			return cmd, false, "", fmt.Errorf("line %d: `ctext` expects `X Y R TEXT` (R >= 1), got %q", lineNo, stripped)
		}
		cmd.Nums = nums
		cmd.Arg = g
		return cmd, true, "", nil

	case "bcircle":
		nums, _, ok := cutInts(rest, 3)
		if !ok || nums[2] < 1 {
			return cmd, false, "", fmt.Errorf("line %d: `bcircle` expects `X Y R`, got %q", lineNo, stripped)
		}
		cmd.Nums = nums
		return cmd, true, "", nil

	case "line", "rect", "fill":
		nums, rem, ok := cutInts(rest, 4)
		if !ok {
			return cmd, false, "", fmt.Errorf("line %d: `%s` expects 4 integers + optional glyph, got %q", lineNo, op, stripped)
		}
		cmd.Nums = nums
		cmd.Arg = glyphOr(rem, "█")
		return cmd, true, "", nil

	case "ltext":
		nums, rem, ok := cutInts(rest, 4)
		g := cleanGlyph(rem)
		if !ok || g == "" {
			return cmd, false, "", fmt.Errorf("line %d: `ltext` expects `X1 Y1 X2 Y2 TEXT`, got %q", lineNo, stripped)
		}
		cmd.Nums = nums
		cmd.Arg = g
		return cmd, true, "", nil

	case "bline":
		nums, _, ok := cutInts(rest, 4)
		if !ok {
			return cmd, false, "", fmt.Errorf("line %d: `bline` expects `X1 Y1 X2 Y2`, got %q", lineNo, stripped)
		}
		cmd.Nums = nums
		return cmd, true, "", nil

	case "box":
		nums, rem, ok := cutInts(rest, 4)
		if !ok {
			return cmd, false, "", fmt.Errorf("line %d: `box` expects `X Y W H [style]`, got %q", lineNo, stripped)
		}
		styleTok, _ := cutField(rem)
		cmd.Nums = nums
		cmd.Arg = strings.ToLower(strings.Trim(styleTok, `"'`))
		return cmd, true, "", nil

	default:
		return cmd, false, "", fmt.Errorf("line %d: unknown glyph command %q (valid: color, bg, clear, poke, htext, vtext, ltext, ctext, line, bline, box, rect, fill, circle, bcircle, disc)", lineNo, opTok)
	}
}

func executeCommands(w, h int, cmds []Command) (grid *CellGrid, appliedOps, oobOps int) {
	grid = NewGrid(w, h)
	fg := DefaultPenColor
	hasFG := true
	var bg color.RGBA
	hasBG := false

	for _, cmd := range cmds {
		switch cmd.Op {
		case "color":
			if cmd.Arg == "reset" {
				fg = DefaultPenColor
				hasFG = true
			} else if c, ok := ParseColor(cmd.Arg); ok {
				fg = c
				hasFG = true
			}

		case "bg":
			if cmd.Arg == "none" {
				hasBG = false
			} else if c, ok := ParseColor(cmd.Arg); ok {
				bg = c
				hasBG = true
			}

		case "clear":
			grid.Clear()

		case "poke", "htext":
			if grid.SetString(cmd.Nums[0], cmd.Nums[1], cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "vtext":
			drew := false
			for i, r := range []rune(cmd.Arg) {
				if grid.SetRune(cmd.Nums[0], cmd.Nums[1]+i, r, fg, hasFG, bg, hasBG) {
					drew = true
				}
			}
			if drew {
				appliedOps++
			} else {
				oobOps++
			}

		case "ltext":
			if drawTextAlongLine(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], cmd.Nums[3], cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "ctext":
			if drawTextAroundCircle(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "line":
			pts := graph.GetLinePoints(canvas.Point{X: cmd.Nums[0], Y: cmd.Nums[1]}, canvas.Point{X: cmd.Nums[2], Y: cmd.Nums[3]})
			if stampPoints(grid, pts, cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "bline":
			if drawBrailleLine(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], cmd.Nums[3], fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "circle":
			pts := graph.GetCirclePoints(canvas.Point{X: cmd.Nums[0], Y: cmd.Nums[1]}, cmd.Nums[2])
			if stampPoints(grid, pts, cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "bcircle":
			if drawBrailleCircle(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "disc":
			pts := graph.GetFullCirclePoints(canvas.Point{X: cmd.Nums[0], Y: cmd.Nums[1]}, cmd.Nums[2])
			if stampPoints(grid, pts, cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "box":
			if drawStyledBox(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], cmd.Nums[3], cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "rect":
			if drawGlyphRect(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], cmd.Nums[3], cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}

		case "fill":
			if drawGlyphFill(grid, cmd.Nums[0], cmd.Nums[1], cmd.Nums[2], cmd.Nums[3], cmd.Arg, fg, hasFG, bg, hasBG) {
				appliedOps++
			} else {
				oobOps++
			}
		}
	}
	return grid, appliedOps, oobOps
}

func stampPoints(g *CellGrid, pts []canvas.Point, glyph string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	drew := false
	for _, p := range pts {
		if g.SetString(p.X, p.Y, glyph, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	return drew
}

func drawTextAlongLine(g *CellGrid, x1, y1, x2, y2 int, text string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	runes := []rune(text)
	if len(runes) == 0 {
		return false
	}
	if len(runes) == 1 {
		return g.SetRune(x1, y1, runes[0], fg, hasFG, bg, hasBG)
	}
	drew := false
	denom := float64(len(runes) - 1)
	for i, r := range runes {
		t := float64(i) / denom
		px := int(math.Round(float64(x1) + t*float64(x2-x1)))
		py := int(math.Round(float64(y1) + t*float64(y2-y1)))
		if g.SetRune(px, py, r, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	return drew
}

func drawTextAroundCircle(g *CellGrid, cx, cy, rad int, text string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	runes := []rune(text)
	if len(runes) == 0 || rad < 1 {
		return false
	}
	drew := false
	// Start at 12 o'clock (-pi/2) and step clockwise around radius `rad`.
	step := (2.0 * math.Pi) / float64(max(len(runes), 8))
	if len(runes) > 8 {
		step = (2.0 * math.Pi) / float64(len(runes))
	}
	startAngle := -math.Pi/2.0 - step*float64(len(runes)-1)*0.5
	if len(runes) >= 8 {
		startAngle = -math.Pi / 2.0
	}
	for i, r := range runes {
		ang := startAngle + float64(i)*step
		px := cx + int(math.Round(float64(rad)*math.Cos(ang)))
		py := cy + int(math.Round(float64(rad)*math.Sin(ang)))
		if g.SetRune(px, py, r, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	return drew
}

func drawBrailleLine(g *CellGrid, x1, y1, x2, y2 int, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	sx1, sy1 := x1*2+1, y1*4+2
	sx2, sy2 := x2*2+1, y2*4+2
	pts := graph.GetLinePoints(canvas.Point{X: sx1, Y: sy1}, canvas.Point{X: sx2, Y: sy2})
	drew := false
	for _, p := range pts {
		if g.SetBrailleDot(p.X, p.Y, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	return drew
}

func drawBrailleCircle(g *CellGrid, cx, cy, rad int, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if rad < 1 {
		return false
	}
	scx, scy := cx*2+1, cy*4+2
	rx, ry := rad*2, rad*4
	steps := max(48, rad*24)
	drew := false
	for i := range steps {
		ang := (2.0 * math.Pi * float64(i)) / float64(steps)
		sx := scx + int(math.Round(float64(rx)*math.Cos(ang)))
		sy := scy + int(math.Round(float64(ry)*math.Sin(ang)))
		if g.SetBrailleDot(sx, sy, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	return drew
}

func drawStyledBox(g *CellGrid, x, y, w, h int, styleName string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if w < 2 || h < 2 {
		return false
	}
	tl, tr, bl, br, hz, vt := '╭', '╮', '╰', '╯', '─', '│'
	switch styleName {
	case "single", "sharp":
		tl, tr, bl, br, hz, vt = '┌', '┐', '└', '┘', '─', '│'
	case "double":
		tl, tr, bl, br, hz, vt = '╔', '╗', '╚', '╝', '═', '║'
	case "heavy", "bold":
		tl, tr, bl, br, hz, vt = '┏', '┓', '┗', '┛', '━', '┃'
	}
	x2, y2 := x+w-1, y+h-1
	drew := false
	put := func(px, py int, r rune) {
		if g.SetRune(px, py, r, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	put(x, y, tl)
	put(x2, y, tr)
	put(x, y2, bl)
	put(x2, y2, br)
	for i := x + 1; i < x2; i++ {
		put(i, y, hz)
		put(i, y2, hz)
	}
	for j := y + 1; j < y2; j++ {
		put(x, j, vt)
		put(x2, j, vt)
	}
	return drew
}

func drawGlyphRect(g *CellGrid, x, y, w, h int, glyph string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if w < 1 || h < 1 {
		return false
	}
	x2, y2 := x+w-1, y+h-1
	drew := false
	put := func(px, py int) {
		if g.SetString(px, py, glyph, fg, hasFG, bg, hasBG) {
			drew = true
		}
	}
	for i := x; i <= x2; i++ {
		put(i, y)
		put(i, y2)
	}
	for j := y + 1; j < y2; j++ {
		put(x, j)
		put(x2, j)
	}
	return drew
}

func drawGlyphFill(g *CellGrid, x, y, w, h int, glyph string, fg color.RGBA, hasFG bool, bg color.RGBA, hasBG bool) bool {
	if w < 1 || h < 1 {
		return false
	}
	drew := false
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			if g.SetString(i, j, glyph, fg, hasFG, bg, hasBG) {
				drew = true
			}
		}
	}
	return drew
}

func stripComment(s string) string {
	if i := strings.IndexByte(s, ';'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimRight(s, " \t\r")
}

func cutField(s string) (token, rest string) {
	s = strings.TrimLeft(s, " \t")
	i := strings.IndexAny(s, " \t")
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimLeft(s[i:], " \t")
}

func cutInts(s string, n int) (vals []int, rest string, ok bool) {
	vals = make([]int, n)
	for i := range n {
		var tok string
		tok, s = cutField(s)
		v, err := strconv.Atoi(tok)
		if err != nil {
			return nil, "", false
		}
		vals[i] = v
	}
	return vals, s, true
}

func cleanGlyph(s string) string { return strings.Trim(strings.TrimSpace(s), `"`) }

func glyphOr(r, def string) string {
	if g := cleanGlyph(r); g != "" {
		return g
	}
	return def
}

// GlyphFilename appends `.glyph.json` unless path already ends in `.glyph` or `.glyph.json`.
func GlyphFilename(path string) string {
	if strings.HasSuffix(path, ".glyph") || strings.HasSuffix(path, ".glyph.json") {
		return path
	}
	return path + ".glyph.json"
}

// SavePreset writes p as either `.glyph` (when path ends in `.glyph`) or formatted `.glyph.json`.
func SavePreset(path string, p Preset) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("filename is required")
	}
	path = GlyphFilename(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var payload []byte
	if strings.HasSuffix(path, ".glyph") {
		var sb strings.Builder
		if p.Name != "" {
			fmt.Fprintf(&sb, "; @name %s\n", p.Name)
		}
		if p.Description != "" {
			fmt.Fprintf(&sb, "; @desc %s\n", strings.ReplaceAll(p.Description, "\n", " "))
		}
		sb.WriteString(strings.TrimRight(p.Canvas, "\n"))
		sb.WriteByte('\n')
		payload = []byte(sb.String())
	} else {
		raw, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return err
		}
		payload = append(raw, '\n')
	}
	return os.WriteFile(path, payload, 0o644)
}

// LoadPreset loads a `.glyph.json` or `.glyph` file from disk.
func LoadPreset(path string) (Preset, error) {
	target := path
	if _, err := os.Stat(target); err != nil {
		target = GlyphFilename(path)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return Preset{}, err
	}
	base := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(target), ".glyph.json"), ".glyph")
	return ParseCandidate(string(raw), base)
}

// Draft manages mutable glyph canvas state with bounded undo/redo history and
// stroke-by-stroke step debugging for live Fantasy tool calls and Experience UI.
type Draft struct {
	mu       sync.Mutex
	cur      *Document
	step     int // -1 = full canvas; 0..len(Commands) = stepped prefix
	undo     []*Document
	redo     []*Document
	maxHist  int
	onMutate func(*Document)
}

// NewDraft initializes a Draft from an initial Preset.
func NewDraft(initial Preset, onMutate func(*Document)) (*Draft, error) {
	doc, err := CompilePreset(initial)
	if err != nil {
		return nil, err
	}
	return &Draft{
		cur:      doc,
		step:     -1,
		maxHist:  64,
		onMutate: onMutate,
	}, nil
}

// Current returns the active validated *Document.
func (d *Draft) Current() *Document {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cur
}

// Step returns the active step cursor (-1 = live full canvas).
func (d *Draft) Step() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.step
}

// SetStep sets the step cursor (-1 for full canvas, or 0..CommandCount).
func (d *Draft) SetStep(step int) (*CellGrid, int) {
	d.mu.Lock()
	total := len(d.cur.Commands)
	if step < 0 || step >= total {
		d.step = -1
	} else {
		d.step = step
	}
	curStep := d.step
	doc := d.cur
	d.mu.Unlock()
	return doc.RenderStep(curStep), curStep
}

// HistoryDepths returns (undoDepth, redoDepth).
func (d *Draft) HistoryDepths() (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.undo), len(d.redo)
}

// ApplyPreset compiles cand and pushes the previous Document onto the undo stack.
func (d *Draft) ApplyPreset(cand Preset) (*Document, error) {
	d.mu.Lock()
	if cand.Width <= 0 {
		cand.Width = d.cur.Width
	}
	if cand.Height <= 0 {
		cand.Height = d.cur.Height
	}
	if cand.Name == "" {
		cand.Name = d.cur.Preset.Name
	}
	if cand.Description == "" {
		cand.Description = d.cur.Preset.Description
	}
	d.mu.Unlock()

	doc, err := CompilePreset(cand)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	if doc.Hash != d.cur.Hash {
		d.undo = append(d.undo, d.cur)
		if len(d.undo) > d.maxHist {
			d.undo = d.undo[len(d.undo)-d.maxHist:]
		}
		d.redo = nil
		d.cur = doc
	}
	d.step = -1
	cb := d.onMutate
	d.mu.Unlock()

	if cb != nil {
		cb(doc)
	}
	return doc, nil
}

// AppendCommands appends additional `.glyph` lines to the current canvas and validates.
func (d *Draft) AppendCommands(lines string) (*Document, error) {
	cur := d.Current()
	combined := strings.TrimRight(cur.Preset.Canvas, "\n") + "\n" + strings.TrimSpace(lines)
	next := cur.Preset
	next.Canvas = combined
	return d.ApplyPreset(next)
}

// SetDescription updates the artist description on the current Preset.
func (d *Draft) SetDescription(desc string) *Document {
	d.mu.Lock()
	next := d.cur.Preset
	next.Description = strings.TrimSpace(desc)
	doc, err := CompilePreset(next)
	if err == nil {
		d.cur = doc
	}
	out := d.cur
	cb := d.onMutate
	d.mu.Unlock()
	if cb != nil {
		cb(out)
	}
	return out
}

// Undo reverts to the previous validated Document.
func (d *Draft) Undo() (*Document, bool) {
	d.mu.Lock()
	if len(d.undo) == 0 {
		d.mu.Unlock()
		return d.cur, false
	}
	prev := d.undo[len(d.undo)-1]
	d.undo = d.undo[:len(d.undo)-1]
	d.redo = append(d.redo, d.cur)
	d.cur = prev
	d.step = -1
	cb := d.onMutate
	d.mu.Unlock()
	if cb != nil {
		cb(prev)
	}
	return prev, true
}

// Redo re-applies a previously undone Document.
func (d *Draft) Redo() (*Document, bool) {
	d.mu.Lock()
	if len(d.redo) == 0 {
		d.mu.Unlock()
		return d.cur, false
	}
	next := d.redo[len(d.redo)-1]
	d.redo = d.redo[:len(d.redo)-1]
	d.undo = append(d.undo, d.cur)
	d.cur = next
	d.step = -1
	cb := d.onMutate
	d.mu.Unlock()
	if cb != nil {
		cb(next)
	}
	return next, true
}
