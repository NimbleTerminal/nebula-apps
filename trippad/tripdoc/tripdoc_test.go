// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStartersAndProceduralCompileViaNaga(t *testing.T) {
	for _, st := range Starters() {
		t.Run("starter_"+st.Name, func(t *testing.T) {
			doc, err := CompilePreset(st)
			if err != nil {
				t.Fatalf("CompilePreset(%q): %v", st.Name, err)
			}
			if len(doc.UnusedParams) > 0 {
				t.Fatalf("starter %q has unused params: %v", st.Name, doc.UnusedParams)
			}
		})
	}

	for _, prompt := range []string{
		"psychedelic nebula bloom with trails",
		"synthwave horizon cyber grid",
		"voronoi crystalline cellular mosaic",
		"kaleidoscope mandala",
	} {
		raw := ProceduralRawWGSL(prompt)
		parsed, err := ParseCandidate("<think>planning shader</think>\n```wgsl\n"+raw+"\n```", "")
		if err != nil {
			t.Fatalf("ParseCandidate(%q): %v", prompt, err)
		}
		doc, err := CompilePreset(parsed)
		if err != nil {
			t.Fatalf("CompilePreset(%q): %v", prompt, err)
		}
		if len(doc.Preset.Params) == 0 {
			t.Fatalf("expected parsed @param sliders for %q", prompt)
		}
	}
}

func TestLineMappedShaderDiagnosticsAndPresetRoundTrip(t *testing.T) {
	bad := Preset{
		Name: "broken",
		Params: []Param{
			{Name: "gain", Min: 0, Max: 1, Step: 0.05, Default: 0.5},
		},
		Shader: "let a = p_gain();\nfloat b = 1.0;\nreturn vec3<f32>(a);",
	}
	_, err := CompilePreset(bad)
	if err == nil {
		t.Fatal("expected GLSL-style `float b = 1.0;` to fail WGSL validation")
	}
	if !strings.Contains(err.Error(), "shade_body:2") || !strings.Contains(err.Error(), "float x") {
		t.Fatalf("expected line-mapped diagnostic + WGSL hint, got:\n%v", err)
	}

	tmp := t.TempDir()
	good := Starter(0)
	good.Values = map[string]float32{"speed": 2.25}
	presetFile := filepath.Join(tmp, "my-plasma")
	if err := SavePreset(presetFile, good); err != nil {
		t.Fatalf("SavePreset: %v", err)
	}
	loaded, err := LoadPreset(presetFile)
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}
	if loaded.Values["speed"] != 2.25 || loaded.Name != good.Name {
		t.Fatalf("unexpected round-trip preset: %+v", loaded)
	}

	gal, err := NewGalleryStore(filepath.Join(tmp, "gallery"))
	if err != nil {
		t.Fatalf("NewGalleryStore: %v", err)
	}
	if _, err := gal.Save(loaded); err != nil {
		t.Fatalf("GalleryStore.Save: %v", err)
	}
	entries, err := gal.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 gallery entry, got %d (err=%v)", len(entries), err)
	}
}
