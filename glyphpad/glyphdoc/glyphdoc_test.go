// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCompileJSONAndExtendedOps(t *testing.T) {
	raw := `<think>sketching</think>{"canvas":"color cyan\nbox 1 0 40 16 double\ncolor gold\nctext 20 8 5 ASTRO\ncolor magenta\nltext 4 14 36 14 ·SIGNAL·\nbcircle 20 8 3\nbline 4 2 36 2","description":"Astrolabe test"}`
	doc, err := Compile(raw, 44, 18)
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	if doc.Metadata.ActiveCells < 20 {
		t.Fatalf("expected >=20 active cells, got %d", doc.Metadata.ActiveCells)
	}
	if doc.Metadata.Description != "Astrolabe test" {
		t.Fatalf("unexpected description %q", doc.Metadata.Description)
	}
	if !strings.Contains(doc.ANSI, "\x1b[38;2;") {
		t.Fatal("expected truecolor ANSI SGR sequences in rendered output")
	}

	// Step scrubbing: step 2 (`color cyan` + `box ...`) should have fewer cells than full canvas.
	step2 := doc.RenderStep(2)
	if step2.ActiveCount() == 0 || step2.ActiveCount() >= doc.Grid.ActiveCount() {
		t.Fatalf("expected partial step active count between 1 and %d, got %d",
			doc.Grid.ActiveCount()-1, step2.ActiveCount())
	}

	// Rasterize with rulers + encode PNG.
	rgba := RenderGridRGBA(doc.Grid, RasterOptions{ShowRulers: true})
	pngBytes, err := EncodePNG(rgba)
	if err != nil || len(pngBytes) < 256 {
		t.Fatalf("EncodePNG failed (len=%d, err=%v)", len(pngBytes), err)
	}

	// Round-trip Preset save/load.
	tmp := filepath.Join(t.TempDir(), "test.glyph.json")
	if err := SavePreset(tmp, doc.Preset); err != nil {
		t.Fatalf("SavePreset: %v", err)
	}
	loaded, err := LoadPreset(tmp)
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}
	if loaded.Description != "Astrolabe test" {
		t.Fatalf("round-trip mismatch: %+v", loaded)
	}

	// Verify BuildTools emits flat property maps (no outer `"type": "object"` string inside Parameters).
	draft, err := NewDraft(doc.Preset, nil)
	if err != nil {
		t.Fatalf("NewDraft: %v", err)
	}
	for _, tl := range BuildTools(draft) {
		for k, v := range tl.Parameters {
			if _, ok := v.(map[string]any); !ok {
				t.Fatalf("tool %s parameter %q must be a schema map, got %T (%v)", tl.Name, k, v, v)
			}
		}
	}
}

func TestCompileValidationErrorsAndFX(t *testing.T) {
	if _, err := Compile(`bogus_op 1 2 3`, 40, 20); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("expected line-mapped syntax error, got %v", err)
	}
	if _, err := Compile(`poke 999 999 ★`, 40, 20); err == nil || !strings.Contains(err.Error(), "0 cells landed") {
		t.Fatalf("expected out-of-bounds error, got %v", err)
	}

	for _, starter := range Starters() {
		doc, err := CompilePreset(starter)
		if err != nil {
			t.Fatalf("starter %q failed: %v", starter.Name, err)
		}
		anim := NewTuiffectsAnimator(doc.Grid, "decrypt", 7)
		if anim == nil {
			t.Fatalf("expected TuiffectsAnimator for %q", starter.Name)
		}
		frm := anim.Step(0.2)
		if frm.Width != doc.Width || frm.Height != doc.Height {
			t.Fatalf("unexpected fx frame dims %dx%d", frm.Width, frm.Height)
		}
		pulsed := ApplyCellFX(doc.Grid, "matrix-rain", 1.2)
		if pulsed.ActiveCount() < doc.Grid.ActiveCount() {
			t.Fatal("expected matrix-rain to preserve foreground glyph cells")
		}
	}
}
