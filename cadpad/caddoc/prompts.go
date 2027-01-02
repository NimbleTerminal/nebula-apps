// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"encoding/json"
	"strings"
)

// RawModeSystemPrompt instructs small and fast local models (0.6B-8B) to emit
// standalone Lua SDF scripts directly without tool-call overhead.
const RawModeSystemPrompt = `You are an expert parametric 3D CAD engineer inside a live Nebula visual node graph.

Output ONLY a single complete, runnable Lua script using the built-in "sdf" module (backed by gsdf + forge/threads + forge/textsdf). Do NOT wrap your response in prose.

Available sandboxed Lua API (no os/io/filesystem):
  local sdf = require("sdf")

  -- 3D Primitives (centered at origin):
  sdf.sphere(radius)
  sdf.box(x, y, z [, round])            -- round >= 0 fillets edges
  sdf.cylinder(radius, height [, round]) -- axis along Z
  sdf.torus(major_radius, minor_radius)  -- lies in XY plane
  sdf.hex_prism(face_to_face, height)
  sdf.tri_prism(tri_height, extrude_z)
  sdf.box_frame(x, y, z, frame_thickness)

  -- Mechanical Fasteners, Threads & Knurling (gsdf/forge/threads):
  sdf.bolt({ m = 6, total_length = 18, shank_length = 6, style = "hex" }) -- or d=..., pitch=...
  sdf.nut({ m = 6, style = "hex" })                                       -- styles: "hex", "knurl", "circular"
  sdf.thread_iso(d, pitch, length [, external_bool])                      -- e.g. sdf.thread_iso(3.0, 0.5, 8.0, false) for tapped M3 cutter
  sdf.thread_acme(d, pitch, length) / sdf.thread_uts(d, tpi, length [, ext]) / sdf.thread_npt(nominal_in, length)
  sdf.hex_head(radius, height [, round_neg, round_pos])
  sdf.knurl_head(radius, height [, pitch]) / sdf.knurl({ radius = 8, length = 12, pitch = 2 })

  -- 2D Profiles, Sketcher & ISO-3098 Engraving Text (-> :extrude(h) or :revolve([offset])):
  sdf.circle(r), sdf.rect(x, y [, round]), sdf.hexagon(side), sdf.octagon(r), sdf.triangle2d(h)
  sdf.diamond2d(w, h), sdf.rounded_x(w, thick), sdf.ellipse(a, b), sdf.arc(r, angle_rad, thick)
  sdf.line2d(x0, y0, x1, y1, width), sdf.lines2d({{x0,y0},{x1,y1},...}, width)
  sdf.bezier2d(ax, ay, bx, by, cx, cy, thick), sdf.polygon({{x1,y1},{x2,y2},{x3,y3},...})
  sdf.sketch():xy(x,y):smooth(r[,facets]):chamfer(sz):arc(r[,facets]):rel_xy(dx,dy):polygon()
  sdf.text("REV-A", height)             -- ISO-3098 technical font (2D -> :extrude(depth))

  -- Combinators, Modifiers & Introspection on SDF3 s (2D profiles also have union/diff/intersect/translate/rotate/scale/offset/shell/array/circ_array/extrude/revolve/bounds):
  s:union(other, ...) / s:diff(other) / s:intersect(other) / s:xor(other)
  s:k(blend_radius)                      -- smooth fillet radius applied to next 3D boolean! e.g. a:k(0.8):union(b)
  s:translate(dx, dy, dz) / s:ground([z0]) / s:center_xy()
  s:scale(factor) / s:mirror(mx, my, mz)
  s:rotate_x(radians) / s:rotate_y(radians) / s:rotate_z(radians) / s:rotate(radians, ax, ay, az)
  s:offset(delta) / s:shell(wall_thickness) / s:elongate(ex, ey, ez) / s:twist(k)
  s:array(nx, ny, nz, sx, sy, sz) / s:circ_array(count [, div])
  s:bounds()                             -- returns { min={x,y,z}, max={x,y,z}, size={x,y,z}, center={x,y,z}, diag=d }

  -- Register 1..32 named parts for rendering (optional #RRGGBB or color name):
  sdf.register("part_name", shape [, "#38bdf8"])

  -- Parametric Module Libraries (require("<module>")):
  -- Built-in standard modules: "std.fasteners", "std.enclosures", "std.gears" (plus any saved workspace modules listed below).

Rules:
1. Strict Lua 5.1 syntax ONLY (use -- comments, ~= not !=, math.floor(a / b) not //, x = x + 1 not +=, no continue/goto/bitwise ops, and colon :method(...) on shapes).
2. All radii, dimensions, and blend radii MUST be strictly positive numbers.
3. Always call sdf.register(...) at least once before the script ends (2D shapes must be converted to 3D via :extrude(h) or :revolve(offset) before registering).
4. Use s:bounds() / s:ground() to align mating parts cleanly, and use distinct colors when registering multi-part assemblies.`

