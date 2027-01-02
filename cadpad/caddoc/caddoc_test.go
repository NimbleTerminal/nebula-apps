// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/llm"
)

func TestEvaluateProceduralAndTranspileWGSL(t *testing.T) {
	ctx := context.Background()
	for _, prompt := range []string{
		"precision flanged mounting bracket",
		"14-tooth spur gear with lightening holes",
		"vented sensor enclosure with standoffs",
		"orbital rocket lander with fins",
		"iso m8 bolt and hex nut fastener",
		"engraved aluminum nameplate badge",
	} {
		script := ProceduralLua(prompt)
		doc, err := EvaluateLua(ctx, script)
		if err != nil {
			t.Fatalf("EvaluateLua(%q): %v", prompt, err)
		}
		if len(doc.Parts) == 0 {
			t.Fatalf("expected >=1 parts for %q", prompt)
		}
		wgsl, err := BuildRaymarchWGSL(doc.VisibleParts("*"))
		if err != nil {
			t.Fatalf("BuildRaymarchWGSL(%q): %v", prompt, err)
		}
		if err := nebula.ValidateWGSL(wgsl); err != nil {
			t.Fatalf("ValidateWGSL(%q): %v\nWGSL:\n%s", prompt, err, wgsl)
		}
	}
}

func TestFullGSDFForgeSketchTextThreadsAndBoundsTranspileWGSL(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		lua  string
	}{
		{
			name: "forge_bolt_nut_knurl_and_npt",
			lua: `local sdf = require("sdf")
local bolt = sdf.bolt({ m = 6, total_length = 16, shank_length = 5, style = "hex" }):ground(0)
local nut = sdf.nut({ m = 6, style = "knurl", tolerance = 0.15 }):translate(14, 0, 0):ground(0)
local pipe = sdf.thread_npt(0.25, 4.0):scale(10):translate(-14, 0, 6)
local acme = sdf.thread_acme(8, 1.8, 12):translate(0, 14, 6)
sdf.register("bolt", bolt, "steel")
sdf.register("nut", nut, "amber")
sdf.register("pipe", pipe, "copper")
sdf.register("acme", acme, "emerald")
`,
		},
		{
			name: "iso3098_text_sketch_revolve_and_2d_primitives",
			lua: `local sdf = require("sdf")
local prof = sdf.sketch()
  :xy(0, 0)
  :xy(12, 0):chamfer(1.5)
  :xy(12, 8):smooth(2.0, 5)
  :xy(5, 10):arc(6.0, 6)
  :xy(5, 16)
  :xy(0, 16)
  :polygon()
local body = prof:revolve(0):rotate_x(math.pi / 2):ground(0)
local bb = body:bounds()
assert(bb.size.z > 15.0, "expected revolved height > 15")

local label = sdf.text("GSDF-1", 4.0):extrude(1.2):translate(0, -14, 0.6)
local badge_plate = sdf.octagon(6):diff(sdf.rounded_x(4, 0.7)):extrude(1.6):translate(18, 0, 0.8)
local curve = sdf.bezier2d(-6, -4, 0, 7, 6, -4, 1.2)
  :union(sdf.lines2d({{-6, -6}, {0, -8}, {6, -6}}, 0.9))
  :union(sdf.diamond2d(3, 5):translate(0, 2))
  :union(sdf.ellipse(3, 1.8):translate(0, -2))
  :union(sdf.arc(5, math.pi * 0.8, 0.6))
  :extrude(2.0)
  :translate(-18, 0, 1.0)

sdf.register("hub", body, "#38bdf8")
sdf.register("label", label, "#fbbf24")
sdf.register("plate", badge_plate, "#a855f7")
sdf.register("curve", curve, "#34d399")
`,
		},
		{
			name: "arrays_elongate_twist_mirror_and_bounds_frame",
			lua: `local sdf = require("sdf")
local pin = sdf.cylinder(1.2, 8.0, 0.2):elongate(0.8, 0, 0):twist(0.15)
local grid = pin:array(2, 2, 1, 5.0, 5.0, 0):center_xy():ground(0)
local ring = sdf.triangle2d(2.5):translate(9, 0):circ_array(6):extrude(2.0):ground(0)
local frame = sdf.bounds_frame(grid:union(ring))
sdf.register("pins", grid:union(ring), "cyan")
sdf.register("cage", frame, "slate")
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := EvaluateLua(ctx, tc.lua)
			if err != nil {
				t.Fatalf("EvaluateLua: %v", err)
			}
			wgsl, err := BuildRaymarchWGSL(doc.VisibleParts("*"))
			if err != nil {
				t.Fatalf("BuildRaymarchWGSL: %v", err)
			}
			if err := nebula.ValidateWGSL(wgsl); err != nil {
				t.Fatalf("ValidateWGSL failed: %v\nWGSL:\n%s", err, wgsl)
			}
		})
	}
}

func TestConcurrentEvaluateLuaNoGlobalLockContention(t *testing.T) {
	ctx := context.Background()
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	prompts := []string{
		"iso m8 bolt and nut",
		"vented sensor enclosure",
		"12-tooth spur gear",
		"orbital lander",
	}
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			doc, err := EvaluateLua(ctx, ProceduralLua(prompts[idx%len(prompts)]))
			if err != nil {
				errs <- err
				return
			}
			wgsl, err := BuildRaymarchWGSL(doc.VisibleParts("*"))
			if err != nil {
				errs <- err
				return
			}
			if err := nebula.ValidateWGSL(wgsl); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent EvaluateLua error: %v", err)
	}
}

func TestContactSheetAndSTLExport(t *testing.T) {
	ctx := context.Background()
	doc, err := EvaluateLua(ctx, ProceduralLua("vented enclosure"))
	if err != nil {
		t.Fatalf("EvaluateLua: %v", err)
	}
	sheet, err := RenderContactSheet(doc, 320, 240)
	if err != nil {
		t.Fatalf("RenderContactSheet: %v", err)
	}
	if sheet.Bounds().Dx() != 320 || sheet.Bounds().Dy() != 240 {
		t.Fatalf("unexpected sheet bounds %v", sheet.Bounds())
	}

	var stlBuf bytes.Buffer
	tris, err := ExportSTL(&stlBuf, doc, "", 64)
	if err != nil {
		t.Fatalf("ExportSTL: %v", err)
	}
	if tris <= 0 || stlBuf.Len() != 84+tris*50 {
		t.Fatalf("unexpected STL output: tris=%d bytes=%d", tris, stlBuf.Len())
	}
}

func TestLuaSandboxRejectsUnsafeAndInvalidScripts(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		code string
		want string
	}{
		{"no_register", `local sdf = require("sdf"); local s = sdf.sphere(4)`, "sdf.register"},
		{"bad_require", `local os = require("os")`, "not available"},
		{"nil_io", `io.open("/etc/passwd")`, "attempt to index a non-table object"},
		{"negative_radius", `local sdf = require("sdf"); sdf.register("bad", sdf.sphere(-2))`, "zero or negative"},
		{"register_2d_error", `local sdf = require("sdf"); sdf.register("flat", sdf.circle(5))`, "extrude"},
	}
	for _, tc := range cases {
		_, err := EvaluateLua(ctx, tc.code)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got err=%v, want substring %q", tc.name, err, tc.want)
		}
	}
}

func TestLua51ErrorContextHintsTwoArgAtanAndMultiFenceExtract(t *testing.T) {
	ctx := context.Background()

	// 1. Lua 5.3 floor-division `//` syntax error produces numbered `>>` context + math.floor hint.
	badLua53 := "local sdf = require(\"sdf\")\nlocal r = 12\nlocal half = r // 2\nsdf.register(\"s\", sdf.sphere(half))"
	_, err := EvaluateLua(ctx, badLua53)
	if err == nil || !strings.Contains(err.Error(), ">>   3 |") || !strings.Contains(err.Error(), "math.floor") {
		t.Fatalf("expected numbered line 3 snippet + Lua 5.1 math.floor hint, got:\n%v", err)
	}

	// 2. Two-argument math.atan(y, x) works just like Lua 5.3+.
	atanScript := `local sdf = require("sdf")
local ang = math.atan(1.0, 1.0)
assert(math.abs(ang - math.pi / 4) < 1e-6, "expected pi/4")
sdf.register("rod", sdf.cylinder(2, 10):rotate_z(ang))`
	if _, err := EvaluateLua(ctx, atanScript); err != nil {
		t.Fatalf("expected 2-arg math.atan(y, x) to succeed: %v", err)
	}

	// 3. Multi-fence ExtractLua selects the block containing sdf.register.
	multi := "Example snippet:\n```lua\n-- snippet\nlocal x = 1\n```\nFull script:\n```lua\nlocal sdf = require(\"sdf\")\nsdf.register(\"ok\", sdf.sphere(5))\n```"
	extracted, err := ExtractLua(multi)
	if err != nil || !strings.Contains(extracted, "sdf.register") {
		t.Fatalf("expected sdf.register block, got %q (err=%v)", extracted, err)
	}

	// 4. Conversational prose + leaked <function=...> tags are stripped and NOT mistaken for Lua CAD.
	proseWithLeak := "I'll save those parametric CAD modules to the library for future use.\n\n<function=lib_list>\n</function>"
	cleaned, err := ExtractLua(proseWithLeak)
	if err != nil {
		t.Fatalf("ExtractLua prose: %v", err)
	}
	if strings.Contains(cleaned, "<function=") || LooksLikeLuaCAD(cleaned) {
		t.Fatalf("expected prose without sdf.* not to look like Lua CAD, got %q", cleaned)
	}
}

func TestParametricLibraryBuiltinsConfinedOSRootAndTools(t *testing.T) {
	ctx := context.Background()

	// 1. Built-in std.* modules work out of the box via require(...).
	builtinAssembly := `local sdf = require("sdf")
local fast = require("std.fasteners")
local enc  = require("std.enclosures")
local gear = require("std.gears")

local shell = enc.hollow_box({ w = 52, d = 40, h = 20, wall = 2.5, r = 3 })
  :union(enc.pcb_standoffs({ span_x = 40, span_y = 28, z_base = -8, h = 5 }))
  :difference(enc.vent_grille({ slots = 4, slot_w = 22, z = 0, span_y = 20 }))
  :difference(fast.bolt_circle({ count = 4, orbit_r = 14, clearance_d = 3.2, h = 30 }))

local pinion = gear.spur_gear({ teeth = 12, pitch_r = 10, thickness = 5, bore_d = 4 }):translate(0, 0, 14)
local bush   = gear.flanged_bushing({ bore_d = 4, body_od = 8, h = 6 }):translate(0, 0, 22)

sdf.part("enclosure", shell, "#60A5FA")
sdf.part("pinion", pinion, "#F59E0B")
sdf.part("bushing", bush, "#4ADE80")
`
	doc, err := EvaluateLua(ctx, builtinAssembly)
	if err != nil {
		t.Fatalf("EvaluateLua builtin std.* modules: %v", err)
	}
	if len(doc.Parts) != 3 {
		t.Fatalf("expected 3 parts from std.* assembly, got %d", len(doc.Parts))
	}

	// 2. Lazy directory creation + cross-node reader/writer sharing via *os.Root.
	libRoot := filepath.Join(t.TempDir(), "nested", "cadlib")
	readerLib, err := NewLibrary(LibraryConfig{Root: libRoot, AllowWrite: false})
	if err != nil {
		t.Fatalf("NewLibrary reader: %v", err)
	}
	defer func() { _ = readerLib.Close() }()

	writerLib, err := NewLibrary(LibraryConfig{Root: libRoot, AllowWrite: true})
	if err != nil {
		t.Fatalf("NewLibrary writer: %v", err)
	}
	defer func() { _ = writerLib.Close() }()

	if _, statErr := os.Stat(libRoot); !os.IsNotExist(statErr) {
		t.Fatalf("expected lazy root dir NOT to exist before first write, statErr=%v", statErr)
	}

	// Reject traversal, reserved names, syntax errors, and missing module return tables.
	for _, badName := range []string{"../escape", "sdf", "std.custom", "bad/.."} {
		if _, wErr := writerLib.WriteModule(ctx, badName, "local M = {}\nreturn M"); wErr == nil {
			t.Fatalf("expected WriteModule(%q) to fail confinement/validation", badName)
		}
	}
	if _, wErr := writerLib.WriteModule(ctx, "broken.syntax", "local x = 10 // 2\nreturn {}"); wErr == nil {
		t.Fatal("expected Lua 5.3 // syntax error in module validation")
	}
	if _, wErr := writerLib.WriteModule(ctx, "broken.noreturn", "local x = 42"); wErr == nil {
		t.Fatal("expected module without returned table/function to fail validation")
	}

	// 3. Exercise LLM tools (lib_write, lib_list, lib_search, lib_edit with [upto], lib_read, lua_replace with [upto]).
	draft := NewDraftWithLibrary("", writerLib, nil)
	tools := BuildToolsWithLibrary(draft, writerLib)
	toolMap := make(map[string]llm.Tool, len(tools))
	for _, tl := range tools {
		toolMap[tl.Name] = tl
	}
	callTool := func(name, inputJSON string) string {
		t.Helper()
		resp, cErr := toolMap[name].Run(ctx, inputJSON)
		if cErr != nil {
			t.Fatalf("tool %s Run err: %v", name, cErr)
		}
		return resp
	}

	nemaSrc := `-- Parametric NEMA-17 stepper motor mount
local sdf = require("sdf")
local M = {}

function M.plate(opts)
  opts = opts or {}
  local w = opts.w or 42.3
  local t = opts.thickness or 5.0
  local pilot_r = opts.pilot_r or 11.2
  local body = sdf.rounded_box(w, w, t, 3.0)
  return body:difference(sdf.cylinder(pilot_r, t + 4.0))
end

return M
`
	writeOut := callTool("lib_write", `{"module":"motors.nema17","content":`+jsonQuoteTest(nemaSrc)+`}`)
	if !strings.Contains(writeOut, "Saved parametric module") {
		t.Fatalf("unexpected lib_write output: %s", writeOut)
	}
	if _, statErr := os.Stat(filepath.Join(libRoot, "motors", "nema17.lua")); statErr != nil {
		t.Fatalf("expected motors/nema17.lua on disk: %v", statErr)
	}

	// Edit using ds4-go style [upto] anchor!
	editOut := callTool("lib_edit", `{
		"module": "motors.nema17",
		"old": "  local w = opts.w or 42.3[upto]  return body:difference(sdf.cylinder(pilot_r, t + 4.0))",
		"new": "  local w = opts.w or 42.3\n  local t = opts.thickness or 6.5\n  local pilot_r = opts.pilot_r or 11.2\n  local body = sdf.rounded_box(w, w, t, 3.5)\n  return body:difference(sdf.cylinder(pilot_r, t + 4.0))"
	}`)
	if !strings.Contains(editOut, "Updated parametric module") {
		t.Fatalf("unexpected lib_edit [upto] output: %s", editOut)
	}

	searchOut := callTool("lib_search", `{"query":"thickness or 6.5"}`)
	if !strings.Contains(searchOut, "motors.nema17") {
		t.Fatalf("expected lib_search hit in motors.nema17, got: %s", searchOut)
	}

	// Verify readerLib (opened BEFORE libRoot existed!) immediately resolves motors.nema17 via lazy os.OpenRoot!
	sceneCode := `local sdf = require("sdf")
local nema = require("motors.nema17")
local mount = nema.plate({ thickness = 8.0 })
sdf.register("nema_mount", mount)
`
	sceneDoc, err := EvaluateLuaWithOptions(ctx, sceneCode, EvalOptions{Library: readerLib})
	if err != nil {
		t.Fatalf("readerLib EvaluateLuaWithOptions: %v", err)
	}
	if len(sceneDoc.Parts) != 1 || sceneDoc.Parts[0].Name != "nema_mount" {
		t.Fatalf("unexpected scene parts: %+v", sceneDoc.Parts)
	}

	// Verify Draft.Replace [upto] anchor in scene script too.
	if wRes := draft.Write(ctx, sceneCode); !strings.HasPrefix(wRes, "Valid:") {
		t.Fatalf("draft.Write: %s", wRes)
	}
	if rRes := draft.Replace(ctx,
		"local nema = require(\"motors.nema17\")[upto]sdf.register(\"nema_mount\", mount)",
		"local nema = require(\"motors.nema17\")\nlocal mount = nema.plate({ w = 46.0, thickness = 7.0 })\nsdf.register(\"nema_mount\", mount)"); !strings.HasPrefix(rRes, "Valid:") {
		t.Fatalf("draft.Replace with [upto]: %s", rRes)
	}

	// 4. Circular require detection & symlink escape rejection.
	memLib := NewMemoryLibrary(false)
	memLib.memMods["cycle.a"] = `local b = require("cycle.b"); return b`
	memLib.memMods["cycle.b"] = `local a = require("cycle.a"); return a`
	_, cErr := EvaluateLuaWithOptions(ctx, `local sdf = require("sdf"); local a = require("cycle.a"); sdf.register("x", sdf.sphere(4))`, EvalOptions{Library: memLib})
	if cErr == nil || !strings.Contains(cErr.Error(), "circular require") {
		t.Fatalf("expected circular require error, got: %v", cErr)
	}

	outsideFile := filepath.Join(t.TempDir(), "secret.lua")
	_ = os.WriteFile(outsideFile, []byte("return {}"), 0o644)
	if symErr := os.Symlink(outsideFile, filepath.Join(libRoot, "motors", "escape.lua")); symErr == nil {
		if _, _, _, rErr := readerLib.ResolveSource("motors.escape"); rErr == nil {
			t.Fatal("expected symlink inside os.Root library to be rejected")
		}
		_ = os.Remove(filepath.Join(libRoot, "motors", "escape.lua"))
	}

	// 5. WrapSceneAsModule converts a top-level procedural scene into a reusable require(...) module.
	wrapped := WrapSceneAsModule("saved.gear", ProceduralLua("14-tooth spur gear"))
	if _, wErr := writerLib.WriteModule(ctx, "saved.gear", wrapped); wErr != nil {
		t.Fatalf("WriteModule wrapped scene: %v", wErr)
	}
	reuseDoc, err := EvaluateLuaWithOptions(ctx, `local sdf = require("sdf")
local g = require("saved.gear")
sdf.register("double_gear", g.build({ z = -4 }):union(g.build({ scale = 0.7, z = 4 })))`, EvalOptions{Library: readerLib})
	if err != nil || len(reuseDoc.Parts) != 1 {
		t.Fatalf("expected wrapped scene module to compose cleanly, err=%v", err)
	}
}

func jsonQuoteTest(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
