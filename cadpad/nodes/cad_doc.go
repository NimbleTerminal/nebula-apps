// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/cadpad/caddoc"
	"nimbleterminal.dev/nebula-apps/llm"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// CADDocID identifies the stateful Lua SDF evaluator, validator, and undo/redo node.
var CADDocID = nodegraph.MustParseTypeID("transform/cad-doc@1")

var sceneSDFType = nodegraph.MustParseDataType("scene<sdf>")

// CADDocDescriptor returns the NodeDescriptor for transform/cad-doc@1.
func CADDocDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          CADDocID,
			Description: "Sandboxed gopher-lua + gsdf CAD evaluator (including forge/threads, forge/textsdf, and PolygonBuilder sketches) with undo/redo revision history, emitting typed scene<sdf> geometry, validated Lua code, console logs, and repair diagnostics.",
			Inlets: []nodegraph.PortDef{
				{Name: "lua", Type: nodegraph.TypeString, Description: "Candidate Lua CAD script (or markdown-fenced response) to evaluate and commit (hot)."},
				{Name: "undo", Type: nodegraph.TypeEvent, Description: "Reverts to the previous valid CAD revision and re-emits scene<sdf> + lua (hot)."},
				{Name: "redo", Type: nodegraph.TypeEvent, Description: "Re-applies an undone CAD revision and re-emits scene<sdf> + lua (hot)."},
				{Name: "reset", Type: nodegraph.TypeEvent, Description: "Clears CAD revision history (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "scene", Type: sceneSDFType, Description: "Validated 3D SDF assembly wrapped as a first-class Nebula scene<sdf> Value."},
				{Name: "lua", Type: nodegraph.TypeString, Description: "Validated Lua CAD source script."},
				{Name: "console", Type: nodegraph.TypeString, Description: "Captured print(...) output from the Lua sandbox."},
				{Name: "error", Type: nodegraph.TypeString, Description: "Lua/SDF evaluation diagnostic emitted ONLY when evaluation fails."},
				{Name: "meta", Type: nodegraph.TypeJSON, Description: "Structured CAD telemetry (valid, revision, undo/redo depth, parts, bounding boxes)."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "max_history",
					Type:        nodegraph.ParamInt,
					Default:     64,
					Min:         nodegraph.FloatBound(1),
					Max:         nodegraph.FloatBound(512),
					Description: "Maximum validated CAD snapshots retained in the undo stack.",
				},
				{
					Name:        "library_dir",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional *os.Root-confined parametric `.lua` module directory mounted for require(...).",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"lua":   true,
			"undo":  true,
			"redo":  true,
			"reset": true,
		},
		Factory: newCADDocNode,
	}
}

type cadDocMetaPayload struct {
	Valid     bool            `json:"valid"`
	Revision  uint64          `json:"revision"`
	ByteLen   int             `json:"byte_len"`
	UndoDepth int             `json:"undo_depth"`
	RedoDepth int             `json:"redo_depth"`
	Metadata  caddoc.Metadata `json:"metadata"`
	Error     string          `json:"error,omitempty"`
}

type cadDocNode struct {
	maxHistory int
	lib        *caddoc.Library

	mu       sync.Mutex
	revision uint64
	current  *caddoc.Document
	undoStk  []*caddoc.Document
	redoStk  []*caddoc.Document
}

