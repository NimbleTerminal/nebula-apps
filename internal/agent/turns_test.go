// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package agent_test

import (
	"context"
	"testing"
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestStartsTurn(t *testing.T) {
	cat := nodes.Catalog()
	for _, tc := range []struct {
		name   string
		prompt map[string]any
		to     nodegraph.TypeID
		want   bool
	}{
		{"a prompt for a coder", map[string]any{"prompt": "a hex nut"}, nodes.SVGCoderID, true},
		{"the default prompt", nil, nodes.SVGCoderID, true},
		{"an empty prompt", map[string]any{"prompt": " "}, nodes.SVGCoderID, false},
		{"a prompt that waits", map[string]any{"emit_initial": false}, nodes.SVGCoderID, false},
		{"a critic, which waits for a picture", nil, nodes.VisionCriticID, false},
	} {
		spec := &nodegraph.Spec{
			Nodes: map[string]nodegraph.NodeSpec{
				"prompt": {Type: nodes.PromptSourceID, Params: tc.prompt},
				"agent":  {Type: tc.to},
			},
			Edges: []nodegraph.EdgeSpec{{
				From: nodegraph.PortRef{Node: "prompt", Port: "prompt"},
				To:   nodegraph.PortRef{Node: "agent", Port: "prompt"},
			}},
		}
		if got := agent.StartsTurn(spec, cat); got != tc.want {
			t.Errorf("%s: StartsTurn = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// busyAgent has one turn, and then sends a number every millisecond.
type busyAgent struct{ idleNode }

func (busyAgent) Run(ctx context.Context, out nebula.Emitter) error {
	turns := agent.FollowTurns(ctx, func() bool { return false })
	turns.Begin()
	turns.End(nil)
	for ctx.Err() == nil {
		n, err := nebula.NumberValue(1)
		if err != nil {
			return err
		}
		if out.Emit(ctx, "out", n) != nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// slowSurface takes longer to draw than the time between two frames.
type slowSurface struct{ idleNode }

func (slowSurface) OnFrame(ctx context.Context, _ nebula.FrameTick, _ nebula.InletState, _ nebula.Emitter) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Millisecond):
		return nil
	}
}

func TestRunOnceEndsBetweenFrames(t *testing.T) {
	agentID, surfaceID := nodegraph.MustParseTypeID("agent/busy@1"), nodegraph.MustParseTypeID("surface/slow@1")
	cat := nodes.Catalog()
	cat.MustRegister(nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{ID: agentID, Outlets: []nodegraph.PortDef{{Name: "out", Type: nodegraph.TypeNumber}}},
		Factory: func(nebula.NodeInit) (nebula.Node, error) { return busyAgent{}, nil },
	})
	cat.MustRegister(nebula.NodeDescriptor{
		TypeDef:    nodegraph.TypeDef{ID: surfaceID, Inlets: []nodegraph.PortDef{{Name: "in", Type: nodegraph.TypeNumber}}},
		FrameBound: true,
		Factory:    func(nebula.NodeInit) (nebula.Node, error) { return slowSurface{}, nil },
	})
	spec := &nodegraph.Spec{
		Version: 1, Name: "slow",
		Nodes: map[string]nodegraph.NodeSpec{"agent": {Type: agentID}, "surface": {Type: surfaceID}},
		Edges: []nodegraph.EdgeSpec{{
			From: nodegraph.PortRef{Node: "agent", Port: "out"},
			To:   nodegraph.PortRef{Node: "surface", Port: "in"},
		}},
	}
	clock, err := agent.NewClock(60)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := nebula.NewEngine(spec, cat, nebula.EngineOptions{
		Clock: clock,
		OnDiagnostic: func(d nebula.Diagnostic) {
			if d.Level == nebula.DiagError || d.Level == nebula.DiagFault {
				t.Errorf("%s: %s: %v", d.NodeID, d.Message, d.Err)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := agent.RunOnce(ctx, eng, clock); err != nil || ctx.Err() != nil {
		t.Fatalf("RunOnce: %v, context: %v", err, ctx.Err())
	}
	if eng.Stats().Frames < 3 {
		t.Fatalf("only %d frames were drawn", eng.Stats().Frames)
	}
}