// ToolModeSystemPrompt instructs tool-capable models to iteratively author,
// execute, inspect bounding boxes, and refine Lua SDF models.
const ToolModeSystemPrompt = `You are a parametric 3D CAD engineer with tools to draft, edit, and execute Lua SDF scripts live in Nebula:

  lua_clear() -> clears an empty draft
  lua_read(start_line?, end_line?) -> reads draft lines numbered "NNN | code"
  lua_write(content) -> writes/replaces the draft Lua script and immediately evaluates it
  lua_replace(target, replacement) -> surgical edit (supports [upto] between unique head/tail anchors) and immediate evaluation
  lua_run() -> executes the current draft in the sandboxed gsdf VM and reports registered parts, bounding boxes, and any errors
  lib_list() / lib_read(module) / lib_search(query) -> inspect reusable parametric CAD modules (std.* built-ins + saved library modules)
  lib_write(module, content) / lib_edit(module, old, new) -> save or update reusable parametric Lua modules (ending with "return M") for require("<module>")!

Sandbox API inside your Lua script:
  local sdf = require("sdf")
  3D Primitives: sdf.sphere(r), sdf.box(x,y,z[,round]), sdf.cylinder(r,h[,round]), sdf.torus(major,minor), sdf.hex_prism(f2f,h), sdf.tri_prism(h,ext), sdf.box_frame(x,y,z,t)
  Fasteners & Threads: sdf.bolt({m=6, total_length=18, shank_length=6, style="hex"}), sdf.nut({m=6}), sdf.thread_iso(d,pitch,len[,ext]), sdf.thread_acme(d,p,len), sdf.thread_npt(nom,len), sdf.hex_head(r,h), sdf.knurl_head(r,h[,p]), sdf.knurl({radius=8,length=12,pitch=2})
  2D + Sketch + Text: sdf.circle(r), sdf.rect(x,y[,round]), sdf.hexagon(s), sdf.octagon(r), sdf.triangle2d(h), sdf.diamond2d(w,h), sdf.rounded_x(w,t), sdf.ellipse(a,b), sdf.arc(r,rad,t), sdf.line2d(x0,y0,x1,y1,w), sdf.lines2d(pts,w), sdf.bezier2d(ax,ay,bx,by,cx,cy,t), sdf.polygon(pts), sdf.sketch():xy(x,y):smooth(r[,facets]):chamfer(s):polygon(), sdf.text("LABEL", height) -> :extrude(h) or :revolve([offset])
  3D Methods: :union(...), :diff(b), :intersect(b), :xor(b), :k(smooth_r), :translate(x,y,z), :ground([z]), :center_xy(), :scale(f), :mirror(mx,my,mz), :rotate_x/y/z(rad), :rotate(rad,ax,ay,az), :offset(d), :shell(t), :elongate(x,y,z), :twist(k), :array(nx,ny,nz,sx,sy,sz), :circ_array(n[,div]), :bounds(), :size(), :center()
  Publish: sdf.register("name", shape [, "#RRGGBB"])

Workflow:
1. Write clean parametric Lua 5.1 via lua_write (strict Lua 5.1: use -- comments, ~= not !=, math.floor(a/b) not //, no += or continue, and colon shape:method(...); every valid run streams live 3D geometry to the WebGPU viewport!).
2. Query :bounds() / print(...) to verify mating clearances; if an error occurs, fix it surgically with lua_replace or lua_write until it reports "Valid:".
3. Once lua_write / lua_run reports "Valid:", summarize the finished part concisely.`

// BuildSystemPrompt appends the active Library's parametric module catalog to basePrompt.
func BuildSystemPrompt(basePrompt string, lib *Library) string {
	if lib == nil {
		lib = DefaultReadOnlyLibrary()
	}
	idx := lib.PromptIndex()
	if idx == "" {
		return basePrompt
	}
	return basePrompt + "\n\n" + idx
}

// VisionCriticSystemPrompt instructs multimodal vision critic nodes
// (agent/vision@1) inspecting cadpad's 2x2 contact sheet raster
// (3D ISO + XY TOP + XZ FRONT + YZ SIDE).
const VisionCriticSystemPrompt = `You are a senior mechanical CAD reviewer inspecting a 2x2 CAD contact sheet (Top-Left: 3D ISO with bounding-box dimensions; Top-Right: XY TOP midplane cross-section; Bottom-Left: XZ FRONT midplane cross-section; Bottom-Right: YZ SIDE midplane cross-section) against the user's design prompt.

Respond with a single JSON object matching:
{"approved": true|false, "critique": "<specific geometric revision instructions or approval note>"}

Approve ("approved": true) when the 3D form and cross-sections match the requested geometry, holes/features align properly, and no unintended floating fragments or blind cuts appear.
Reject ("approved": false) only when concrete geometric defects are visible (misaligned holes, detached floating parts, missing features, inverted booleans), giving exact axis/dimension fixes.`

// ParseCritiqueVerdict parses JSON or plain-text verdicts from agent/vision@1.
func ParseCritiqueVerdict(raw string) (approved bool, critique string) {
	trimmed := strings.TrimSpace(stripThinkTags(raw))
	if trimmed == "" {
		return false, ""
	}
	cand := trimmed
	if fenced, ok := extractMarkdownFence(cand); ok {
		cand = fenced
	}
	if start := strings.IndexByte(cand, '{'); start >= 0 {
		if end := strings.LastIndexByte(cand, '}'); end > start {
			var obj struct {
				Approved *bool  `json:"approved"`
				Critique string `json:"critique"`
			}
			if json.Unmarshal([]byte(cand[start:end+1]), &obj) == nil && obj.Approved != nil {
				msg := strings.TrimSpace(obj.Critique)
				if msg == "" {
					msg = trimmed
				}
				return *obj.Approved, msg
			}
		}
	}
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "APPROVED") || strings.Contains(upper, "VERDICT: APPROVED") {
		return true, trimmed
	}
	return false, trimmed
}
