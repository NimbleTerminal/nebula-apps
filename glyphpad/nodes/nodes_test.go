// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes_test

import (
	"context"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/glyphpad/nodes"
	"nimbleterminal.dev/nebula-apps/glyphpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestGlyphPadPresetsExecuteEndToEnd(t *testing.T) {
	cat := nodes.Catalog()

	for _, name := range presets.Names() {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			sp, err := presets.Load(name)
			if err != nil {
				t.Fatalf("Load(%q): %v", name, err)
			}

			watched := make(map[string]string)
			fullRes := make(map[string]bool)
			for id, ns := range sp.Nodes {
				if ns.Type.Namespace == nodegraph.NamespaceSurface {
					if ns.Params == nil {
						ns.Params = map[string]any{}
					}
					ns.Params["mode"] = "discard"
					sp.Nodes[id] = ns
				}
				watched[id] = "*"
				if ns.Type == nodes.GlyphRasterID || ns.Type == nodes.GlyphFXID {
					fullRes[id] = true
				}
			}

			clk, err := nebula.NewTickerClock(60)
			if err != nil {
				t.Fatalf("NewTickerClock: %v", err)
			}

			var (
				mu          sync.Mutex
				latestTTY   string
				latestFrame *image.RGBA
				diags       []nebula.Diagnostic
			)

			eng, err := nebula.NewEngine(sp, cat, nebula.EngineOptions{
				Clock:                clk,
				StopAfterFirstRender: true,
				Tap: nebula.TapConfig{
					WatchedNodes: watched,
					FullResNodes: fullRes,
				},
				OnTap: func(ev nebula.OutletTapEvent) {
					mu.Lock()
					defer mu.Unlock()
					if ev.Outlet == "tty" {
						if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
							latestTTY = s
						}
					}
					if ev.Frame != nil {
						latestFrame = ev.Frame.RGBA()
					}
				},
				OnRender: func(ev nebula.FrameRenderEvent) {
					if ev.Frame != nil {
						mu.Lock()
						latestFrame = ev.Frame.RGBA()
						mu.Unlock()
					}
				},
				OnDiagnostic: func(d nebula.Diagnostic) {
					if d.Level == nebula.DiagError || d.Level == nebula.DiagFault {
						mu.Lock()
						diags = append(diags, d)
						mu.Unlock()
					}
				},
			})
			if err != nil {
				t.Fatalf("NewEngine: %v", err)
			}

			if err := eng.Run(ctx); err != nil {
				t.Fatalf("eng.Run: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(diags) > 0 {
				t.Fatalf("unexpected diagnostics: %+v", diags)
			}
			if latestTTY == "" {
				t.Fatal("expected non-empty rendered ANSI tty output")
			}
			if latestFrame == nil {
				t.Fatal("expected rendered RGBA8 frame")
			}
		})
	}
}
