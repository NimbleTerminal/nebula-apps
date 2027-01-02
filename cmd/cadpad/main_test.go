// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nimbleterminal.dev/nebula-apps/cadpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestCADPadCLIDemoAndExports(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runContext(context.Background(), []string{"--list-presets"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--list-presets exited %d: %s", code, stderr.String())
	}
	for _, want := range []string{"cadpad-small", "cadpad-vision-loop", "cadpad-showdown", "cadpad-shader-fx"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("--list-presets missing %q in:\n%s", want, stdout.String())
		}
	}

	tmpDir := t.TempDir()
	luaOut := filepath.Join(tmpDir, "out.lua")
	stlOut := filepath.Join(tmpDir, "out.stl")
	pngOut := filepath.Join(tmpDir, "out.png")
	sheetOut := filepath.Join(tmpDir, "sheet.png")

	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--no-engine",
		"--preset", "cadpad-vision-loop",
		"--save-lua", luaOut,
		"--save-stl", stlOut,
		"--save-png", pngOut,
		"--save-sheet", sheetOut,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "cadpad demo ok:") {
		t.Fatalf("unexpected --demo stdout: %s", stdout.String())
	}
	for _, p := range []string{luaOut, stlOut, pngOut, sheetOut} {
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			t.Fatalf("expected non-empty %q (err=%v)", p, err)
		}
	}

	// Verify --cad-lib mounts a confined parametric library for transform/cad-doc@1 in custom specs.
	cadLibDir := filepath.Join(tmpDir, "cadlib")
	if err := os.MkdirAll(filepath.Join(cadLibDir, "mounts"), 0o755); err != nil {
		t.Fatalf("mkdir cadlib: %v", err)
	}
	modCode := `local sdf = require("sdf")
local fast = require("std.fasteners")
local M = {}
function M.flange(r)
  return sdf.cylinder(r or 16, 6):difference(fast.bolt_circle({ count = 4, orbit_r = 10, clearance_d = 3.2, h = 10 }))
end
return M
`
	if err := os.WriteFile(filepath.Join(cadLibDir, "mounts", "flange.lua"), []byte(modCode), 0o644); err != nil {
		t.Fatalf("write module: %v", err)
	}
	specPath := filepath.Join(tmpDir, "lib-scene.yaml")
	specYAML := `version: 1
name: cadlib-demo
nodes:
  src:
    type: source/prompt@1
    params:
      prompt: |
        local sdf = require("sdf")
        local flange = require("mounts.flange")
        sdf.register("custom_flange", flange.flange(18))
  doc:
    type: transform/cad-doc@1
  ray:
    type: gpu/sdf-raymarch@1
    capabilities: [gpu]
  view:
    type: surface/nt3d@1
    capabilities: [gpu]
    params:
      mesh: quad
      mode: discard
edges:
  - from: src.prompt
    to: doc.lua
  - from: doc.scene
    to: ray.scene
  - from: ray.texture
    to: view.texture
`
	if err := os.WriteFile(specPath, []byte(specYAML), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	libSTL := filepath.Join(tmpDir, "flange.stl")
	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--cad-lib", cadLibDir,
		"--spec", specPath,
		"--save-stl", libSTL,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo --cad-lib exited %d: %s", code, stderr.String())
	}
	if st, err := os.Stat(libSTL); err != nil || st.Size() <= 84 {
		t.Fatalf("expected valid STL from parametric library scene, err=%v", err)
	}

	// Verify interactive mode suppresses stock prompt auto-inference unless --prompt is explicitly passed.
	interactiveSpec, err := presets.Load(presets.Small)
	if err != nil {
		t.Fatalf("presets.Load: %v", err)
	}
	var grants []nodegraph.Capability
	applyCLIOverrides(interactiveSpec, cliOverrides{interactive: true}, &grants)
	pNode := interactiveSpec.Nodes["prompt"]
	if emit, _ := pNode.Params["emit_initial"].(bool); emit {
		t.Fatalf("expected interactive mode without --prompt to set emit_initial=false")
	}
	if gotPrompt, _ := pNode.Params["prompt"].(string); gotPrompt != "" {
		t.Fatalf("expected interactive mode without --prompt to clear stock prompt, got %q", gotPrompt)
	}

	explicitSpec, _ := presets.Load(presets.Small)
	applyCLIOverrides(explicitSpec, cliOverrides{interactive: true, prompt: "Custom M6 hex nut"}, &grants)
	epNode := explicitSpec.Nodes["prompt"]
	if emit, _ := epNode.Params["emit_initial"].(bool); !emit {
		t.Fatalf("expected explicit --prompt in interactive mode to set emit_initial=true")
	}
	if gotPrompt, _ := epNode.Params["prompt"].(string); gotPrompt != "Custom M6 hex nut" {
		t.Fatalf("expected explicit prompt, got %q", gotPrompt)
	}
}

func TestUnknownFlagIsNamed(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runContext(t.Context(), []string{"--no-such-flag"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "--no-such-flag") {
		t.Fatalf("exit %d, stderr %q; want exit 2 and the flag's name", code, errOut.String())
	}
}
