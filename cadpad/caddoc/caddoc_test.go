package caddoc

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"nimbleterminal.dev/nebula"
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
