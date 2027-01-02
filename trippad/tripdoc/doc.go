// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
)

// MaxShaderBytes caps incoming WGSL / .trip.json source size.
const MaxShaderBytes = 256 * 1024

// Metadata summarizes a validated Document for JSON telemetry and Experience UI.
type Metadata struct {
	Name         string             `json:"name"`
	Hash         string             `json:"hash"`
	LineCount    int                `json:"line_count"`
	Params       []Param            `json:"params"`
	Values       map[string]float32 `json:"values"`
	UnusedParams []string           `json:"unused_params,omitempty"`
}

// Document is an immutable, naga-validated trippad shader + parameter specification.
type Document struct {
	Preset       Preset
	NodeWGSL     string // Expanded WGSL passed to gpu/shader@1.wgsl
	FullWGSL     string // Complete module validated by gogpu/naga
	BodyStart    int    // 1-based start line of Preset.Shader inside FullWGSL (0 for raw full modules)
	BodyEnd      int
	Values       [MaxParams]float32
	NamedValues  map[string]float32
	UnusedParams []string
	Hash         string
	Metadata     Metadata
}

// UniformPayload encodes uniform overrides sent to gpu/shader@1.uniforms.
type UniformPayload struct {
	Params []float32 `json:"params"`
	Mouse  []float32 `json:"mouse,omitempty"`
	Time   *float32  `json:"time,omitempty"`
}

// EncodeUniformsJSON serializes params, mouse, and optional frozen/scrubbed time
// into the exact JSON wire format consumed by gpu/shader@1.uniforms.
func EncodeUniformsJSON(vals [MaxParams]float32, mouse [4]float32, timeOvr *float32) ([]byte, error) {
	payload := UniformPayload{
		Params: vals[:],
	}
	if mouse != ([4]float32{}) {
		payload.Mouse = mouse[:]
	}
	if timeOvr != nil && isFiniteF32(*timeOvr) {
		payload.Time = timeOvr
	}
	return json.Marshal(payload)
}

// nagaLineColRE matches naga's older "line N, column M" / "N:M:" text and the
// "(line:col):" locations nebula.ValidateWGSL emits from wgsl.ParseError.
var nagaLineColRE = regexp.MustCompile(`(?:line\s+(\d+)(?:,\s*column\s+(\d+))?|(?:^|\s)\(?(\d+):(\d+)\)?:)`)

// CompilePreset validates p, generates parameter accessor functions `p_<name>()`,
// wraps the centered-UV `ShadeBody` for Nebula's `gpu/shader@1`, and runs pure-Go
// gogpu/naga validation (`nebula.ValidateWGSL`) with line-mapped error snippets.
func CompilePreset(p Preset) (*Document, error) {
	if len(p.Shader) > MaxShaderBytes {
		return nil, fmt.Errorf("tripdoc: shader size (%d B) exceeds max %d B", len(p.Shader), MaxShaderBytes)
	}
	if strings.TrimSpace(p.Name) == "" {
		p.Name = "untitled"
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}

	nodeWGSL, bodyOffsetInNode := buildNodeWGSL(p)
	_, fullWGSL := nebulanodes.ExpandShaderSource(nodeWGSL)

	var bodyStart, bodyEnd int
	if bodyOffsetInNode > 0 {
		idx := strings.Index(fullWGSL, nodeWGSL)
		if idx >= 0 {
			prefixLines := strings.Count(fullWGSL[:idx], "\n")
			bodyStart = prefixLines + bodyOffsetInNode
			bodyEnd = bodyStart + strings.Count(p.Shader, "\n")
		}
	}

	if err := nebula.ValidateWGSL(fullWGSL); err != nil {
		return nil, formatShaderCompileError(p.Shader, fullWGSL, bodyStart, bodyEnd, err)
	}

	vals, named := p.ResolvedValues()
	// Normalize Preset.Values so canonical serialization carries clean explicit overrides.
	normValues := make(map[string]float32, len(p.Params))
	for _, def := range p.Params {
		normValues[def.Name] = named[def.Name]
	}
	p.Values = normValues

	unused := findUnusedParams(p.Shader, p.Params)
	rawCanon, _ := json.Marshal(p)
	sum := sha256.Sum256(rawCanon)
	hash := hex.EncodeToString(sum[:12])
	lineCount := strings.Count(strings.TrimRight(p.Shader, "\n"), "\n") + 1

	return &Document{
		Preset:       p,
		NodeWGSL:     nodeWGSL,
		FullWGSL:     fullWGSL,
		BodyStart:    bodyStart,
		BodyEnd:      bodyEnd,
		Values:       vals,
		NamedValues:  named,
		UnusedParams: unused,
		Hash:         hash,
		Metadata: Metadata{
			Name:         p.Name,
			Hash:         hash,
			LineCount:    lineCount,
			Params:       append([]Param(nil), p.Params...),
			Values:       named,
			UnusedParams: unused,
		},
	}, nil
}

