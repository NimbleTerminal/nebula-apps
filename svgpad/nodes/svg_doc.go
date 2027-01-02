// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"bytes"
	"context"
	"encoding/json"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
	"nimbleterminal.dev/ntsvg"
)

// SVGDocID identifies the stateful SVG DOM holder and validator node.
var SVGDocID = nodegraph.MustParseTypeID("transform/svg-doc@1")

// SVGDocDescriptor returns the NodeDescriptor for transform/svg-doc@1.
func SVGDocDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          SVGDocID,
			Description: "Stateful SVG document holder with strict XML/oksvg/ntsvg validation, undo/redo stacks, and structured repair feedback.",
			Inlets: []nodegraph.PortDef{
				{Name: "svg", Type: nodegraph.TypeString, Description: "Candidate SVG XML markup to validate and commit (hot)."},
				{Name: "undo", Type: nodegraph.TypeEvent, Description: "Reverts to the previous valid SVG snapshot and emits it (hot)."},
				{Name: "redo", Type: nodegraph.TypeEvent, Description: "Re-applies an undone SVG snapshot and emits it (hot)."},
				{Name: "reset", Type: nodegraph.TypeEvent, Description: "Clears document state and undo/redo history (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "svg", Type: nodegraph.TypeString, Description: "Validated, namespace-normalized SVG XML."},
				{Name: "error", Type: nodegraph.TypeString, Description: "Actionable line-numbered repair prompt emitted only when validation fails."},
				{Name: "meta", Type: nodegraph.TypeJSON, Description: "Structured telemetry (valid, element count, tags, viewBox, undo/redo depth, revision)."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "normalize_xmlns",
					Type:        nodegraph.ParamBool,
					Default:     true,
					Description: "Automatically inject xmlns=\"http://www.w3.org/2000/svg\" on bare <svg> roots.",
				},
				{
					Name:        "max_history",
					Type:        nodegraph.ParamInt,
					Default:     64,
					Min:         nodegraph.FloatBound(1),
					Max:         nodegraph.FloatBound(512),
					Description: "Maximum undo snapshots retained in memory.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"svg":   true,
			"undo":  true,
			"redo":  true,
			"reset": true,
		},
		Factory: newSVGDocNode,
	}
}

type svgDocMetaPayload struct {
	Valid     bool           `json:"valid"`
	Revision  uint64         `json:"revision"`
	ByteLen   int            `json:"byte_len"`
	UndoDepth int            `json:"undo_depth"`
	RedoDepth int            `json:"redo_depth"`
	Metadata  ntsvg.Metadata `json:"metadata"`
	Issues    []string       `json:"issues,omitempty"`
}

type svgDocNode struct {
	normalizeXMLNS bool
	draft          *svgdoc.Draft
}

func newSVGDocNode(init nebula.NodeInit) (nebula.Node, error) {
	maxHist := int(init.Params.Int("max_history", 64))
	return &svgDocNode{
		normalizeXMLNS: init.Params.Bool("normalize_xmlns", true),
		draft:          svgdoc.NewDraft(svgdoc.WithMaxHistory(maxHist)),
	}, nil
}

func (n *svgDocNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	switch inlet {
	case "reset":
		n.draft.Reset()
		return n.emitSnapshot(ctx, "", svgdoc.ValidationResult{Valid: false}, out, false)

	case "undo":
		cur, ok := n.draft.Undo()
		if !ok || cur == "" {
			return nil
		}
		res := svgdoc.Validate([]byte(cur))
		return n.emitSnapshot(ctx, cur, res, out, true)

	case "redo":
		cur, ok := n.draft.Redo()
		if !ok || cur == "" {
			return nil
		}
		res := svgdoc.Validate([]byte(cur))
		return n.emitSnapshot(ctx, cur, res, out, true)

	case "svg":
		raw, ok := val.StringVal()
		if !ok {
			return nil
		}
		candidate := raw
		if extracted, found := svgdoc.ExtractSVG(raw, n.normalizeXMLNS); found {
			candidate = extracted
		} else if n.normalizeXMLNS {
			candidate = svgdoc.EnsureSVGNamespace(raw)
		}

		candidateBytes := []byte(candidate)
		res := svgdoc.Validate(candidateBytes)
		if !res.Valid {
			if err := n.emitMeta(ctx, candidate, res, out); err != nil {
				return err
			}
			ev, err := nebula.StringValue(svgdoc.RepairFeedback(res, candidateBytes, false))
			if err != nil {
				return err
			}
			return out.Emit(ctx, "error", ev)
		}

		n.draft.Set(candidate)
		return n.emitSnapshot(ctx, candidate, res, out, true)
	}
	return nil
}

func (n *svgDocNode) emitSnapshot(
	ctx context.Context,
	svgText string,
	res svgdoc.ValidationResult,
	out nebula.Emitter,
	emitSVG bool,
) error {
	if err := n.emitMeta(ctx, svgText, res, out); err != nil {
		return err
	}
	if !emitSVG || !res.Valid {
		return nil
	}
	sv, err := nebula.StringValue(svgText)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "svg", sv)
}

func (n *svgDocNode) emitMeta(ctx context.Context, svgText string, res svgdoc.ValidationResult, out nebula.Emitter) error {
	undoDepth, redoDepth := n.draft.HistoryDepth()
	payload := svgDocMetaPayload{
		Valid:     res.Valid,
		Revision:  n.draft.Revision(),
		ByteLen:   len(svgText),
		UndoDepth: undoDepth,
		RedoDepth: redoDepth,
		Metadata:  res.Metadata,
		Issues:    res.Issues,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return err
	}
	jv, err := nebula.JSONValue(bytes.TrimSpace(buf.Bytes()))
	if err != nil {
		return err
	}
	return out.Emit(ctx, "meta", jv)
}

func (n *svgDocNode) Close() error { return nil }
