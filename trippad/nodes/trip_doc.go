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
	"nimbleterminal.dev/nebula-apps/trippad/tripdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// TripDocID identifies the stateful WGSL shader validator, slider controller, and undo/redo node.
var TripDocID = nodegraph.MustParseTypeID("transform/trip-doc@1")

// ControlsCommand is the JSON control message accepted on transform/trip-doc@1.controls
// for zero-recompile live slider tuning, randomization, mouse XY routing, and time scrubbing.
type ControlsCommand struct {
	Set        map[string]float32 `json:"set,omitempty"`
	Randomize  bool               `json:"randomize,omitempty"`
	Mouse      *[4]float32        `json:"mouse,omitempty"`
	PausedTime *float32           `json:"paused_time,omitempty"`
	ClearPause bool               `json:"clear_pause,omitempty"`
}

// TripDocMetaPayload is emitted on transform/trip-doc@1.meta.
type TripDocMetaPayload struct {
	Valid     bool             `json:"valid"`
	Revision  uint64           `json:"revision"`
	UndoDepth int              `json:"undo_depth"`
	RedoDepth int              `json:"redo_depth"`
	Metadata  tripdoc.Metadata `json:"metadata"`
	Error     string           `json:"error,omitempty"`
}

// TripDocDescriptor returns the NodeDescriptor for transform/trip-doc@1.
func TripDocDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          TripDocID,
			Description: "Stateful WGSL shader + 16-slider parameter controller with pure-Go gogpu/naga validation, .trip.json preset state, undo/redo history, and zero-recompile uniform streaming into gpu/shader@1.",
			Inlets: []nodegraph.PortDef{
				{Name: "shader", Type: nodegraph.TypeString, Description: "Candidate .trip.json preset or raw WGSL + // @param source to validate and install (hot)."},
				{Name: "controls", Type: nodegraph.TypeJSON, Description: "Live slider/mouse/pause JSON commands updating uniforms without recompiling WGSL (hot)."},
				{Name: "undo", Type: nodegraph.TypeEvent, Description: "Reverts to the previous valid shader revision (hot)."},
				{Name: "redo", Type: nodegraph.TypeEvent, Description: "Re-applies a previously undone shader revision (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "wgsl", Type: nodegraph.TypeString, Description: "Expanded naga-validated WGSL shade(uv) module for gpu/shader@1.wgsl."},
				{Name: "uniforms", Type: nodegraph.TypeJSON, Description: "Live uniform JSON (params[16], mouse[4], optional time) for gpu/shader@1.uniforms."},
				{Name: "spec", Type: nodegraph.TypeString, Description: "Canonical .trip.json preset JSON (shader + params + values)."},
				{Name: "error", Type: nodegraph.TypeString, Description: "Line-mapped gogpu/naga compile diagnostic emitted ONLY when compilation fails."},
				{Name: "meta", Type: nodegraph.TypeJSON, Description: "Structured shader/slider telemetry (valid, revision, undo/redo depth, params, values, unused warnings)."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "starter",
					Type:        nodegraph.ParamString,
					Default:     "plasma",
					Enum:        []string{"plasma", "kaleidoscope", "tunnel", "fbm-warp", "feedback-vortex"},
					Description: "Initial built-in starter shader loaded before any prompt arrives.",
				},
				{
					Name:        "emit_initial",
					Type:        nodegraph.ParamBool,
					Default:     false,
					Description: "Emit the initial starter shader + uniforms immediately at graph startup.",
				},
				{
					Name:        "preset_json",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional inline .trip.json preset or raw WGSL source overriding starter at startup.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"shader":   true,
			"controls": true,
			"undo":     true,
			"redo":     true,
		},
		Factory: newTripDocNode,
	}
}

type tripDocNode struct {
	emitInitial bool

	mu       sync.Mutex
	draft    *tripdoc.Draft
	revision uint64
	emitted  bool
}

func newTripDocNode(init nebula.NodeInit) (nebula.Node, error) {
	starterName := init.Params.String("starter", "plasma")
	initialPreset, ok := tripdoc.StarterByName(starterName)
	if !ok {
		return nil, fmt.Errorf("%w: unknown starter %q", nodegraph.ErrInvalidParam, starterName)
	}
	if rawPreset := strings.TrimSpace(init.Params.String("preset_json", "")); rawPreset != "" {
		parsed, pErr := tripdoc.ParseCandidate(rawPreset, initialPreset.Name)
		if pErr != nil {
			return nil, fmt.Errorf("%w: invalid preset_json: %v", nodegraph.ErrInvalidParam, pErr)
		}
		initialPreset = parsed
	}
	draft, err := tripdoc.NewDraft(&initialPreset, nil)
	if err != nil {
		return nil, err
	}
	return &tripDocNode{
		emitInitial: init.Params.Bool("emit_initial", false),
		draft:       draft,
	}, nil
}

// CurrentDocument returns the active validated *tripdoc.Document for UI/export.
func (n *tripDocNode) CurrentDocument() *tripdoc.Document {
	return n.draft.Current()
}