func newCADDocNode(init nebula.NodeInit) (nebula.Node, error) {
	libDir := strings.TrimSpace(init.Params.String("library_dir", ""))
	var lib *caddoc.Library
	if libDir != "" {
		var err error
		lib, err = caddoc.NewLibrary(caddoc.LibraryConfig{
			Root:       libDir,
			AllowWrite: false,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", nodegraph.ErrInvalidParam, err)
		}
	} else {
		lib = caddoc.DefaultReadOnlyLibrary()
	}
	return &cadDocNode{
		maxHistory: max(1, int(init.Params.Int("max_history", 64))),
		lib:        lib,
	}, nil
}

// CurrentDocument returns the most recently validated *caddoc.Document (safe for UI/export).
func (n *cadDocNode) CurrentDocument() *caddoc.Document {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.current
}

func (n *cadDocNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	switch inlet {
	case "reset":
		n.mu.Lock()
		n.current = nil
		n.undoStk = nil
		n.redoStk = nil
		rev := n.revision
		n.mu.Unlock()
		return emitCADMeta(ctx, out, cadDocMetaPayload{Valid: false, Revision: rev})

	case "undo":
		n.mu.Lock()
		if len(n.undoStk) == 0 {
			n.mu.Unlock()
			return nil
		}
		prev := n.undoStk[len(n.undoStk)-1]
		n.undoStk = n.undoStk[:len(n.undoStk)-1]
		if n.current != nil {
			n.redoStk = append(n.redoStk, n.current)
		}
		n.current = prev
		n.revision++
		rev := n.revision
		uDepth, rDepth := len(n.undoStk), len(n.redoStk)
		n.mu.Unlock()
		return emitValidatedCADDoc(ctx, out, prev, rev, uDepth, rDepth)

	case "redo":
		n.mu.Lock()
		if len(n.redoStk) == 0 {
			n.mu.Unlock()
			return nil
		}
		next := n.redoStk[len(n.redoStk)-1]
		n.redoStk = n.redoStk[:len(n.redoStk)-1]
		if n.current != nil {
			n.undoStk = append(n.undoStk, n.current)
		}
		n.current = next
		n.revision++
		rev := n.revision
		uDepth, rDepth := len(n.undoStk), len(n.redoStk)
		n.mu.Unlock()
		return emitValidatedCADDoc(ctx, out, next, rev, uDepth, rDepth)

	case "lua":
		raw, ok := val.StringVal()
		if !ok || strings.TrimSpace(raw) == "" {
			return nil
		}
		script, err := caddoc.ExtractLua(raw)
		if err != nil {
			script = raw
		}
		doc, evalErr := caddoc.EvaluateLuaWithOptions(ctx, script, caddoc.EvalOptions{Library: n.lib})
		if evalErr != nil {
			llm.Logf("[cad-doc.error] %s", evalErr.Error())
			n.mu.Lock()
			rev := n.revision
			uDepth, rDepth := len(n.undoStk), len(n.redoStk)
			n.mu.Unlock()
			_ = emitCADMeta(ctx, out, cadDocMetaPayload{
				Valid:     false,
				Revision:  rev,
				ByteLen:   len(script),
				UndoDepth: uDepth,
				RedoDepth: rDepth,
				Error:     evalErr.Error(),
			})
			ev, sErr := nebula.StringValue(evalErr.Error())
			if sErr != nil {
				return sErr
			}
			return out.Emit(ctx, "error", ev)
		}

		n.mu.Lock()
		if n.current != nil && n.current.Lua != doc.Lua {
			n.undoStk = append(n.undoStk, n.current)
			if len(n.undoStk) > n.maxHistory {
				n.undoStk = n.undoStk[len(n.undoStk)-n.maxHistory:]
			}
		}
		n.redoStk = nil
		n.current = doc
		n.revision++
		rev := n.revision
		uDepth, rDepth := len(n.undoStk), len(n.redoStk)
		n.mu.Unlock()
		llm.Logf("[cad-doc.ok] rev=%d parts=%d size=%v", rev, doc.Metadata.PartCount, doc.Metadata.BoundsSz)

		return emitValidatedCADDoc(ctx, out, doc, rev, uDepth, rDepth)
	}
	return nil
}

func emitValidatedCADDoc(
	ctx context.Context,
	out nebula.Emitter,
	doc *caddoc.Document,
	rev uint64,
	undoDepth, redoDepth int,
) error {
	if err := emitCADMeta(ctx, out, cadDocMetaPayload{
		Valid:     true,
		Revision:  rev,
		ByteLen:   len(doc.Lua),
		UndoDepth: undoDepth,
		RedoDepth: redoDepth,
		Metadata:  doc.Metadata,
	}); err != nil {
		return err
	}
	lv, err := nebula.StringValue(doc.Lua)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "lua", lv); err != nil {
		return err
	}
	if strings.TrimSpace(doc.Console) != "" {
		if cv, cErr := nebula.StringValue(doc.Console); cErr == nil {
			_ = out.Emit(ctx, "console", cv)
		}
	}
	scn, err := doc.ToNebulaScene()
	if err != nil {
		return err
	}
	sv, err := nebula.SceneValue(scn)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "scene", sv)
}

func emitCADMeta(ctx context.Context, out nebula.Emitter, payload cadDocMetaPayload) error {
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

func (n *cadDocNode) Close() error {
	if n.lib != nil && n.lib != caddoc.DefaultReadOnlyLibrary() {
		return n.lib.Close()
	}
	return nil
}
