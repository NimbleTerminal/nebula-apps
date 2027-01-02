// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes_test

import (
	"context"
	"testing"
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/svgpad/presets"
)

// A second copy of the finished drawing would cancel an undo made in between.
func TestCoderSendsItsDrawingOnce(t *testing.T) {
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
		Tap:   nebula.TapConfig{WatchedNodes: map[string]string{"coder": "svg"}},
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
		t.Fatalf("the coder sent %d drawings, want 1: %q", len(sent), sent)
	}
}
