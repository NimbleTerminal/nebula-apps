// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes_test

import (
	"context"
	"testing"
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/cadpad/nodes"
	"nimbleterminal.dev/nebula-apps/cadpad/presets"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// A second copy of the finished script would cancel an undo made in between.
func TestCoderSendsItsScriptOnce(t *testing.T) {
	spec, err := presets.Load(presets.VisionLoop)
	if err != nil {
		t.Fatal(err)
	}
	spec.Nodes["viewport"].Params["mode"] = "discard"
	clock, err := agent.NewClock(60)
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	eng, err := nebula.NewEngine(spec, nodes.Catalog(), nebula.EngineOptions{
		Clock: clock,
		Policy: nebula.Policy{
			Grants:     []nodegraph.Capability{{Kind: "gpu"}},
			GPUBackend: nebula.GPUBackendSoftware,
		},
		Tap: nebula.TapConfig{WatchedNodes: map[string]string{"coder": "lua"}},
		OnTap: func(ev nebula.OutletTapEvent) {
			s, _ := ev.Value.StringVal()
			sent = append(sent, s)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := agent.RunOnce(ctx, eng, clock); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("the coder sent %d scripts, want 1: %q", len(sent), sent)
	}
}
