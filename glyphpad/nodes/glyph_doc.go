// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/glyphpad/glyphdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// GlyphDocID identifies the stateful glyph script validator, step debugger, and undo/redo node.
var GlyphDocID = nodegraph.MustParseTypeID("transform/glyph-doc@1")

// GlyphControlsCommand is accepted on transform/glyph-doc@1.controls for live
// stroke-by-stroke step scrubbing (-1 = full canvas, 0..N = prefix) without LLM re-runs.
type GlyphControlsCommand struct {
	Step *int `json:"step,omitempty"`
}

// GlyphDocMetaPayload is emitted on transform/glyph-doc@1.meta.
type GlyphDocMetaPayload struct {
	Valid     bool              `json:"valid"`
	Revision  uint64            `json:"revision"`
	Step      int               `json:"step"`
	UndoDepth int               `json:"undo_depth"`
	RedoDepth int               `json:"redo_depth"`
	Metadata  glyphdoc.Metadata `json:"metadata"`
	Error     string            `json:"error,omitempty"`
}

// GlyphDocDescriptor returns the NodeDescriptor for transform/glyph-doc@1.
func GlyphDocDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          GlyphDocID,
			Description: "Stateful Unicode/Braille glyph script validator with stroke-by-stroke step scrubbing, undo/redo history, and truecolor ANSI grid rendering.",
			Inlets: []nodegraph.PortDef{
				{Name: "glyph", Type: nodegraph.TypeString, Description: "Candidate .glyph.json or .glyph command script to validate and render (hot)."},
				{Name: "controls", Type: nodegraph.TypeJSON, Description: "Live step-scrubber JSON command `{\"step\": N}` re-rendering strokes 0..N without re-running LLM (hot)."},
				{Name: "undo", Type: nodegraph.TypeEvent, Description: "Reverts to the previous valid glyph revision (hot)."},
				{Name: "redo", Type: nodegraph.TypeEvent, Description: "Re-applies a previously undone glyph revision (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "tty", Type: nodegraph.TypeString, Description: "Truecolor 24-bit ANSI rendered cell grid."},
				{Name: "script", Type: nodegraph.TypeString, Description: "Canonical `.glyph` drawing command lines."},
				{Name: "spec", Type: nodegraph.TypeString, Description: "Canonical `.glyph.json` preset JSON (canvas + description + dimensions)."},
				{Name: "error", Type: nodegraph.TypeString, Description: "Line-mapped validation diagnostic emitted ONLY when compilation fails."},
				{Name: "meta", Type: nodegraph.TypeJSON, Description: "Structured glyph canvas telemetry (revision, step, active cells, colors, description)."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "starter",
					Type:        nodegraph.ParamString,
					Default:     "solar-orrery",
					Enum:        []string{"solar-orrery", "cyber-owl", "synth-citadel", "circuit-mandala"},
					Description: "Initial built-in starter glyph scene.",
				},
				{
					Name:        "width",
					Type:        nodegraph.ParamInt,
					Default:     glyphdoc.DefaultWidth,
					Min:         nodegraph.FloatBound(16),
					Max:         nodegraph.FloatBound(float64(glyphdoc.MaxWidth)),
					Description: "Canvas width in terminal columns.",
				},
				{
					Name:        "height",
					Type:        nodegraph.ParamInt,
					Default:     glyphdoc.DefaultHeight,
					Min:         nodegraph.FloatBound(6),
					Max:         nodegraph.FloatBound(float64(glyphdoc.MaxHeight)),
					Description: "Canvas height in terminal rows.",
				},
				{
					Name:        "emit_initial",
					Type:        nodegraph.ParamBool,
					Default:     false,
					Description: "Emit the initial starter glyph canvas immediately at graph startup.",
				},
				{
					Name:        "preset_json",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional inline .glyph.json or .glyph script overriding starter at startup.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"glyph":    true,
			"controls": true,
			"undo":     true,
			"redo":     true,
		},
		Factory: newGlyphDocNode,
	}
}

type glyphDocNode struct {
	emitInitial bool
	width       int
	height      int

	mu       sync.Mutex
	draft    *glyphdoc.Draft
	revision uint64
	emitted  bool
}

func newGlyphDocNode(init nebula.NodeInit) (nebula.Node, error) {
	w := int(init.Params.Int("width", int64(glyphdoc.DefaultWidth)))
	h := int(init.Params.Int("height", int64(glyphdoc.DefaultHeight)))
	starterName := init.Params.String("starter", "solar-orrery")
	initialPreset, ok := glyphdoc.StarterByName(starterName)
	if !ok {
		return nil, fmt.Errorf("%w: unknown glyph starter %q", nodegraph.ErrInvalidParam, starterName)
	}
	initialPreset.Width = w
	initialPreset.Height = h

	if rawPreset := strings.TrimSpace(init.Params.String("preset_json", "")); rawPreset != "" {
		parsed, pErr := glyphdoc.ParseCandidate(rawPreset, initialPreset.Name)
		if pErr != nil {
			return nil, fmt.Errorf("%w: invalid preset_json: %v", nodegraph.ErrInvalidParam, pErr)
		}
		if parsed.Width <= 0 {
			parsed.Width = w
		}
		if parsed.Height <= 0 {
			parsed.Height = h
		}
		initialPreset = parsed
	}

	draft, err := glyphdoc.NewDraft(initialPreset, nil)
	if err != nil {
		return nil, err
	}
	return &glyphDocNode{
		emitInitial: init.Params.Bool("emit_initial", false),
		width:       w,
		height:      h,
		draft:       draft,
	}, nil
}

