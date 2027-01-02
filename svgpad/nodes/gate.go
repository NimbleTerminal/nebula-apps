// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"

	"nimbleterminal.dev/nebula"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// GateID identifies the Max/MSP-style traffic valve and pass-budget node.
var GateID = nodegraph.MustParseTypeID("transform/gate@1")

// GateDescriptor returns the NodeDescriptor for transform/gate@1.
//
// Because ntnodegraph enforces sound static port typing (any is a top sink type,
// never an untyped source), transform/gate@1 accepts any value on "in" and
// dispatches passed payloads onto statically typed outlets ("string", "frame",
// "json", "event", plus "out" for any-typed log sinks).
func GateDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          GateID,
			Description: "Max/MSP-style traffic gate with optional per-cycle pass budget for human-in-the-loop approvals and bounded repair loops.",
			Inlets: []nodegraph.PortDef{
				{Name: "in", Type: nodegraph.TypeAny, Description: "Incoming payload to pass or block (hot)."},
				{Name: "open", Type: nodegraph.TypeBool, Description: "Live toggle overriding the static open parameter (cold)."},
				{Name: "reset", Type: nodegraph.TypeEvent, Description: "Resets the accumulated pass counter back to 0 (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "string", Type: nodegraph.TypeString, Description: "Forwards string payloads when open and within max_passes."},
				{Name: "frame", Type: nodegraph.TypeFrame, Description: "Forwards image frame payloads when open and within max_passes."},
				{Name: "texture", Type: nodegraph.TypeTexture, Description: "Forwards GPU texture payloads when open and within max_passes."},
				{Name: "scene", Type: nodegraph.TypeScene, Description: "Forwards 3D scene payloads when open and within max_passes."},
				{Name: "json", Type: nodegraph.TypeJSON, Description: "Forwards JSON payloads when open and within max_passes."},
				{Name: "event", Type: nodegraph.TypeEvent, Description: "Fires a trigger event whenever any payload passes through."},
				{Name: "out", Type: nodegraph.TypeAny, Description: "Forwards any payload to wildcard sinks (e.g. surface/log@1)."},
				{Name: "blocked", Type: nodegraph.TypeEvent, Description: "Fires when a payload is blocked because the gate is closed or exhausted."},
				{Name: "passes", Type: nodegraph.TypeNumber, Description: "Emits current pass count after forwarding or resetting."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "open",
					Type:        nodegraph.ParamBool,
					Default:     true,
					Description: "Whether incoming values are initially allowed through.",
				},
				{
					Name:        "max_passes",
					Type:        nodegraph.ParamInt,
					Default:     0,
					Min:         nodegraph.FloatBound(0),
					Max:         nodegraph.FloatBound(100),
					Description: "Maximum forwards per reset cycle (0 = unlimited).",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"in":    true,
			"open":  false,
			"reset": true,
		},
		Factory: newGateNode,
	}
}

type gateNode struct {
	defaultOpen bool
	maxPasses   int
	passes      int
}

func newGateNode(init nebula.NodeInit) (nebula.Node, error) {
	return &gateNode{
		defaultOpen: init.Params.Bool("open", true),
		maxPasses:   max(0, int(init.Params.Int("max_passes", 0))),
	}, nil
}

func (n *gateNode) OnInput(ctx context.Context, inlet string, val nebula.Value, state nebula.InletState, out nebula.Emitter) error {
	switch inlet {
	case "reset":
		n.passes = 0
		nv, _ := nebula.NumberValue(0)
		return out.Emit(ctx, "passes", nv)

	case "in":
		isOpen := n.defaultOpen
		if ov, ok := state.Get("open"); ok {
			if b, ok := ov.Bool(); ok {
				isOpen = b
			}
		}
		if !isOpen || (n.maxPasses > 0 && n.passes >= n.maxPasses) {
			return out.Emit(ctx, "blocked", nebula.BangValue())
		}
		n.passes++
		nv, _ := nebula.NumberValue(float64(n.passes))
		if err := out.Emit(ctx, "passes", nv); err != nil {
			return err
		}
		if err := out.Emit(ctx, "event", nebula.BangValue()); err != nil {
			return err
		}
		if err := out.Emit(ctx, "out", val); err != nil {
			return err
		}
		switch val.Type().Base {
		case nodegraph.BaseString:
			return out.Emit(ctx, "string", val)
		case nodegraph.BaseFrame:
			return out.Emit(ctx, "frame", val)
		case nodegraph.BaseTexture:
			return out.Emit(ctx, "texture", val)
		case nodegraph.BaseScene:
			return out.Emit(ctx, "scene", val)
		case nodegraph.BaseJSON:
			return out.Emit(ctx, "json", val)
		}
	}
	return nil
}

func (n *gateNode) Close() error { return nil }