func (n *tripDocNode) Run(ctx context.Context, out nebula.Emitter) error {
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
	uDepth, rDepth := n.draft.HistoryDepths()
	uniRaw, uErr := n.draft.UniformsJSON()
	n.mu.Unlock()
	if uErr != nil {
		return uErr
	}
	return emitTripDocFull(ctx, out, doc, uniRaw, rev, uDepth, rDepth)
}

func (n *tripDocNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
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
		uniRaw, err := n.draft.UniformsJSON()
		n.mu.Unlock()
		if err != nil {
			return err
		}
		return emitTripDocFull(ctx, out, doc, uniRaw, rev, uDepth, rDepth)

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
		uniRaw, err := n.draft.UniformsJSON()
		n.mu.Unlock()
		if err != nil {
			return err
		}
		return emitTripDocFull(ctx, out, doc, uniRaw, rev, uDepth, rDepth)

	case "controls":
		raw, ok := val.Bytes()
		if !ok || len(raw) == 0 {
			return nil
		}
		var cmd ControlsCommand
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return fmt.Errorf("%w: invalid trip-doc controls JSON: %v", nebula.ErrInvalidValue, err)
		}
		paramsChanged := false
		if cmd.Randomize {
			n.draft.Randomize()
			paramsChanged = true
		}
		for k, v := range cmd.Set {
			if _, _, err := n.draft.SetParam(k, v); err == nil {
				paramsChanged = true
			}
		}
		if cmd.Mouse != nil {
			n.draft.SetMouse(*cmd.Mouse)
		}
		if cmd.ClearPause {
			n.draft.SetFrozenTime(nil)
		} else if cmd.PausedTime != nil {
			n.draft.SetFrozenTime(cmd.PausedTime)
		}

		n.mu.Lock()
		rev := n.revision
		doc := n.draft.Current()
		uDepth, rDepth := n.draft.HistoryDepths()
		uniRaw, err := n.draft.UniformsJSON()
		n.mu.Unlock()
		if err != nil {
			return err
		}
		if paramsChanged {
			if err := emitTripDocMetaAndSpec(ctx, out, doc, rev, uDepth, rDepth); err != nil {
				return err
			}
		}
		jv, err := nebula.JSONValue(uniRaw)
		if err != nil {
			return err
		}
		return out.Emit(ctx, "uniforms", jv)

	case "shader":
		raw, ok := val.StringVal()
		if !ok || strings.TrimSpace(raw) == "" {
			return nil
		}
		curName := n.draft.Current().Preset.Name
		cand, parseErr := tripdoc.ParseCandidate(raw, curName)
		if parseErr != nil {
			return n.emitCompileError(ctx, out, parseErr)
		}
		// If raw WGSL omitted @param lines, carry over existing parameters only if
		// the body still references them; otherwise keep empty params cleanly.
		doc, _, compileErr := n.draft.ApplyPreset(cand)
		if compileErr != nil {
			return n.emitCompileError(ctx, out, compileErr)
		}

		n.mu.Lock()
		n.emitted = true
		n.revision++
		rev := n.revision
		uDepth, rDepth := n.draft.HistoryDepths()
		uniRaw, err := n.draft.UniformsJSON()
		n.mu.Unlock()
		if err != nil {
			return err
		}
		return emitTripDocFull(ctx, out, doc, uniRaw, rev, uDepth, rDepth)
	}
	return nil
}

func (n *tripDocNode) emitCompileError(ctx context.Context, out nebula.Emitter, err error) error {
	n.mu.Lock()
	rev := n.revision
	doc := n.draft.Current()
	uDepth, rDepth := n.draft.HistoryDepths()
	n.mu.Unlock()

	_ = emitTripMetaJSON(ctx, out, TripDocMetaPayload{
		Valid:     false,
		Revision:  rev,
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

func emitTripDocFull(
	ctx context.Context,
	out nebula.Emitter,
	doc *tripdoc.Document,
	uniRaw []byte,
	rev uint64,
	undoDepth, redoDepth int,
) error {
	if err := emitTripDocMetaAndSpec(ctx, out, doc, rev, undoDepth, redoDepth); err != nil {
		return err
	}
	jv, err := nebula.JSONValue(uniRaw)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "uniforms", jv); err != nil {
		return err
	}
	wv, err := nebula.StringValue(doc.NodeWGSL)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "wgsl", wv)
}

func emitTripDocMetaAndSpec(
	ctx context.Context,
	out nebula.Emitter,
	doc *tripdoc.Document,
	rev uint64,
	undoDepth, redoDepth int,
) error {
	if err := emitTripMetaJSON(ctx, out, TripDocMetaPayload{
		Valid:     true,
		Revision:  rev,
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
	sv, err := nebula.StringValue(string(specBytes))
	if err != nil {
		return err
	}
	return out.Emit(ctx, "spec", sv)
}

func emitTripMetaJSON(ctx context.Context, out nebula.Emitter, payload TripDocMetaPayload) error {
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

func (n *tripDocNode) Close() error { return nil }
