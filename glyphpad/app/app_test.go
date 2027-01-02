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

	"nimbleterminal.dev/nebula-apps/glyphpad/nodes"
	"nimbleterminal.dev/nebula-apps/glyphpad/presets"
	"nimbleterminal.dev/nebula/studio"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestGlyphPadExperienceStepperFXExportAndStudioToggle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sp, err := presets.Load(presets.Tuiffects)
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
		Width:       128,
		Height:      38,
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	defer func() { _ = st.Shutdown() }()

	tmpDir := t.TempDir()
	ui, err := New(ctx, Config{
		Studio:       st,
		ExportPrefix: filepath.Join(tmpDir, "test-glyph"),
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
		if ui.CurrentScript() != "" && ui.compositeImg != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(ui.CurrentScript(), "box ") {
		t.Fatalf("expected validated .glyph script, got %q", ui.CurrentScript())
	}

	// Verify Ctrl+K clears the focused prompt input line immediately.
	ui.promptSlot.Focus()
	ui.promptSlot.SetValue("some prompt text")
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl})
	if ui.promptSlot.Value() != "" {
		t.Fatalf("expected Ctrl+K to clear prompt input, got %q", ui.promptSlot.Value())
	}

	// Render view and exercise stroke stepper + FX mode switch + view cycling.
	_ = ui.View()
	_ = ui.SubmitPrompt("/step 2")
	if ui.StepCursor() != 2 {
		t.Fatalf("expected StepCursor=2, got %d", ui.StepCursor())
	}
	_ = ui.SubmitPrompt("/step live")
	if ui.StepCursor() != -1 {
		t.Fatalf("expected StepCursor=-1, got %d", ui.StepCursor())
	}
	_ = ui.SubmitPrompt("/fx matrix-rain")

	_ = ui.SetViewMode(ViewSplit)
	if ui.ActiveViewMode() != ViewSplit {
		t.Fatalf("expected ViewSplit, got %v", ui.ActiveViewMode())
	}

	// Export .glyph.json, .ans, and .png.
	glyphPath, ansPath, pngPath, err := ui.ExportArtifacts()
	if err != nil {
		t.Fatalf("ExportArtifacts: %v", err)
	}
	for _, p := range []string{glyphPath, ansPath, pngPath} {
		info, statErr := os.Stat(p)
		if statErr != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty exported artifact %q (err=%v)", p, statErr)
		}
	}

	// Toggle into Studio Patchbay and back via Ctrl+G.
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if !ui.InStudio() {
		t.Fatal("expected Ctrl+G to switch into Studio")
	}
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if ui.InStudio() {
		t.Fatal("expected second Ctrl+G to return to GlyphPad Experience Mode")
	}
}
