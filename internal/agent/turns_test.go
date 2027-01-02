// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package agent_test

import (
	"testing"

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
