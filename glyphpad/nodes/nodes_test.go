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
	nebulanodes "nimbleterminal.dev/nebula/nodes"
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

// slowNode takes longer over an effect than the time between two pulses.
type slowNode struct{ nebula.InputNode }

func (n slowNode) OnInput(ctx context.Context, inlet string, val nebula.Value, state nebula.InletState, out nebula.Emitter) error {
	time.Sleep(70 * time.Millisecond)
	return n.InputNode.OnInput(ctx, inlet, val, state, out)
}

// On a slow machine the pulses used to pile up, and no frame was ever drawn.
func TestTuiffectsDrawsWhenItsEffectIsSlow(t *testing.T) {
	cat := nebulanodes.DefaultCatalog()
	for _, desc := range nodes.Catalog().Descriptors() {
		if _, builtin := cat.Lookup(desc.TypeDef.ID); builtin {
			continue
		}
		if create := desc.Factory; desc.TypeDef.ID == nodes.GlyphFXID {
			desc.Factory = func(init nebula.NodeInit) (nebula.Node, error) {
				n, err := create(init)
				if err != nil {
					return nil, err
				}
				return slowNode{n.(nebula.InputNode)}, nil
			}
		}
		cat.MustRegister(desc)
	}
	spec, err := presets.Load(presets.Tuiffects)
	if err != nil {
		t.Fatal(err)
	}
	spec.Nodes["viewport"].Params["mode"] = "discard"
	eng, err := nebula.NewEngine(spec, cat, nebula.EngineOptions{StopAfterFirstRender: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := eng.Run(ctx); err != nil || ctx.Err() != nil {
		t.Fatalf("no frame was drawn: Run: %v, context: %v", err, ctx.Err())
	}
}
