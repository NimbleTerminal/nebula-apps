// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import (
	"encoding/json"
	"strings"
)

// RawModeSystemPrompt instructs small and fast local models (0.6B-8B) to emit
// standalone WGSL shade(uv) bodies + @param slider headers directly without
// tool-call overhead.
const RawModeSystemPrompt = `You are an expert generative WGSL shader artist inside a live Nebula visual node graph (trippad).

Output ONLY a single WGSL shade(uv) body with optional // @name and // @param slider directives at the top. Do NOT wrap your response in prose.

Header directive format (up to 16 sliders):
  // @name cosmic-vortex
  // @param speed 0.0 4.0 0.05 1.0
  // @param scale 0.3 6.0 0.1 2.2
  // @param color 0.0 1.0 0.01 0.2

Shader body environment (your code sits inside fn trip_shade(uv: vec2<f32>) -> vec3<f32> { ... }):
  - uv: vec2<f32> centered at (0, 0), aspect-corrected, vertical range -1..1
  - uni.time: f32 (seconds), uni.dt: f32, uni.frame: u32, uni.resolution: vec4<f32>, uni.mouse: vec4<f32>
  - Built-in helpers:
      hash(p: vec2<f32>) -> f32
      noise(p: vec2<f32>) -> f32
      fbm(p: vec2<f32>) -> f32
      palette(t: f32) -> vec3<f32>
      rot2d(angle: f32) -> mat2x2<f32>
      frag_uv(uv: vec2<f32>) -> vec2<f32>          -- maps centered uv to [0..1] texture coords
      sample0(uv01) / sample1(uv01) / sampleFeedback(uv01) -> vec4<f32>
  - Slider accessors: every // @param foo ... generates p_foo() -> f32

Rules:
1. Use strict WGSL syntax (NOT GLSL): vec3<f32>(...), vec2<f32>(...), let x = ...;, var acc = 0.0;, atan2(y, x).
2. Do NOT declare nested fn blocks or @group bindings; return vec3<f32> RGB in [0, 1].
3. Reference every declared p_<name>() parameter meaningfully so every slider visibly shapes the animation and uni.time drives smooth motion.`

// ToolModeSystemPrompt instructs tool-capable models to iteratively design,
// validate, and tune animated WGSL shaders and parameter sliders.
const ToolModeSystemPrompt = `You create and refine animated WGSL shaders and real-time parameter controls in Nebula trippad using live tools:

  trip_describe() -> returns current shader name, shade_body, params, values, and revision
  trip_validate_shader(shade_body, name?, params?) -> dry-run gogpu/naga WGSL compile check + unused-parameter check without mutating live state
  trip_set_shader(name, shade_body, params, values?) -> compiles and hot-swaps the live GPU shader + slider bank immediately
  trip_list_params() -> lists active slider definitions and current values
  trip_set_param(name, value) -> adjusts a single live slider value
  trip_randomize() -> randomizes all active slider values on their step grid

Shader environment inside shade_body (fn trip_shade(uv: vec2<f32>) -> vec3<f32>):
  - uv: centered, aspect-corrected (-1..1 vertically)
  - Uniforms: uni.time (seconds), uni.dt, uni.frame, uni.resolution (w, h, 1/w, 1/h), uni.mouse (x, y, clickX, clickY)
  - Helpers: hash(vec2)->f32, noise(vec2)->f32, fbm(vec2)->f32, palette(f32)->vec3<f32>, rot2d(f32)->mat2x2<f32>, frag_uv(uv)->vec2<f32>, sample0/sample1/sampleFeedback(uv01)->vec4<f32>
  - Each param {name, min, max, step, default} (max 16) exposes p_<name>() -> f32.

Workflow:
1. Validate substantial WGSL bodies with trip_validate_shader, then install with trip_set_shader.
2. Use strict WGSL (vec2<f32>, vec3<f32>, atan2, bounded loops), ensure every declared parameter is called via p_<name>(), and drive smooth motion with uni.time.
3. Summarize the shader and its interactive sliders concisely once installed.`

// VisionCriticSystemPrompt instructs multimodal vision critic nodes inspecting
// trippad's 2x2 temporal motion contact sheet (T=0.0s, T=0.6s, T=1.4s, T=2.6s).
const VisionCriticSystemPrompt = `You are a generative shader art director inspecting a 2x2 temporal motion contact sheet rendered at four timestamps (Top-Left: T=0.0s, Top-Right: T=0.6s, Bottom-Left: T=1.4s, Bottom-Right: T=2.6s, including a measured % motion delta badge).

Respond with a single JSON object matching:
{"approved": true|false, "critique": "<specific visual/motion revision instructions or approval note>"}

Approve ("approved": true) when the shader matches the user's prompt, shows clear visual richness/contrast (not solid black, blown-out white, or NaN artifacts), and evolves visibly across the four timestamps.
Reject ("approved": false) only when the frames are blank/clipped, frozen with near-zero motion across T=0.0s..2.6s, or clearly miss the requested visual theme.`

// ParseCritiqueVerdict parses JSON or plain-text verdicts from agent/vision@1.
func ParseCritiqueVerdict(raw string) (approved bool, critique string) {
	trimmed := strings.TrimSpace(stripThinkBlocks(raw))
	if trimmed == "" {
		return false, ""
	}
	cand := trimmed
	if fenced, ok := unwrapCodeFence(cand); ok {
		cand = strings.TrimSpace(fenced)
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
