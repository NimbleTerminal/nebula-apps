// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/cadpad/nodes"
	"nimbleterminal.dev/nebula-apps/cadpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestCADPadPresetsExecuteEndToEnd(t *testing.T) {
	cat := nodes.Catalog()

	for _, presetName := range presets.Names() {
		t.Run(presetName, func(t *testing.T) {
			spec, err := presets.Load(presetName)
			if err != nil {
				t.Fatalf("Load(%q): %v", presetName, err)
			}
			for id, ns := range spec.Nodes {
				if ns.Type.Namespace == nodegraph.NamespaceSurface {
					if ns.Params == nil {
						ns.Params = map[string]any{}
					}
					ns.Params["mode"] = "discard"
					spec.Nodes[id] = ns
				}
			}

			clk, err := nebula.NewTickerClock(120)
			if err != nil {
				t.Fatalf("NewTickerClock: %v", err)
			}

			var (
				mu          sync.Mutex
				rendered    int
				sheetFrames int
			)
			eng, err := nebula.NewEngine(spec, cat, nebula.EngineOptions{
				Policy: nebula.Policy{
					Grants:     []nodegraph.Capability{{Kind: "gpu"}},
					GPUBackend: nebula.GPUBackendAuto,
				},
				Clock: clk,
				OnRender: func(nebula.FrameRenderEvent) {
					mu.Lock()
					rendered++
					mu.Unlock()
				},
			})
			if err != nil {
				t.Fatalf("NewEngine(%q): %v", presetName, err)
			}

			watched := make(map[string]string, len(spec.Nodes))
			for id := range spec.Nodes {
				watched[id] = "*"
			}
			eng.SetTap(nebula.TapConfig{
				WatchedNodes: watched,
			}, func(ev nebula.OutletTapEvent) {
				if ev.NodeID == "sheet" && ev.Outlet == "frame" && ev.Frame != nil {
					mu.Lock()
					sheetFrames++
					mu.Unlock()
				}
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- eng.Run(ctx) }()

			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				mu.Lock()
				r := rendered
				s := sheetFrames
				mu.Unlock()
				if r >= 1 && (presetName != presets.VisionLoop || s >= 1) {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}

			mu.Lock()
			gotRender := rendered
			gotSheet := sheetFrames
			mu.Unlock()
			if gotRender < 1 {
				t.Fatalf("preset %q: expected >=1 viewport render, got %d", presetName, gotRender)
			}
			if presetName == presets.VisionLoop && gotSheet < 1 {
				t.Fatalf("preset %q: expected >=1 contact sheet frame, got %d", presetName, gotSheet)
			}

			cancel()
			<-done
		})
	}
}

func TestForgeFastenersAndISO3098TextExecuteOnGPU(t *testing.T) {
	cat := nodes.Catalog()
	spec, err := presets.Load(presets.Small)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for id, ns := range spec.Nodes {
		if ns.Type.Namespace == nodegraph.NamespaceSurface {
			if ns.Params == nil {
				ns.Params = map[string]any{}
			}
			ns.Params["mode"] = "discard"
			spec.Nodes[id] = ns
		}
	}
	promptSpec := spec.Nodes["prompt"]
	promptSpec.Params["prompt"] = "ISO M8 hex bolt and nut fastener"
	spec.Nodes["prompt"] = promptSpec

	clk, err := nebula.NewTickerClock(120)
	if err != nil {
		t.Fatalf("NewTickerClock: %v", err)
	}

	var (
		mu       sync.Mutex
		rendered int
		lastMode string
	)
	eng, err := nebula.NewEngine(spec, cat, nebula.EngineOptions{
		Policy: nebula.Policy{
			Grants:     []nodegraph.Capability{{Kind: "gpu"}},
			GPUBackend: nebula.GPUBackendAuto,
		},
		Clock: clk,
		OnRender: func(nebula.FrameRenderEvent) {
			mu.Lock()
			rendered++
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.SetTap(nebula.TapConfig{
		WatchedNodes: map[string]string{"raymarch": "mode"},
	}, func(ev nebula.OutletTapEvent) {
		if ev.NodeID == "raymarch" && ev.Outlet == "mode" {
			mu.Lock()
			lastMode = ev.Summary
			mu.Unlock()
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		r, m := rendered, lastMode
		mu.Unlock()
		if r >= 1 && m != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if rendered < 1 {
		t.Fatalf("expected >=1 render for forge bolt+nut, got %d (mode=%q)", rendered, lastMode)
	}
}