func (n *glyphDocNode) Run(ctx context.Context, out nebula.Emitter) error {
	if !n.emitInitial {
		return nil
	}
	n.mu.Lock()
	if n.emitted {
		n.mu.Unlock()
		return nil
	}
	n.emitted = true
	n.revision = 1
	rev := n.revision
	doc := n.draft.Current()
	step := n.draft.Step()
	uDepth, rDepth := n.draft.HistoryDepths()
	n.mu.Unlock()
	return emitGlyphDocFull(ctx, out, doc, doc.ANSI, step, rev, uDepth, rDepth)
}

func (n *glyphDocNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	switch inlet {
	case "undo":
		doc, ok := n.draft.Undo()
		if !ok {
			return nil
		}
		n.mu.Lock()
		n.emitted = true
		n.revision++
		rev := n.revision
		uDepth, rDepth := n.draft.HistoryDepths()
		n.mu.Unlock()
		return emitGlyphDocFull(ctx, out, doc, doc.ANSI, -1, rev, uDepth, rDepth)

	case "redo":
		doc, ok := n.draft.Redo()
		if !ok {
			return nil
		}
		n.mu.Lock()
		n.emitted = true
		n.revision++
		rev := n.revision
		uDepth, rDepth := n.draft.HistoryDepths()
		n.mu.Unlock()
		return emitGlyphDocFull(ctx, out, doc, doc.ANSI, -1, rev, uDepth, rDepth)

	case "controls":
		raw, ok := val.Bytes()
		if !ok || len(raw) == 0 {
			return nil
		}
		var cmd GlyphControlsCommand
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return fmt.Errorf("%w: invalid glyph-doc controls JSON: %v", nebula.ErrInvalidValue, err)
		}
		if cmd.Step == nil {
			return nil
		}
		grid, curStep := n.draft.SetStep(*cmd.Step)
		ansiStr := grid.RenderANSI()

		n.mu.Lock()
		rev := n.revision
		doc := n.draft.Current()
		uDepth, rDepth := n.draft.HistoryDepths()
		n.mu.Unlock()

		if err := emitGlyphMetaJSON(ctx, out, GlyphDocMetaPayload{
			Valid:     true,
			Revision:  rev,
			Step:      curStep,
			UndoDepth: uDepth,
			RedoDepth: rDepth,
			Metadata:  doc.Metadata,
		}); err != nil {
			return err
		}
		tv, err := nebula.StringValue(ansiStr)
		if err != nil {
			return err
		}
		return out.Emit(ctx, "tty", tv)

	case "glyph":
		raw, ok := val.StringVal()
		if !ok || strings.TrimSpace(raw) == "" {
			return nil
		}
		cand, parseErr := glyphdoc.ParseCandidate(raw, n.draft.Current().Preset.Name)
		if parseErr != nil {
			return n.emitCompileError(ctx, out, parseErr)
		}
		cand.Width = n.width
		cand.Height = n.height
		doc, compileErr := n.draft.ApplyPreset(cand)
		if compileErr != nil {
			return n.emitCompileError(ctx, out, compileErr)
		}

		n.mu.Lock()
		n.emitted = true
		n.revision++
		rev := n.revision
		uDepth, rDepth := n.draft.HistoryDepths()
		n.mu.Unlock()
		return emitGlyphDocFull(ctx, out, doc, doc.ANSI, -1, rev, uDepth, rDepth)
	}
	return nil
}

func (n *glyphDocNode) emitCompileError(ctx context.Context, out nebula.Emitter, err error) error {
	n.mu.Lock()
	rev := n.revision
	doc := n.draft.Current()
	step := n.draft.Step()
	uDepth, rDepth := n.draft.HistoryDepths()
	n.mu.Unlock()

	_ = emitGlyphMetaJSON(ctx, out, GlyphDocMetaPayload{
		Valid:     false,
		Revision:  rev,
		Step:      step,
		UndoDepth: uDepth,
		RedoDepth: rDepth,
		Metadata:  doc.Metadata,
		Error:     err.Error(),
	})
	ev, sErr := nebula.StringValue(err.Error())
	if sErr != nil {
		return sErr
	}
	return out.Emit(ctx, "error", ev)
}

func emitGlyphDocFull(
	ctx context.Context,
	out nebula.Emitter,
	doc *glyphdoc.Document,
	ansiStr string,
	step int,
	rev uint64,
	undoDepth, redoDepth int,
) error {
	if err := emitGlyphMetaJSON(ctx, out, GlyphDocMetaPayload{
		Valid:     true,
		Revision:  rev,
		Step:      step,
		UndoDepth: undoDepth,
		RedoDepth: redoDepth,
		Metadata:  doc.Metadata,
	}); err != nil {
		return err
	}
	specBytes, err := json.MarshalIndent(doc.Preset, "", "  ")
	if err != nil {
		return err
	}
	specVal, err := nebula.StringValue(string(specBytes))
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "spec", specVal); err != nil {
		return err
	}
	scriptVal, err := nebula.StringValue(doc.Preset.Canvas)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "script", scriptVal); err != nil {
		return err
	}
	ttyVal, err := nebula.StringValue(ansiStr)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "tty", ttyVal)
}

func emitGlyphMetaJSON(ctx context.Context, out nebula.Emitter, payload GlyphDocMetaPayload) error {
	raw, err := marshalJSONNoEscape(payload)
	if err != nil {
		return err
	}
	jv, err := nebula.JSONValue(raw)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "meta", jv)
}

func (n *glyphDocNode) Close() error { return nil }
