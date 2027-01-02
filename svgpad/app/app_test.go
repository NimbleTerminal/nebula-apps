// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/svgpad/presets"
	"nimbleterminal.dev/nebula/studio"
	"nimbleterminal.dev/ntnodegraph/editor"
)

func newTestStudioAndApp(t *testing.T, preset string) (*studio.Model, *Model) {
	t.Helper()
	ctx := t.Context()

	sp, err := presets.Load(preset)
	if err != nil {
		t.Fatalf("load preset %s: %v", preset, err)
	}
	cat := nodes.Catalog()
	st, err := studio.New(ctx, studio.Config{
		InitialSpec:         sp,
		Catalog:             cat,
		Mode:                editor.RenderGrid,
		Layout:              studio.LayoutSplit,
		Width:               128,
		Height:              36,
		AutoTriggerOnReload: true,
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Shutdown() })

	ui, err := New(ctx, Config{
		Studio:       st,
		ExportPrefix: filepath.Join(t.TempDir(), "test-out"),
		Width:        128,
		Height:       36,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	return st, ui
}

func TestExperienceLayoutBreakpointsAndViewModes(t *testing.T) {
	_, ui := newTestStudioAndApp(t, presets.Small)

	// 1. Wide desktop terminal (128x36): stage and stream sit side-by-side.
	_, _ = ui.Update(tea.WindowSizeMsg{Width: 128, Height: 36})
	solvedWide := ui.Container().Solved()
	stageWide, ok := solvedWide.OuterRect(ui.stageNodeID)
	if !ok || stageWide.Empty() {
		t.Fatalf("expected non-empty stage rect at 128x36")
	}
	streamWide, ok := solvedWide.OuterRect(ui.streamNodeID)
	if !ok || streamWide.Empty() {
		t.Fatalf("expected non-empty stream rect at 128x36")
	}
	if stageWide.X >= streamWide.X {
		t.Fatalf("expected stage (X=%d) left of stream (X=%d) at 128ch", stageWide.X, streamWide.X)
	}

	// 2. Compact terminal (72x30 <= 84ch breakpoint): stage stacks above stream.
	_, _ = ui.Update(tea.WindowSizeMsg{Width: 72, Height: 30})
	solvedCompact := ui.Container().Solved()
	stageCmp, _ := solvedCompact.OuterRect(ui.stageNodeID)
	streamCmp, _ := solvedCompact.OuterRect(ui.streamNodeID)
	if stageCmp.Y >= streamCmp.Y {
		t.Fatalf("expected stage (Y=%d) stacked above stream (Y=%d) at 72ch breakpoint", stageCmp.Y, streamCmp.Y)
	}

	// Restore wide layout and verify [1:Image] -> [2:SVG] -> [3:Split] transitions.
	_, _ = ui.Update(tea.WindowSizeMsg{Width: 128, Height: 36})
	_ = ui.SetViewMode(ViewSource)
	if ui.ActiveViewMode() != ViewSource {
		t.Fatalf("expected ViewSource, got %v", ui.ActiveViewMode())
	}
	if ui.viewportSlot.bounds.Visible {
		t.Fatalf("expected svg-image slot BoundsMsg.Visible=false in ViewSource mode")
	}
	if _, vis := ui.Container().Solved().ContentRect(ui.sourceNodeID); !vis {
		t.Fatalf("expected svg-source slot visible in ViewSource mode")
	}

	_ = ui.SetViewMode(ViewSplit)
	solvedSplit := ui.Container().Solved()
	imgSplit, imgVis := solvedSplit.OuterRect(ui.imageNodeID)
	srcSplit, srcVis := solvedSplit.OuterRect(ui.sourceNodeID)
	if !imgVis || !srcVis || imgSplit.Empty() || srcSplit.Empty() {
		t.Fatalf("expected both image (%v) and source (%v) visible in ViewSplit", imgSplit, srcSplit)
	}
	if imgSplit.X >= srcSplit.X {
		t.Fatalf("expected image (X=%d) left of source (X=%d) in ViewSplit", imgSplit.X, srcSplit.X)
	}

	// 3. Absolute-positioned ? Help modal overlay.
	if ui.HelpVisible() {
		t.Fatalf("expected help hidden initially")
	}
	_ = ui.ToggleHelp()
	if !ui.HelpVisible() {
		t.Fatalf("expected help visible after ToggleHelp")
	}
	viewHelp := ui.View().Content
	if !strings.Contains(viewHelp, "QUICK HELP") {
		t.Fatalf("expected QUICK HELP modal rendered in View()")
	}
	_ = ui.ToggleHelp()
	if ui.HelpVisible() {
		t.Fatalf("expected help hidden after second ToggleHelp")
	}
}

func TestExperienceEndToEndPromptUndoExportAndStudioToggle(t *testing.T) {
	st, ui := newTestStudioAndApp(t, presets.VisionLoop)

	waitSVG := func(wantSubstr string) string {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			_ = ui.DrainEvents()
			cur := ui.CurrentSVG()
			if strings.Contains(cur, "<svg") && (wantSubstr == "" || strings.Contains(cur, wantSubstr)) && ui.compositeImg != nil {
				return cur
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for SVG containing %q (got len=%d, img=%v)", wantSubstr, len(ui.CurrentSVG()), ui.compositeImg != nil)
		return ""
	}

	// Trigger initial render and verify both SVG source and raster frame arrive.
	st.TriggerSources()
	firstSVG := waitSVG("")

	// Switch to SVG Source view and verify <svg> markup renders in the stage slot.
	_ = ui.SetViewMode(ViewSource)
	if v := ui.View().Content; !strings.Contains(v, "<svg") {
		t.Fatalf("expected <svg markup in ViewSource stage output")
	}

	// Submit a new prompt via Enter key and wait for revision #2.
	ui.promptSlot.SetValue("Solar telemetry prism with concentric amber rings")
	_, _ = ui.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = ui.DrainEvents()
		if ui.docMeta.Revision >= 2 && ui.CurrentSVG() != firstSVG {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ui.docMeta.Revision < 2 {
		t.Fatalf("expected revision >= 2 after prompt submission, got %d", ui.docMeta.Revision)
	}
	secondSVG := ui.CurrentSVG()

	// Undo via Ctrl+Z should revert back to firstSVG, and Redo via Ctrl+Y restores secondSVG.
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl})
	deadline = time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = ui.DrainEvents()
		if ui.CurrentSVG() == firstSVG {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ui.CurrentSVG() != firstSVG {
		t.Fatalf("expected Ctrl+Z undo to restore initial SVG")
	}

	_, _ = ui.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	deadline = time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = ui.DrainEvents()
		if ui.CurrentSVG() == secondSVG {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ui.CurrentSVG() != secondSVG {
		t.Fatalf("expected Ctrl+Y redo to restore second SVG")
	}

	// Ctrl+K clears the prompt input line when focused; F3 / Alt+K (or Ctrl+K when blurred) toggles Vision Critic Gate.
	ui.promptSlot.SetValue("draft text to clear")
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl})
	if ui.promptSlot.Value() != "" {
		t.Fatalf("expected Ctrl+K to clear focused prompt input, got %q", ui.promptSlot.Value())
	}
	if ui.isCriticGateOpen() {
		t.Fatalf("expected critic_gate initially closed")
	}
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModAlt})
	if !ui.isCriticGateOpen() {
		t.Fatalf("expected critic_gate open after Alt+K")
	}

	// Export .svg and .png artifacts.
	svgPath, pngPath, err := ui.ExportArtifacts()
	if err != nil {
		t.Fatalf("ExportArtifacts: %v", err)
	}
	if b, rErr := os.ReadFile(svgPath); rErr != nil || !strings.Contains(string(b), "<svg") {
		t.Fatalf("expected exported SVG at %s, err=%v", svgPath, rErr)
	}
	if b, rErr := os.ReadFile(pngPath); rErr != nil || len(b) < 64 {
		t.Fatalf("expected exported PNG at %s, err=%v", pngPath, rErr)
	}

	// Toggle Ctrl+G into Studio Patchbay, verify Studio renders, then Ctrl+G back to Experience Mode!
	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if !ui.InStudio() {
		t.Fatalf("expected InStudio()=true after Ctrl+G")
	}
	if stView := ui.View().Content; !strings.Contains(stView, "NEBULA STUDIO") {
		t.Fatalf("expected NEBULA STUDIO top bar when in Patchbay mode")
	}

	_, _ = ui.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if ui.InStudio() {
		t.Fatalf("expected InStudio()=false after second Ctrl+G")
	}
	if expView := ui.View().Content; !strings.Contains(expView, "SVGPAD") {
		t.Fatalf("expected SVGPAD Experience top bar after returning from Studio")
	}
}

func TestShowdownSideBySideFrameComposition(t *testing.T) {
	st, ui := newTestStudioAndApp(t, presets.Showdown)
	st.TriggerSources()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_ = ui.DrainEvents()
		if len(ui.framesByNode) >= 2 && ui.compositeImg != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(ui.framesByNode) < 2 || ui.compositeImg == nil {
		t.Fatalf("expected 2 raster frames composited in showdown preset, got %d", len(ui.framesByNode))
	}
	// Each showdown rasterizer is 600x400; side-by-side + 4px divider = 1204x400.
	if gotW := ui.compositeImg.Bounds().Dx(); gotW <= 600 {
		t.Fatalf("expected side-by-side composite width > 600, got %d", gotW)
	}
	// Sanity-check Engine is healthy with 0 faults.
	if faults := st.Engine().Stats().FaultedNodes; faults != 0 {
		t.Fatalf("expected 0 faulted nodes, got %d", faults)
	}
	_ = nebula.BangValue()
}
