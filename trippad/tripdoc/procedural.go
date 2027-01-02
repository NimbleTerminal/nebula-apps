// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// ProceduralPreset deterministically synthesizes a rich, valid animated WGSL
// shader + slider parameter set from prompt for offline (--no-engine / mock) runs.
func ProceduralPreset(prompt string) Preset {
	lower := strings.ToLower(strings.TrimSpace(prompt))
	sum := sha256.Sum256([]byte(lower))
	seed := int(sum[0])

	for _, name := range []string{"plasma", "kaleidoscope", "tunnel", "fbm-warp", "feedback-vortex"} {
		if strings.Contains(lower, name) {
			if p, ok := StarterByName(name); ok {
				return p
			}
		}
	}

	switch {
	case strings.Contains(lower, "grid") || strings.Contains(lower, "synthwave") || strings.Contains(lower, "horizon") || strings.Contains(lower, "cyber"):
		return Preset{
			Name: "synthwave-horizon",
			Params: []Param{
				{Name: "speed", Min: 0.0, Max: 4.0, Step: 0.05, Default: 1.2},
				{Name: "grid_density", Min: 2.0, Max: 24.0, Step: 0.5, Default: 9.0},
				{Name: "sun_size", Min: 0.15, Max: 0.85, Step: 0.02, Default: 0.42},
				{Name: "glow", Min: 0.1, Max: 2.5, Step: 0.05, Default: 1.15},
				{Name: "hue", Min: 0.0, Max: 1.0, Step: 0.01, Default: 0.82},
			},
			Shader: `let t = uni.time * p_speed();
let sky = mix(vec3<f32>(0.05, 0.02, 0.14), vec3<f32>(0.42, 0.08, 0.36), clamp(uv.y * 0.6 + 0.5, 0.0, 1.0));
let sunCenter = vec2<f32>(0.0, 0.24);
let sd = length(uv - sunCenter);
let bands = step(0.22, fract((uv.y - 0.05) * 18.0 + t * 0.25));
let sunMask = smoothstep(p_sun_size(), p_sun_size() - 0.02, sd) * mix(1.0, bands, smoothstep(0.28, -0.05, uv.y));
let sunCol = mix(vec3<f32>(1.0, 0.22, 0.58), vec3<f32>(1.0, 0.86, 0.24), clamp((uv.y - 0.02) * 2.2, 0.0, 1.0));
var col = sky + sunCol * sunMask + palette(p_hue()) * (0.14 / max(0.06, sd)) * p_glow() * 0.35;
if (uv.y < -0.02) {
	let z = 1.0 / max(0.03, -uv.y);
	let gx = abs(fract(uv.x * z * p_grid_density() * 0.18) - 0.5);
	let gz = abs(fract(z * p_grid_density() * 0.12 - t) - 0.5);
	let line = 1.0 - smoothstep(0.0, 0.06, min(gx, gz));
	let fade = exp(-z * 0.09);
	col = mix(vec3<f32>(0.03, 0.02, 0.09), palette(p_hue() + z * 0.02) * p_glow(), line * fade);
}
return col;`,
		}

	case strings.Contains(lower, "voronoi") || strings.Contains(lower, "cell") || strings.Contains(lower, "crystal") || strings.Contains(lower, "mosaic"):
		return Preset{
			Name: "crystalline-cells",
			Params: []Param{
				{Name: "speed", Min: 0.0, Max: 3.5, Step: 0.05, Default: 0.9},
				{Name: "cells", Min: 2.0, Max: 14.0, Step: 0.25, Default: 5.5},
				{Name: "edge", Min: 0.02, Max: 0.4, Step: 0.01, Default: 0.12},
				{Name: "tint", Min: 0.0, Max: 1.0, Step: 0.01, Default: 0.38},
			},
			Shader: `let t = uni.time * p_speed();
let p = uv * p_cells();
let ip = floor(p);
let fp = fract(p);
var best1 = 8.0;
var best2 = 8.0;
var cellId = 0.0;
for (var y = -1; y <= 1; y = y + 1) {
	for (var x = -1; x <= 1; x = x + 1) {
		let g = vec2<f32>(f32(x), f32(y));
		let n = ip + g;
		let h1 = hash(n);
		let h2 = hash(n + vec2<f32>(19.3, 47.1));
		let off = 0.5 + 0.42 * sin(vec2<f32>(h1, h2) * 6.28318 + vec2<f32>(t, t * 1.17));
		let d = length(g + off - fp);
		if (d < best1) {
			best2 = best1;
			best1 = d;
			cellId = h1;
		} else if (d < best2) {
			best2 = d;
		}
	}
}
let border = 1.0 - smoothstep(0.0, p_edge(), best2 - best1);
let base = palette(cellId + p_tint() + t * 0.05) * (0.45 + 0.55 * (1.0 - best1));
return mix(base, vec3<f32>(0.96, 0.98, 1.0), border * 0.85);`,
		}

	case strings.Contains(lower, "trail") || strings.Contains(lower, "feedback") || strings.Contains(lower, "fluid") || strings.Contains(lower, "smoke"):
		p, _ := StarterByName("feedback-vortex")
		return p

	default:
		lobes := 5 + (seed % 5)
		hue := float32(seed%100) / 100.0
		return Preset{
			Name: fmt.Sprintf("nebula-bloom-%d", lobes),
			Params: []Param{
				{Name: "speed", Min: 0.0, Max: 4.0, Step: 0.05, Default: 1.1},
				{Name: "scale", Min: 0.4, Max: 6.0, Step: 0.1, Default: 2.1},
				{Name: "lobes", Min: 2.0, Max: 12.0, Step: 1.0, Default: float32(lobes)},
				{Name: "warp", Min: 0.0, Max: 3.0, Step: 0.05, Default: 1.15},
				{Name: "color", Min: 0.0, Max: 1.0, Step: 0.01, Default: hue},
				{Name: "trail", Min: 0.0, Max: 0.90, Step: 0.02, Default: 0.45},
			},
			Shader: `let t = uni.time * p_speed();
let p = rot2d(t * 0.12) * uv * p_scale();
let r = length(p);
let a = atan2(p.y, p.x);
let n = fbm(p * 1.4 + vec2<f32>(cos(t * 0.3), sin(t * 0.25)) * p_warp());
let petals = 0.5 + 0.5 * cos(a * p_lobes() + r * 4.5 - t * 2.2 + n * 4.0);
let glow = 0.22 / max(0.08, abs(r - 0.65 - 0.18 * sin(a * p_lobes() - t)));
let fresh = palette(n * 0.8 + petals * 0.35 + p_color() - t * 0.06) * (0.35 + 0.55 * petals + 0.35 * glow);
let prev = sampleFeedback(frag_uv(uv * 0.992)).rgb;
return mix(fresh, prev, p_trail());`,
		}
	}
}

// ProceduralRawWGSL formats ProceduralPreset(prompt) as raw WGSL with `// @name`
// and `// @param` header directives for tool-free small-model pipelines.
func ProceduralRawWGSL(prompt string) string {
	p := ProceduralPreset(prompt)
	var b strings.Builder
	fmt.Fprintf(&b, "// @name %s\n", p.Name)
	for _, d := range p.Params {
		fmt.Fprintf(&b, "// @param %s %g %g %g %g\n", d.Name, d.Min, d.Max, d.Step, d.Default)
	}
	b.WriteString(p.Shader)
	return b.String()
}
