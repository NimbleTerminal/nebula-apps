// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import "strings"

func defaultStarterParams() []Param {
	return []Param{
		{Name: "speed", Min: 0.0, Max: 4.0, Step: 0.05, Default: 1.0},
		{Name: "scale", Min: 0.2, Max: 8.0, Step: 0.1, Default: 2.5},
		{Name: "color", Min: 0.0, Max: 1.0, Step: 0.01, Default: 0.1},
		{Name: "warp", Min: 0.0, Max: 3.0, Step: 0.05, Default: 0.8},
	}
}

// Starters returns trippad's curated built-in animated WGSL presets (preserving
// the four original fantasy-apps/trippad starters plus a feedback-trail preset).
func Starters() []Preset {
	return []Preset{
		{
			Name:   "plasma",
			Params: defaultStarterParams(),
			Shader: `let t = uni.time * p_speed();
let p = uv * p_scale();
let v = sin(p.x * 3.0 + t) + sin(p.y * 4.0 - t) + sin(length(p) * 3.0 + t * p_warp());
return palette(v * 0.18 + p_color());`,
		},
		{
			Name:   "kaleidoscope",
			Params: defaultStarterParams(),
			Shader: `let t = uni.time * p_speed();
let p = rot2d(t * 0.2) * uv * p_scale();
let a = atan2(p.y, p.x);
let r = length(p);
let v = sin(cos(a * 8.0) * r * 3.0 + p_warp() * sin(r * 4.0 - t)) + cos(r * 5.0 - t);
return palette(v * 0.25 + p_color() + t * 0.07);`,
		},
		{
			Name:   "tunnel",
			Params: defaultStarterParams(),
			Shader: `let t = uni.time * p_speed();
let p = uv * p_scale();
let r = max(length(p), 0.03);
let a = atan2(p.y, p.x);
let v = 1.0 / r + t + p_warp() * sin(a * 6.0 + t);
return palette(v * 0.25 + p_color()) * smoothstep(0.03, 0.4, r);`,
		},
		{
			Name:   "fbm-warp",
			Params: defaultStarterParams(),
			Shader: `let t = uni.time * p_speed();
let p = uv * p_scale();
let q = vec2<f32>(fbm(p + vec2<f32>(t * 0.2, 0.0)), fbm(p + vec2<f32>(4.7, -t * 0.15)));
let v = fbm(p + q * p_warp() * 4.0 + vec2<f32>(t * 0.1));
return palette(v * 2.0 + p_color());`,
		},
		{
			Name: "feedback-vortex",
			Params: []Param{
				{Name: "speed", Min: 0.0, Max: 4.0, Step: 0.05, Default: 1.15},
				{Name: "scale", Min: 0.4, Max: 6.0, Step: 0.1, Default: 2.2},
				{Name: "trail", Min: 0.0, Max: 0.92, Step: 0.02, Default: 0.62},
				{Name: "twist", Min: -2.0, Max: 2.0, Step: 0.05, Default: 0.45},
				{Name: "color", Min: 0.0, Max: 1.0, Step: 0.01, Default: 0.22},
			},
			Shader: `let t = uni.time * p_speed();
let p = uv * p_scale();
let r = length(p);
let swirl = rot2d(p_twist() * 0.06 / max(0.25, r)) * uv * 0.985;
let prev = sampleFeedback(frag_uv(swirl)).rgb;
let wave = 0.5 + 0.5 * cos(8.0 * r - t * 2.6 + fbm(p * 1.8 + vec2<f32>(t * 0.25)) * 3.5);
let fresh = palette(wave * 0.65 + p_color() - t * 0.08) * (0.35 + 0.75 * wave);
return mix(fresh, prev, p_trail());`,
		},
	}
}

// Starter returns the idx-th starter preset (wrapping modulo len(Starters())).
func Starter(idx int) Preset {
	list := Starters()
	n := len(list)
	i := ((idx % n) + n) % n
	return clonePreset(list[i])
}

// StarterByName looks up a built-in starter preset by case-insensitive name.
func StarterByName(name string) (Preset, bool) {
	target := strings.ToLower(strings.TrimSpace(name))
	for _, s := range Starters() {
		if strings.ToLower(s.Name) == target {
			return clonePreset(s), true
		}
	}
	return Preset{}, false
}