func buildNodeWGSL(p Preset) (string, int) {
	trimmed := strings.TrimSpace(p.Shader)
	// Allow full standalone @fragment / @compute or explicit fn shade(...) modules too.
	if strings.Contains(trimmed, "@fragment") || strings.Contains(trimmed, "@compute") || strings.Contains(trimmed, "fn shade(") {
		var access strings.Builder
		for i, param := range p.Params {
			fmt.Fprintf(&access, "fn p_%s() -> f32 { return uni.params[%d][%d]; }\n", param.Name, i/4, i%4)
		}
		if access.Len() == 0 || strings.Contains(trimmed, "@fragment") || strings.Contains(trimmed, "@compute") {
			return p.Shader, 0
		}
		prefix := access.String()
		return prefix + p.Shader, strings.Count(prefix, "\n") + 1
	}

	var b strings.Builder
	// Expose screen-space [0,1] helper so centered-UV trippad bodies can also sample
	// ch0..ch2 and feedback textures seamlessly: sampleFeedback(frag_uv(uv)).rgb
	b.WriteString("fn frag_uv(centered_uv: vec2<f32>) -> vec2<f32> {\n")
	b.WriteString("\tlet aspect = uni.resolution.x / max(1.0, uni.resolution.y);\n")
	b.WriteString("\treturn centered_uv / (vec2<f32>(aspect, 1.0) * 2.0) + vec2<f32>(0.5, 0.5);\n")
	b.WriteString("}\n")
	for i, param := range p.Params {
		fmt.Fprintf(&b, "fn p_%s() -> f32 { return uni.params[%d][%d]; }\n", param.Name, i/4, i%4)
	}
	b.WriteString("fn trip_shade(uv: vec2<f32>) -> vec3<f32> {\n")
	bodyLineInNode := strings.Count(b.String(), "\n") + 1
	b.WriteString(p.Shader)
	if !strings.HasSuffix(p.Shader, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	b.WriteString("fn shade(in_uv: vec2<f32>) -> vec4<f32> {\n")
	b.WriteString("\tlet aspect = uni.resolution.x / max(1.0, uni.resolution.y);\n")
	b.WriteString("\tlet uv = (in_uv - vec2<f32>(0.5, 0.5)) * vec2<f32>(aspect, 1.0) * 2.0;\n")
	b.WriteString("\tlet rgb = clamp(trip_shade(uv), vec3<f32>(0.0), vec3<f32>(1.0));\n")
	b.WriteString("\treturn vec4<f32>(rgb, 1.0);\n")
	b.WriteString("}\n")
	return b.String(), bodyLineInNode
}

func findUnusedParams(body string, defs []Param) []string {
	var unused []string
	for _, d := range defs {
		call := "p_" + d.Name + "("
		if !strings.Contains(body, call) {
			unused = append(unused, d.Name)
		}
	}
	return unused
}

func formatShaderCompileError(body, fullWGSL string, bodyStart, bodyEnd int, err error) error {
	rawMsg := err.Error()
	var mappedLine, mappedCol int
	if m := nagaLineColRE.FindStringSubmatch(rawMsg); len(m) > 0 {
		lStr, cStr := m[1], m[2]
		if lStr == "" {
			lStr, cStr = m[3], m[4]
		}
		if ln, pErr := strconv.Atoi(lStr); pErr == nil && ln > 0 {
			col, _ := strconv.Atoi(cStr)
			if bodyStart > 0 && ln >= bodyStart && ln <= bodyEnd+1 {
				mappedLine = min(max(1, ln-bodyStart+1), max(1, strings.Count(body, "\n")+1))
				mappedCol = col
			}
		}
	}

	var hints []string
	if strings.Contains(body, "fn ") {
		hints = append(hints, "Hint: shade_body is already inside `fn trip_shade(uv: vec2<f32>) -> vec3<f32> { ... }`; do not declare nested `fn` blocks unless writing a full `fn shade(...)` module.")
	}
	if strings.Contains(body, "vec3(") || strings.Contains(body, "vec2(") || strings.Contains(body, "vec4(") {
		hints = append(hints, "Hint: WGSL requires explicit vector element types: use `vec3<f32>(...)` and `vec2<f32>(...)`, not GLSL `vec3(...)`.")
	}
	if strings.Contains(body, "float ") {
		hints = append(hints, "Hint: Use WGSL `let x = ...;` or `var x: f32 = ...;`, not GLSL `float x = ...;`.")
	}

	var b strings.Builder
	if mappedLine > 0 {
		if mappedCol > 0 {
			fmt.Fprintf(&b, "WGSL compile error at shade_body:%d:%d: %s", mappedLine, mappedCol, rawMsg)
		} else {
			fmt.Fprintf(&b, "WGSL compile error at shade_body:%d: %s", mappedLine, rawMsg)
		}
		b.WriteString("\n")
		b.WriteString(excerptNumberedLines(body, mappedLine, 2))
	} else {
		fmt.Fprintf(&b, "WGSL compile error: %s\n", rawMsg)
		_ = fullWGSL
		b.WriteString(excerptNumberedLines(body, 1, 6))
	}
	for _, h := range hints {
		b.WriteString("\n")
		b.WriteString(h)
	}
	return fmt.Errorf("%s", b.String())
}

func excerptNumberedLines(src string, centerLine, radius int) string {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	lo := max(1, centerLine-radius)
	hi := min(len(lines), centerLine+radius)
	var b strings.Builder
	for ln := lo; ln <= hi; ln++ {
		mark := "  "
		if ln == centerLine {
			mark = ">>"
		}
		fmt.Fprintf(&b, "%s %3d | %s\n", mark, ln, lines[ln-1])
	}
	return strings.TrimRight(b.String(), "\n")
}

// ParseCandidate extracts and parses either a `.trip.json` JSON object OR raw WGSL
// (with optional `// @name <name>` and `// @param <name> <min> <max> <step> <default>`
// header comments) from raw LLM or user text.
func ParseCandidate(raw string, fallbackName string) (Preset, error) {
	cleaned := strings.TrimSpace(stripThinkBlocks(raw))
	if cleaned == "" {
		return Preset{}, fmt.Errorf("empty shader candidate")
	}
	if fenced, ok := unwrapCodeFence(cleaned); ok {
		cleaned = strings.TrimSpace(fenced)
	}

	// 1. Check for JSON Preset object (`{"name":..., "shader":...}` or `{"shade_body":...}`).
	if strings.HasPrefix(cleaned, "{") {
		var flex struct {
			Name      string             `json:"name"`
			Shader    string             `json:"shader"`
			ShadeBody string             `json:"shade_body"`
			Params    []Param            `json:"params"`
			Values    map[string]float32 `json:"values"`
		}
		if err := json.Unmarshal([]byte(cleaned), &flex); err == nil {
			body := flex.Shader
			if strings.TrimSpace(body) == "" {
				body = flex.ShadeBody
			}
			if strings.TrimSpace(body) != "" {
				name := strings.TrimSpace(flex.Name)
				if name == "" {
					name = fallbackName
				}
				if name == "" {
					name = "shader"
				}
				return Preset{
					Name:   name,
					Shader: body,
					Params: flex.Params,
					Values: flex.Values,
				}, nil
			}
		}
	}

	// 2. Parse raw WGSL with optional `// @name` and `// @param name min max step default` directives.
	name := strings.TrimSpace(fallbackName)
	var defs []Param
	var bodyLines []string
	for _, line := range strings.Split(strings.ReplaceAll(cleaned, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "//") {
			directive := strings.TrimSpace(strings.TrimPrefix(t, "//"))
			if strings.HasPrefix(directive, "@name ") {
				if n := strings.TrimSpace(strings.TrimPrefix(directive, "@name ")); n != "" {
					name = n
				}
				continue
			}
			if strings.HasPrefix(directive, "@param ") {
				fields := strings.Fields(strings.TrimPrefix(directive, "@param "))
				if len(fields) >= 5 {
					minV, e1 := strconv.ParseFloat(fields[1], 32)
					maxV, e2 := strconv.ParseFloat(fields[2], 32)
					stepV, e3 := strconv.ParseFloat(fields[3], 32)
					defV, e4 := strconv.ParseFloat(fields[4], 32)
					if e1 == nil && e2 == nil && e3 == nil && e4 == nil {
						defs = append(defs, Param{
							Name:    fields[0],
							Min:     float32(minV),
							Max:     float32(maxV),
							Step:    float32(stepV),
							Default: float32(defV),
						})
						continue
					}
				}
			}
		}
		bodyLines = append(bodyLines, line)
	}
	if name == "" {
		name = "custom-shader"
	}
	body := strings.TrimSpace(strings.Join(bodyLines, "\n"))
	return Preset{
		Name:   name,
		Shader: body,
		Params: defs,
	}, nil
}

func stripThinkBlocks(s string) string {
	out := s
	for {
		lower := asciiLower(out)
		lo := strings.Index(lower, "<think>")
		if lo < 0 {
			break
		}
		hi := strings.Index(lower[lo:], "</think>")
		if hi < 0 {
			out = out[:lo]
			break
		}
		out = out[:lo] + out[lo+hi+len("</think>"):]
	}
	return out
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func unwrapCodeFence(s string) (string, bool) {
	idx := strings.Index(s, "```")
	if idx < 0 {
		return "", false
	}
	rest := s[idx+3:]
	nl := strings.IndexByte(rest, '\n')
	if nl < 0 {
		return "", false
	}
	rest = rest[nl+1:]
	end := strings.LastIndex(rest, "```")
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// Draft is a thread-safe mutable shader + parameter controller with bounded
// undo/redo history and optional live streaming callbacks.
type Draft struct {
	mu       sync.Mutex
	current  *Document
	undo     []*Document
	redo     []*Document
	maxHist  int
	mouse    [4]float32
	timeOvr  *float32
	onMutate func(*Document)
}

// NewDraft constructs a Draft initialized from initial (or Starter(0) if nil).
func NewDraft(initial *Preset, onMutate func(*Document)) (*Draft, error) {
	p := Starter(0)
	if initial != nil {
		p = *initial
	}
	doc, err := CompilePreset(p)
	if err != nil {
		return nil, err
	}
	return &Draft{
		current:  doc,
		maxHist:  64,
		onMutate: onMutate,
	}, nil
}

// Current returns the active immutable *Document.
func (d *Draft) Current() *Document {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.current
}

// ApplyPreset compiles and installs p, pushing the previous Document onto undo
// when the shader or parameter definitions changed.
func (d *Draft) ApplyPreset(p Preset) (*Document, bool, error) {
	doc, err := CompilePreset(p)
	if err != nil {
		return nil, false, err
	}
	d.mu.Lock()
	changed := d.current == nil || d.current.Hash != doc.Hash
	if changed && d.current != nil {
		d.undo = append(d.undo, d.current)
		if len(d.undo) > d.maxHist {
			d.undo = d.undo[len(d.undo)-d.maxHist:]
		}
		d.redo = nil
	}
	d.current = doc
	cb := d.onMutate
	d.mu.Unlock()

	if changed && cb != nil {
		cb(doc)
	}
	return doc, changed, nil
}

// SetParam updates a single named slider parameter on the active Document without
// pushing a full shader undo revision.
func (d *Draft) SetParam(name string, val float32) (*Document, float32, error) {
	if !isFiniteF32(val) {
		return nil, 0, fmt.Errorf("parameter value must be finite")
	}
	d.mu.Lock()
	cur := d.current
	idx := -1
	var def Param
	for i, p := range cur.Preset.Params {
		if p.Name == name {
			idx = i
			def = p
			break
		}
	}
	if idx < 0 {
		d.mu.Unlock()
		return nil, 0, fmt.Errorf("unknown parameter %q", name)
	}
	clamped := max(def.Min, min(def.Max, val))
	nextPreset := clonePreset(cur.Preset)
	if nextPreset.Values == nil {
		nextPreset.Values = make(map[string]float32, len(nextPreset.Params))
	}
	nextPreset.Values[name] = clamped

	nextDoc := cloneDocWithValues(cur, nextPreset)
	d.current = nextDoc
	cb := d.onMutate
	d.mu.Unlock()

	if cb != nil {
		cb(nextDoc)
	}
	return nextDoc, clamped, nil
}

// Randomize snaps all active parameters to random values within their [Min, Max] step grid.
func (d *Draft) Randomize() *Document {
	d.mu.Lock()
	cur := d.current
	nextPreset := clonePreset(cur.Preset)
	nextPreset.Values = RandomizeValues(nextPreset.Params, nil)
	nextDoc := cloneDocWithValues(cur, nextPreset)
	d.current = nextDoc
	cb := d.onMutate
	d.mu.Unlock()

	if cb != nil {
		cb(nextDoc)
	}
	return nextDoc
}

// SetMouse updates the live normalized/pixel mouse uniform vector.
func (d *Draft) SetMouse(mouse [4]float32) {
	d.mu.Lock()
	d.mouse = mouse
	d.mu.Unlock()
}

// SetFrozenTime sets or clears an explicit animation time override (for pause/scrub).
func (d *Draft) SetFrozenTime(t *float32) {
	d.mu.Lock()
	if t == nil {
		d.timeOvr = nil
	} else {
		v := *t
		d.timeOvr = &v
	}
	d.mu.Unlock()
}

// UniformsJSON encodes the current parameter values, mouse state, and optional frozen time.
func (d *Draft) UniformsJSON() ([]byte, error) {
	d.mu.Lock()
	vals := d.current.Values
	mouse := d.mouse
	var tOvr *float32
	if d.timeOvr != nil {
		v := *d.timeOvr
		tOvr = &v
	}
	d.mu.Unlock()
	return EncodeUniformsJSON(vals, mouse, tOvr)
}

// Undo restores the previous shader Document if available.
func (d *Draft) Undo() (*Document, bool) {
	d.mu.Lock()
	if len(d.undo) == 0 {
		cur := d.current
		d.mu.Unlock()
		return cur, false
	}
	prev := d.undo[len(d.undo)-1]
	d.undo = d.undo[:len(d.undo)-1]
	d.redo = append(d.redo, d.current)
	d.current = prev
	cb := d.onMutate
	d.mu.Unlock()
	if cb != nil {
		cb(prev)
	}
	return prev, true
}

// Redo reapplies a previously undone shader Document if available.
func (d *Draft) Redo() (*Document, bool) {
	d.mu.Lock()
	if len(d.redo) == 0 {
		cur := d.current
		d.mu.Unlock()
		return cur, false
	}
	next := d.redo[len(d.redo)-1]
	d.redo = d.redo[:len(d.redo)-1]
	d.undo = append(d.undo, d.current)
	d.current = next
	cb := d.onMutate
	d.mu.Unlock()
	if cb != nil {
		cb(next)
	}
	return next, true
}

// HistoryDepths returns (undoDepth, redoDepth).
func (d *Draft) HistoryDepths() (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.undo), len(d.redo)
}

func clonePreset(p Preset) Preset {
	vals := make(map[string]float32, len(p.Values))
	for k, v := range p.Values {
		vals[k] = v
	}
	return Preset{
		Name:   p.Name,
		Shader: p.Shader,
		Params: append([]Param(nil), p.Params...),
		Values: vals,
	}
}

func cloneDocWithValues(base *Document, nextPreset Preset) *Document {
	vals, named := nextPreset.ResolvedValues()
	rawCanon, _ := json.Marshal(nextPreset)
	sum := sha256.Sum256(rawCanon)
	hash := hex.EncodeToString(sum[:12])
	cp := *base
	cp.Preset = nextPreset
	cp.Values = vals
	cp.NamedValues = named
	cp.Hash = hash
	cp.Metadata.Hash = hash
	cp.Metadata.Values = named
	return &cp
}
