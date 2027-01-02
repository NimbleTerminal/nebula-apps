// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/trippad/nodes"
	"nimbleterminal.dev/nebula-apps/trippad/presets"
	"nimbleterminal.dev/nebula-apps/trippad/tripdoc"
	"nimbleterminal.dev/nebula/studio"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestTripPadExperienceSlidersMotionSheetExportAndStudioToggle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sp, err := presets.Load(presets.VisionLoop)
	if err != nil {
		t.Fatalf("Load preset: %v", err)
	}
	for id, ns := range sp.Nodes {
		if ns.Type.Namespace == nodegraph.NamespaceSurface {
			if ns.Params == nil {
				ns.Params = map[string]any{}
			}
			ns.Params["mode"] = "discard"
			sp.Nodes[id] = ns
		}
	}

	st, err := studio.New(ctx, studio.Config{
		InitialSpec: sp,
		Catalog:     nodes.Catalog(),
		Policy: nebula.Policy{
			Grants:     []nodegraph.Capability{{Kind: "gpu"}},
			GPUBackend: nebula.GPUBackendAuto,
		},
		Width:  128,
		Height: 38,
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	defer func() { _ = st.Shutdown() }()

	tmpDir := t.TempDir()
	gal, err := tripdoc.NewGalleryStore(filepath.Join(tmpDir, "gallery"))
	if err != nil {
		t.Fatalf("NewGalleryStore: %v", err)
	}

	ui, err := New(ctx, Config{
		Studio:       st,
		ExportPrefix: filepath.Join(tmpDir, "test-shader"),
		Gallery:      gal,
		Width:        128,
		Height:       38,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	_, _ = ui.Update(tea.WindowSizeMsg{Width: 128, Height: 38})

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = ui.DrainEvents()
		if ui.CurrentWGSL() != "" && ui.compositeImg != nil && ui.sheetImg != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(ui.CurrentWGSL(), "fn shade(") {
		t.Fatalf("expected validated WGSL module, got %q", ui.CurrentWGSL())
	}
	if len(ui.CurrentPreset().Params) == 0 {
		t.Fatalf("expected active shader parameters, got %+v", ui.CurrentPreset())
	}
	if ui.compositeImg == nil {
		t.Fatal("expected rendered live WGSL stage image")
	}
	if ui.MotionPercent() <= 0 {
		t.Fatalf("expected positive temporal motion percentage, got %f", ui.MotionPercent())
	}

	// Render frame so layout rects & slider hits are populated.
	_ = ui.View()

	// Step slider via keyboard API & slash command.
	firstParam := ui.CurrentPreset().Params[0].Name
	ui.StepSelectedParam(2)
	_ = ui.SubmitPrompt("/set " + firstParam + " 1.5")
	_ = ui.SubmitPrompt("/pause")
	if ui.Playing() {
		t.Fatal("expected /pause to pause animation gate")
	}
	_ = ui.SubmitPrompt("/play")
	if !ui.Playing() {
		t.Fatal("expected /play to resume animation gate")
	}

	// Mouse click/drag over stage routes normalized uni.mouse XY.
	imgRect, ok := ui.Container().Solved().ContentRect(ui.imageNodeID)
	if !ok {
		t.Fatal("missing trip-image content rect")
	}
	cx := imgRect.X + imgRect.Width/2
	cy := imgRect.Y + imgRect.Height/2
	_, _ = ui.Update(tea.MouseClickMsg{X: cx, Y: cy, Button: tea.MouseLeft})
	_, _ = ui.Update(tea.MouseMotionMsg{X: cx + 4, Y: cy - 2, Button: tea.MouseLeft})
	_, _ = ui.Update(tea.MouseReleaseMsg{X: cx + 4, Y: cy - 2, Button: tea.MouseLeft})

	// Switch to 2x2 Motion view & toggle Fullscreen.
	_ = ui.SetViewMode(ViewMotion)
	if ui.ActiveViewMode() != ViewMotion {
		t.Fatalf("expected ViewMotion, got %v", ui.ActiveViewMode())
	}
	_ = ui.ToggleFullscreen()
	if !ui.Fullscreen() {
		t.Fatal("expected Fullscreen=true")
	}
	_ = ui.ToggleFullscreen()
	if ui.Fullscreen() {
		t.Fatal("expected Fullscreen=false")
	}

	// Export .trip.json, .wgsl, and .png.
	tripPath, wgslPath, pngPath, err := ui.ExportArtifacts()
	if err != nil {
		t.Fatalf("ExportArtifacts: %v", err)
	}
	for _, p := range []string{tripPath, wgslPath, pngPath} {
		info, statErr := os.Stat(p)
		if statErr != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty exported artifact %q (err=%v)", p, statErr)
		}
	}
	loaded, err := tripdoc.LoadPreset(tripPath)
	if err != nil {
		t.Fatalf("LoadPreset(%s): %v", tripPath, err)
	}
	if loaded.Shader == "" {
		t.Fatal("expected exported .trip.json to preserve shader body")
	}

	// Toggle into Studio Patchbay and back via Ctrl+G.
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if !ui.InStudio() {
		t.Fatal("expected Ctrl+G to switch into Studio")
	}
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if ui.InStudio() {
		t.Fatal("expected second Ctrl+G to return to TripPad Experience Mode")
	}
}
