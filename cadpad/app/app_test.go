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
	"nimbleterminal.dev/nebula-apps/cadpad/nodes"
	"nimbleterminal.dev/nebula-apps/cadpad/presets"
	"nimbleterminal.dev/nebula/studio"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestCADPadExperienceOrbitSheetExportAndStudioToggle(t *testing.T) {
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
	ui, err := New(ctx, Config{
		Studio:       st,
		ExportPrefix: filepath.Join(tmpDir, "test-part"),
		Width:        128,
		Height:       38,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	_, _ = ui.Update(tea.WindowSizeMsg{Width: 128, Height: 38})

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_ = ui.DrainEvents()
		if ui.CurrentLua() != "" && ui.compositeImg != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(ui.CurrentLua(), "sdf.register") {
		t.Fatalf("expected validated Lua script, got %q", ui.CurrentLua())
	}
	if ui.compositeImg == nil {
		t.Fatal("expected rendered 3D stage image")
	}

	// Drag stage to orbit & wheel to zoom
	imgRect, ok := ui.Container().Solved().OuterRect(ui.imageNodeID)
	if !ok {
		t.Fatal("missing cad-image rect")
	}
	cx := imgRect.X + imgRect.Width/2
	cy := imgRect.Y + imgRect.Height/2
	_, _ = ui.Update(tea.MouseClickMsg{X: cx, Y: cy, Button: tea.MouseLeft})
	_, _ = ui.Update(tea.MouseMotionMsg{X: cx + 8, Y: cy - 3, Button: tea.MouseLeft})
	_, _ = ui.Update(tea.MouseReleaseMsg{X: cx + 8, Y: cy - 3, Button: tea.MouseLeft})
	_, _ = ui.Update(tea.MouseWheelMsg{X: cx, Y: cy, Button: tea.MouseWheelUp})

	// Switch to 4-View Sheet and verify projection cycle
	_ = ui.SetViewMode(ViewSheet)
	if ui.ActiveViewMode() != ViewSheet {
		t.Fatalf("expected ViewSheet, got %v", ui.ActiveViewMode())
	}
	_ = ui.CycleProjection()
	if ui.CurrentProjection() != "xy" {
		t.Fatalf("expected xy projection, got %q", ui.CurrentProjection())
	}

	// Export .lua, .stl, and .png
	luaPath, stlPath, pngPath, err := ui.ExportArtifacts()
	if err != nil {
		t.Fatalf("ExportArtifacts: %v", err)
	}
	for _, p := range []string{luaPath, stlPath, pngPath} {
		info, statErr := os.Stat(p)
		if statErr != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty exported artifact %q (err=%v)", p, statErr)
		}
	}

	// Toggle into Studio Patchbay and back via Ctrl+G
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if !ui.InStudio() {
		t.Fatal("expected Ctrl+G to switch into Studio")
	}
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if ui.InStudio() {
		t.Fatal("expected second Ctrl+G to return to CADPad Experience Mode")
	}
}
