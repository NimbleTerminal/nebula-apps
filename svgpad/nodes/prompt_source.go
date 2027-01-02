// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// PromptSourceID identifies the interactive/scriptable prompt emitter node.
var PromptSourceID = nodegraph.MustParseTypeID("source/prompt@1")

// PromptSourceDescriptor returns the NodeDescriptor for source/prompt@1.
func PromptSourceDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          PromptSourceID,
			Description: "Emits a prompt string (preceded by a reset bang event) on startup when emit_initial=true and whenever triggered.",
			Inlets: []nodegraph.PortDef{
				{Name: "trigger", Type: nodegraph.TypeEvent, Description: "Re-emits bang and the current prompt (hot; compatible with Studio 'r' trigger)."},
				{Name: "prompt", Type: nodegraph.TypeString, Description: "Updates the stored prompt text and immediately emits bang + prompt (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "prompt", Type: nodegraph.TypeString, Description: "Active prompt text."},
				{Name: "bang", Type: nodegraph.TypeEvent, Description: "Fires immediately before prompt to reset downstream repair/critic gates."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "prompt",
					Type:        nodegraph.ParamString,
					Default:     "Geometric synthwave sunset over a wireframe mountain grid",
					Description: "Initial prompt text emitted on startup and trigger events.",
				},
				{
					Name:        "emit_initial",
					Type:        nodegraph.ParamBool,
					Default:     true,
					Description: "Emit bang and prompt automatically when the graph starts.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"trigger": true,
			"prompt":  true,
		},
		Factory: newPromptSourceNode,
	}
}

type promptSourceNode struct {
	mu          sync.Mutex
	prompt      string
	emitInitial bool
}

func newPromptSourceNode(init nebula.NodeInit) (nebula.Node, error) {
	return &promptSourceNode{
		prompt:      init.Params.String("prompt", ""),
		emitInitial: init.Params.Bool("emit_initial", true),
	}, nil
}

func (n *promptSourceNode) Run(ctx context.Context, out nebula.Emitter) error {
	n.mu.Lock()
	emit := n.emitInitial
	text := strings.TrimSpace(n.prompt)
	n.mu.Unlock()

	if !emit || text == "" {
		return nil
	}
	return emitPromptWave(ctx, out, text)
}

func (n *promptSourceNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	n.mu.Lock()
	if inlet == "prompt" {
		if s, ok := val.StringVal(); ok {
			n.prompt = s
		}
	}
	text := strings.TrimSpace(n.prompt)
	n.mu.Unlock()

	if text == "" {
		return nil
	}
	return emitPromptWave(ctx, out, text)
}

func emitPromptWave(ctx context.Context, out nebula.Emitter, text string) error {
	sv, err := nebula.StringValue(text)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "bang", nebula.BangValue()); err != nil {
		return err
	}
	return out.Emit(ctx, "prompt", sv)
}

func (n *promptSourceNode) Close() error { return nil }
