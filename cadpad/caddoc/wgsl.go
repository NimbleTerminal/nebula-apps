// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/chewxy/math32"
	"github.com/soypat/geometry/ms3"
	"github.com/soypat/gsdf/gpusdf/glbuild"
)

const sdfRaymarchKernelTemplate = `
struct RaymarchUniforms {
	eye: vec3<f32>,
	pad0: f32,
	fwd: vec3<f32>,
	pad1: f32,
	right: vec3<f32>,
	pad2: f32,
	up: vec3<f32>,
	tanHalfFov: f32,
	w: u32,
	h: u32,
	samples: u32,
	maxSteps: u32,
	eps: f32,
	farT: f32,
	floorZ: f32,
	showGrid: f32,
	sliceMin: vec4<f32>,
	sliceSpan: vec4<f32>,
};

@group(0) @binding(0) var<uniform> cam: RaymarchUniforms;
@group(0) @binding(1) var<storage, read_write> pixels: array<u32>;

%SDF_SCENE%

fn sdfDist(p: vec3<f32>) -> f32 {
	return sdfScene(p).w;
}

fn sdfNormal(p: vec3<f32>, eps: f32) -> vec3<f32> {
	let e = max(0.0005, eps * 0.75);
	let dx = sdfDist(p + vec3<f32>(e, 0.0, 0.0)) - sdfDist(p - vec3<f32>(e, 0.0, 0.0));
	let dy = sdfDist(p + vec3<f32>(0.0, e, 0.0)) - sdfDist(p - vec3<f32>(0.0, e, 0.0));
	let dz = sdfDist(p + vec3<f32>(0.0, 0.0, e)) - sdfDist(p - vec3<f32>(0.0, 0.0, e));
	let v = vec3<f32>(dx, dy, dz);
	let lenV = length(v);
	if (lenV < 1e-9) {
		return vec3<f32>(0.0, 0.0, 1.0);
	}
	return v / lenV;
}

fn packRGBA8(c: vec3<f32>) -> u32 {
	let r = u32(clamp(round(c.x * 255.0), 0.0, 255.0));
	let g = u32(clamp(round(c.y * 255.0), 0.0, 255.0));
	let b = u32(clamp(round(c.z * 255.0), 0.0, 255.0));
	return r | (g << 8u) | (b << 16u) | (255u << 24u);
}

fn shadeBackdrop(dir: vec3<f32>) -> vec3<f32> {
	let horizon = clamp(0.5 + 0.5 * dir.z, 0.0, 1.0);
	var bg = mix(vec3<f32>(0.055, 0.070, 0.105), vec3<f32>(0.105, 0.135, 0.195), horizon);
	if (cam.showGrid > 0.5 && dir.z < -0.02) {
		let tFloor = (cam.floorZ - cam.eye.z) / dir.z;
		if (tFloor > 0.0 && tFloor < cam.farT * 1.2) {
			let hit = cam.eye + dir * tFloor;
			let cell = max(0.25, (cam.farT / 36.0));
			let gx = abs(fract(hit.x / cell - 0.5) - 0.5) / max(0.002, abs(dir.z) * 0.08);
			let gy = abs(fract(hit.y / cell - 0.5) - 0.5) / max(0.002, abs(dir.z) * 0.08);
			let line = 1.0 - clamp(min(gx, gy), 0.0, 1.0);
			let fade = exp(-tFloor / max(1.0, cam.farT * 0.55));
			// Soft ambient shadow directly beneath the part on the CAD workplane
			let dShadow = sdfDist(vec3<f32>(hit.x, hit.y, hit.z + cell * 0.18));
			let ao = clamp(0.55 + 0.45 * clamp(dShadow / max(0.05, cell * 0.8), 0.45, 1.0), 0.45, 1.0);
			bg = bg * ao + vec3<f32>(0.16, 0.28, 0.44) * (line * 0.35 * fade);
		}
	}
	return bg;
}

fn shadeRay(u: f32, v: f32) -> vec3<f32> {
	let dir = normalize(cam.fwd + u * cam.right + v * cam.up);
	var t = 0.0;
	var hit = false;
	var hitSample = vec4<f32>(0.85, 0.95, 1.0, 0.0);
	for (var i = 0u; i < cam.maxSteps; i = i + 1u) {
		let p = cam.eye + t * dir;
		let s = sdfScene(p);
		if (s.w < cam.eps) {
			hit = true;
			hitSample = s;
			break;
		}
		t = t + s.w * 0.94;
		if (t > cam.farT) {
			break;
		}
	}
	if (!hit) {
		return shadeBackdrop(dir);
	}
	let p = cam.eye + t * dir;
	let n = sdfNormal(p, cam.eps);
	let keyDir = normalize(vec3<f32>(0.65, -0.55, 0.85));
	let fillDir = normalize(vec3<f32>(-0.75, 0.65, 0.25));
	let viewDir = -dir;
	let key = max(dot(n, keyDir), 0.0);
	let fill = max(dot(n, fillDir), 0.0);
	let hemi = 0.5 + 0.5 * n.z;
	let halfVec = normalize(keyDir + viewDir);
	let spec = pow(max(dot(n, halfVec), 0.0), 36.0) * 0.28;
	let rim = pow(clamp(1.0 - max(dot(n, viewDir), 0.0), 0.0, 1.0), 3.0) * 0.16;

	// Fast 2-tap SDF ambient occlusion for crisp CAD interior holes and fillets
	let aoStep = max(cam.eps * 8.0, cam.farT * 0.008);
	let aoD = sdfDist(p + n * aoStep);
	let ao = clamp(0.55 + 0.45 * clamp(aoD / aoStep, 0.0, 1.0), 0.55, 1.0);

	let lit = (0.20 + 0.12 * hemi + 0.68 * key + 0.22 * fill) * ao;
	return clamp(hitSample.rgb * lit + vec3<f32>(0.85, 0.94, 1.0) * (spec + rim), vec3<f32>(0.0), vec3<f32>(1.0));
}

@compute @workgroup_size(8, 8, 1)
fn main(@builtin(global_invocation_id) gid: vec3<u32>) {
	if (gid.x >= cam.w || gid.y >= cam.h) {
		return;
	}
	let sliceAxis = u32(round(cam.sliceSpan.w));
	if (sliceAxis > 0u) {
		let u = cam.sliceMin.x + ((f32(gid.x) + 0.5) / f32(cam.w)) * cam.sliceSpan.x;
		let v = cam.sliceMin.y + (1.0 - (f32(gid.y) + 0.5) / f32(cam.h)) * cam.sliceSpan.y;
		var p = vec3<f32>(u, v, cam.sliceMin.z);
		if (sliceAxis == 2u) {
			p = vec3<f32>(u, cam.sliceMin.z, v);
		} else if (sliceAxis == 3u) {
			p = vec3<f32>(cam.sliceMin.z, u, v);
		}
		let s = sdfScene(p);
		let d = s.w;
		let pxWorld = cam.sliceSpan.x / max(1.0, f32(cam.w));
		let onAxis = abs(u) < pxWorld * 0.8 || abs(v) < pxWorld * 0.8;
		var col = vec3<f32>(0.0);
		if (abs(d) <= pxWorld * 1.15) {
			col = vec3<f32>(0.97, 0.98, 0.99);
		} else if (d < 0.0) {
			let band = 0.80 + 0.14 * (0.5 + 0.5 * cos(d / max(1e-5, pxWorld * 6.0)));
			col = clamp(s.rgb * band, vec3<f32>(0.0), vec3<f32>(1.0));
		} else {
			let wave = 0.5 + 0.5 * cos(d / max(1e-5, pxWorld * 9.0));
			let fade = exp(-d / max(1e-4, cam.sliceSpan.x * 0.35));
			col = vec3<f32>(0.06 + 0.07 * wave * fade, 0.09 + 0.12 * wave * fade, 0.15 + 0.20 * wave * fade);
			if (onAxis) {
				col = col + vec3<f32>(0.07, 0.11, 0.16);
			}
		}
		pixels[gid.y * cam.w + gid.x] = packRGBA8(col);
		return;
	}
	let s = max(cam.samples, 1u);
	let fs = f32(s);
	var acc = vec3<f32>(0.0, 0.0, 0.0);
	let aspect = f32(cam.w) / max(1.0, f32(cam.h));
	for (var sy = 0u; sy < s; sy = sy + 1u) {
		for (var sx = 0u; sx < s; sx = sx + 1u) {
			let ox = (f32(sx) + 0.5) / fs;
			let oy = (f32(sy) + 0.5) / fs;
			let u = (2.0 * (f32(gid.x) + ox) / f32(cam.w) - 1.0) * cam.tanHalfFov * aspect;
			let v = (1.0 - 2.0 * (f32(gid.y) + oy) / f32(cam.h)) * cam.tanHalfFov;
			acc = acc + shadeRay(u, v);
		}
	}
	pixels[gid.y * cam.w + gid.x] = packRGBA8(acc / (fs * fs));
}
`

// RaymarchUniformBytes is the 128-byte GPU uniform layout for sdfRaymarchKernelTemplate.
const RaymarchUniformBytes = 128

// RaymarchQuality tunes sphere-tracing quality vs interactive frame time.
type RaymarchQuality struct {
	Samples  int
	MaxSteps int
	Eps      float32
}

var (
	// InteractiveRaymarchQuality runs 1 ray/px for instant 60fps camera dragging.
	InteractiveRaymarchQuality = RaymarchQuality{Samples: 1, MaxSteps: 84, Eps: 0.002}
)

// SettledRaymarchQuality returns 3x3 SSAA + deeper march budget once camera settles.
func SettledRaymarchQuality(zoom float32) RaymarchQuality {
	if zoom <= 0 {
		zoom = 1
	}
	z := max(float32(0.15), min(float32(1.0), zoom))
	return RaymarchQuality{
		Samples:  3,
		MaxSteps: 160,
		Eps:      0.002 * z * 0.45,
	}
}

// BuildRaymarchWGSL transpiles one or more CAD Parts into a complete @compute
// WGSL sphere-tracing shader module for nebula.GPUHost.RunShader.
func BuildRaymarchWGSL(parts []*Part) (string, error) {
	if len(parts) == 0 {
		return "", fmt.Errorf("caddoc: no parts to transpile")
	}
	var sceneWGSL strings.Builder
	topFuncs := make([]string, 0, len(parts))
	partRGB := make([][3]float32, 0, len(parts))

	for idx, part := range parts {
		if part == nil || part.SDF.Shader() == nil {
			return "", fmt.Errorf("caddoc: nil SDF shader on part %d", idx)
		}
		src, top, err := generatePartShader(part.SDF)
		if err != nil {
			return "", fmt.Errorf("shader %q: %w", part.Name, err)
		}
		prefix := fmt.Sprintf("part%d_", idx)
		wgslFuncs, topFn, err := adaptPartShader(src, prefix, top)
		if err != nil {
			return "", fmt.Errorf("wgsl %q: %w", part.Name, err)
		}
		sceneWGSL.WriteString(wgslFuncs)
		sceneWGSL.WriteByte('\n')
		topFuncs = append(topFuncs, topFn)
		c := part.Color
		if c.A == 0 {
			c = DefaultPartColor
		}
		partRGB = append(partRGB, [3]float32{
			float32(c.R) / 255.0,
			float32(c.G) / 255.0,
			float32(c.B) / 255.0,
		})
	}

	sceneWGSL.WriteString("fn sdfScene(p: vec3<f32>) -> vec4<f32> {\n")
	fmt.Fprintf(&sceneWGSL, "\tvar bestD = %s(p);\n", topFuncs[0])
	fmt.Fprintf(&sceneWGSL, "\tvar bestC = vec3<f32>(%.5f, %.5f, %.5f);\n", partRGB[0][0], partRGB[0][1], partRGB[0][2])
	for i := 1; i < len(topFuncs); i++ {
		fmt.Fprintf(&sceneWGSL, "\tlet d%d = %s(p);\n", i, topFuncs[i])
		fmt.Fprintf(&sceneWGSL, "\tif (d%d < bestD) { bestD = d%d; bestC = vec3<f32>(%.5f, %.5f, %.5f); }\n",
			i, i, partRGB[i][0], partRGB[i][1], partRGB[i][2])
	}
	sceneWGSL.WriteString("\treturn vec4<f32>(bestC, bestD);\n}\n")

	return strings.Replace(sdfRaymarchKernelTemplate, "%SDF_SCENE%", sceneWGSL.String(), 1), nil
}

// EncodeRaymarchUniformsForBounds packs orbit camera, floor grid, optional 2D
// slice bounds ("xy", "xz", "yz"), and raymarch parameters into 128 bytes.
func EncodeRaymarchUniformsForBounds(
	bb ms3.Box,
	cp CameraParams,
	projection string,
	showGrid bool,
	width, height int,
	q RaymarchQuality,
) [RaymarchUniformBytes]byte {
	cam := resolveOrbitCam(bb, cp)
	var b [RaymarchUniformBytes]byte
	putF32 := func(off int, v float32) {
		binary.LittleEndian.PutUint32(b[off:off+4], math.Float32bits(v))
	}
	putU32 := func(off int, v uint32) {
		binary.LittleEndian.PutUint32(b[off:off+4], v)
	}

	samples := max(1, q.Samples)
	maxSteps := max(16, q.MaxSteps)
	eps := q.Eps
	if eps <= 0 {
		eps = 0.002
	}
	diagScale := max(float32(0.05), cam.diag/10.0)
	worldEps := eps * diagScale
	farT := max(float32(40.0), cam.diag*4.5)
	floorZ := bb.Min.Z - max(float32(0.02), cam.diag*0.015)

	putF32(0, cam.eye.X)
	putF32(4, cam.eye.Y)
	putF32(8, cam.eye.Z)

	putF32(16, cam.forward.X)
	putF32(20, cam.forward.Y)
	putF32(24, cam.forward.Z)

	putF32(32, cam.right.X)
	putF32(36, cam.right.Y)
	putF32(40, cam.right.Z)

	putF32(48, cam.up.X)
	putF32(52, cam.up.Y)
	putF32(56, cam.up.Z)
	putF32(60, math32.Tan(cam.fov/2))

	putU32(64, uint32(width))
	putU32(68, uint32(height))
	putU32(72, uint32(samples))
	putU32(76, uint32(maxSteps))

	putF32(80, worldEps)
	putF32(84, farT)
	putF32(88, floorZ)
	if showGrid {
		putF32(92, 1.0)
	}

	var sliceAxis float32
	var minU, maxU, minV, maxV, fixCoord float32
	center := bb.Center()
	switch projection {
	case "xy":
		sliceAxis = 1.0
		minU, maxU = bb.Min.X, bb.Max.X
		minV, maxV = bb.Min.Y, bb.Max.Y
		fixCoord = center.Z
	case "xz":
		sliceAxis = 2.0
		minU, maxU = bb.Min.X, bb.Max.X
		minV, maxV = bb.Min.Z, bb.Max.Z
		fixCoord = center.Y
	case "yz":
		sliceAxis = 3.0
		minU, maxU = bb.Min.Y, bb.Max.Y
		minV, maxV = bb.Min.Z, bb.Max.Z
		fixCoord = center.X
	}
	if sliceAxis > 0 {
		zoom := float32(cp.Zoom)
		if zoom <= 0 {
			zoom = 1.0
		}
		spanX := max(float32(1e-3), maxU-minU) * zoom
		spanY := max(float32(1e-3), maxV-minV) * zoom
		targetAspect := float32(width) / max(float32(1.0), float32(height))
		if spanX/spanY > targetAspect {
			spanX *= 1.30
			spanY = spanX / targetAspect
		} else {
			spanY *= 1.30
			spanX = spanY * targetAspect
		}
		cu := (minU+maxU)*0.5 + float32(cp.PanX)*spanX*0.08
		cv := (minV+maxV)*0.5 + float32(cp.PanY)*spanY*0.08
		putF32(96, cu-spanX*0.5)
		putF32(100, cv-spanY*0.5)
		putF32(104, fixCoord)
		putF32(112, spanX)
		putF32(116, spanY)
		putF32(124, sliceAxis)
	}
	return b
}

func generatePartShader(s SDF3) (string, string, error) {
	var buf bytes.Buffer
	prog := glbuild.NewDefaultProgrammer()
	base, _, _, err := prog.WriteSDFDecl(&buf, s.Shader())
	if err != nil {
		return "", "", err
	}
	return buf.String(), base, nil
}

// adaptPartShader prefixes gsdf v0.1.0's native WGSL so multiple parts can be
// concatenated. Older GLSL declarations still go through the GLSL transpiler.
func adaptPartShader(src, prefix, top string) (string, string, error) {
	trimmed := strings.TrimSpace(src)
	if strings.HasPrefix(trimmed, "fn ") || strings.Contains(src, "\nfn ") {
		return prefixNativeWGSL(src, prefix, top)
	}
	return transpileGLSLWithPrefix(src, prefix)
}

func prefixNativeWGSL(src, prefix, top string) (string, string, error) {
	src = normalizeFloatLiterals(src)
	// gsdf emits function-scope `const` for immutable locals. naga accepts `let`.
	src = strings.ReplaceAll(src, "const ", "let ")
	names := wgslFuncNames(src)
	if len(names) == 0 {
		return "", "", fmt.Errorf("transpile: no WGSL function declarations found")
	}
	repl := make(map[string]string, len(names))
	for _, name := range names {
		repl[name] = prefix + name
	}
	out := replaceWholeWords(src, repl)
	newTop, ok := repl[top]
	if !ok {
		return "", "", fmt.Errorf("transpile: top function %q missing from WGSL", top)
	}
	return out, newTop, nil
}

func wgslFuncNames(src string) []string {
	var names []string
	seen := make(map[string]bool)
	i := 0
	for i < len(src) {
		j := strings.Index(src[i:], "fn ")
		if j < 0 {
			break
		}
		j += i
		if j > 0 && isIdentChar(src[j-1]) {
			i = j + 3
			continue
		}
		k := j + 3
		for k < len(src) && isSpace(src[k]) {
			k++
		}
		start := k
		for k < len(src) && isIdentChar(src[k]) {
			k++
		}
		name := src[start:k]
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		i = k
	}
	return names
}

// -----------------------------------------------------------------------------
// GLSL -> WGSL Transpiler (supporting full gsdf + glsllib + forge/threads/textsdf)
// -----------------------------------------------------------------------------

// Curated, naga-validated WGSL implementations of gsdf's glbuild/glsllib helpers.
var gsdfBuiltinWGSL = map[string]string{
	"gsdfBox3D": `fn %NAME%(p: vec3<f32>, x: f32, y: f32, z: f32, round: f32) -> f32 {
	let dims = vec3<f32>(x, y, z);
	let q = abs(p) - dims + round;
	return length(max(q, vec3<f32>(0.0))) + min(max(q.x, max(q.y, q.z)), 0.0) - round;
}`,
	"gsdfBoxFrame3D": `fn %NAME%(p_in: vec3<f32>, x: f32, y: f32, z: f32, thick: f32) -> f32 {
	let dims = vec3<f32>(x, y, z);
	let p = abs(p_in) - dims;
	let q = abs(p + thick) - thick;
	let a = length(max(vec3<f32>(p.x, q.y, q.z), vec3<f32>(0.0))) + min(max(p.x, max(q.y, q.z)), 0.0);
	let b = length(max(vec3<f32>(q.x, p.y, q.z), vec3<f32>(0.0))) + min(max(q.x, max(p.y, q.z)), 0.0);
	let c = length(max(vec3<f32>(q.x, q.y, p.z), vec3<f32>(0.0))) + min(max(q.x, max(q.y, p.z)), 0.0);
	return min(min(a, b), c);
}`,
	"gsdfCylinder3D": `fn %NAME%(p_in: vec3<f32>, radius: f32, h: f32, round: f32) -> f32 {
	let p = p_in.xzy;
	let d = vec2<f32>(length(p.xz) - radius + round, abs(p.y) - h);
	return min(max(d.x, d.y), 0.0) + length(max(d, vec2<f32>(0.0))) - round;
}`,
	"gsdfTorus3D": `fn %NAME%(p: vec3<f32>, t1: f32, t2: f32) -> f32 {
	let q = vec2<f32>(length(p.xz) - t1, p.y);
	return length(q) - t2;
}`,
	"gsdfHexagon3D": `fn %NAME%(p_in: vec3<f32>, side: f32, extrude: f32) -> f32 {
	let h = vec2<f32>(side, extrude);
	let k = vec3<f32>(-0.8660254038, 0.5, 0.57735);
	var p = abs(p_in);
	let proj = 2.0 * min(dot(k.xy, p.xy), 0.0) * k.xy;
	p.x = p.x - proj.x;
	p.y = p.y - proj.y;
	let aux = p.xy - vec2<f32>(clamp(p.x, -k.z * h.x, k.z * h.x), h.x);
	let d = vec2<f32>(length(aux) * sign(p.y - h.x), p.z - h.y);
	return min(max(d.x, d.y), 0.0) + length(max(d, vec2<f32>(0.0)));
}`,
	"gsdfRect2D": `fn %NAME%(p: vec2<f32>, x: f32, y: f32) -> f32 {
	let d = abs(p) - vec2<f32>(x, y);
	return length(max(d, vec2<f32>(0.0))) + min(max(d.x, d.y), 0.0);
}`,
	"gsdfRectRound2D": `fn %NAME%(p: vec2<f32>, x: f32, y: f32, r: f32) -> f32 {
	let d = abs(p) - vec2<f32>(x, y) + r;
	return length(max(d, vec2<f32>(0.0))) + min(max(d.x, d.y), 0.0) - r;
}`,
	"gsdfHexagon2D": `fn %NAME%(p_in: vec2<f32>, r: f32) -> f32 {
	let k = vec3<f32>(-0.8660254038, 0.5, 0.577350269);
	var p = abs(p_in);
	p = p - 2.0 * min(dot(k.xy, p), 0.0) * k.xy;
	p = p - vec2<f32>(clamp(p.x, -k.z * r, k.z * r), r);
	return length(p) * sign(p.y);
}`,
	"gsdfOctagon2D": `fn %NAME%(p_in: vec2<f32>, r: f32) -> f32 {
	let k = vec3<f32>(-0.9238795325, 0.3826834323, 0.4142135623);
	var p = abs(p_in);
	p = p - 2.0 * min(dot(vec2<f32>(k.x, k.y), p), 0.0) * vec2<f32>(k.x, k.y);
	p = p - 2.0 * min(dot(vec2<f32>(-k.x, k.y), p), 0.0) * vec2<f32>(-k.x, k.y);
	p = p - vec2<f32>(clamp(p.x, -k.z * r, k.z * r), r);
	return length(p) * sign(p.y);
}`,
	"gsdfEqTri": `fn %NAME%(p_in: vec2<f32>, h: f32) -> f32 {
	let k = 1.7320508076;
	var p = p_in;
	p.x = abs(p.x) - h;
	p.y = p.y + h / k;
	if (p.x + k * p.y > 0.0) {
		p = vec2<f32>(p.x - k * p.y, -k * p.x - p.y) / 2.0;
	}
	p.x = p.x - clamp(p.x, -2.0 * h, 0.0);
	return -length(p) * sign(p.y);
}`,
	"gsdfDiamond2D": `fn %NAME%(p_in: vec2<f32>, x: f32, y: f32) -> f32 {
	let b = vec2<f32>(x, y);
	let p = abs(p_in);
	let ndot = b.x * (b.x - 2.0 * p.x) - b.y * (b.y - 2.0 * p.y);
	let h = clamp(ndot / dot(b, b), -1.0, 1.0);
	let d = length(p - 0.5 * b * vec2<f32>(1.0 - h, 1.0 + h));
	return d * sign(p.x * b.y + p.y * b.x - b.x * b.y);
}`,
	"gsdfRoundedX2D": `fn %NAME%(p_in: vec2<f32>, w: f32, r: f32) -> f32 {
	let p = abs(p_in);
	let m = min(p.x + p.y, w) * 0.5;
	return length(p - vec2<f32>(m, m)) - r;
}`,
	"gsdfArc2D": `fn %NAME%(p_in: vec2<f32>, r: f32, t: f32, sinAngle: f32, cosAngle: f32) -> f32 {
	let sc = vec2<f32>(sinAngle, cosAngle);
	var p = p_in;
	p.x = abs(p.x);
	let d = select(abs(length(p) - r), length(p - sc * r), sc.y * p.x > sc.x * p.y);
	return d - t;
}`,
	"gsdfLineSq2D": `fn %NAME%(p: vec2<f32>, v1v2: vec4<f32>) -> f32 {
	let a = v1v2.xy;
	let b = v1v2.zw;
	let pa = p - a;
	let ba = b - a;
	let h = clamp(dot(pa, ba) / dot(ba, ba), 0.0, 1.0);
	let dv = pa - ba * h;
	return dot(dv, dv);
}`,
	"gsdfWinding": `fn %NAME%(p: vec2<f32>, v1: vec2<f32>, v2: vec2<f32>, d_s_in: vec2<f32>) -> vec2<f32> {
	var d_s = d_s_in;
	let e = v2 - v1;
	let w = p - v1;
	let b = w - e * clamp(dot(w, e) / dot(e, e), 0.0, 1.0);
	d_s.x = min(d_s.x, dot(b, b));
	let c0 = p.y >= v1.y;
	let c1 = p.y < v2.y;
	let c2 = e.x * w.y > e.y * w.x;
	if ((c0 && c1 && c2) || (!c0 && !c1 && !c2)) {
		d_s.y = -d_s.y;
	}
	return d_s;
}`,
	"gsdfPartialCircArray2D": `fn %NAME%(p: vec2<f32>, ncirc: f32, angle: f32, ninsm1: f32) -> vec4<f32> {
	let pangle = atan2(p.y, p.x);
	var i = floor(pangle / angle);
	if (i < 0.0) {
		i = ncirc + i;
	}
	var i0 = 0.0;
	var i1 = 0.0;
	if (i >= ninsm1) {
		i0 = ninsm1;
		i1 = 0.0;
	} else {
		i0 = i;
		i1 = i + 1.0;
	}
	let c0 = cos(angle * i0);
	let s0 = sin(angle * i0);
	let p0 = mat2x2<f32>(c0, -s0, s0, c0) * p;
	let c1 = cos(angle * i1);
	let s1 = sin(angle * i1);
	let p1 = mat2x2<f32>(c1, -s1, s1, c1) * p;
	return vec4<f32>(p0.x, p0.y, p1.x, p1.y);
}`,
	"gsdfEllipse2D": `fn %NAME%(p_in: vec2<f32>, a: f32, b: f32) -> f32 {
	var ab = vec2<f32>(a, b);
	var p = abs(p_in);
	if (p.x > p.y) {
		p = p.yx;
		ab = ab.yx;
	}
	let l = ab.y * ab.y - ab.x * ab.x;
	let m = ab.x * p.x / l;
	let m2 = m * m;
	let n = ab.y * p.y / l;
	let n2 = n * n;
	let c = (m2 + n2 - 1.0) / 3.0;
	let c3 = c * c * c;
	let q = c3 + m2 * n2 * 2.0;
	let d = c3 + m2 * n2;
	let g = m + m * n2;
	var co = 0.0;
	if (d < 0.0) {
		let h = acos(clamp(q / c3, -1.0, 1.0)) / 3.0;
		let s = cos(h);
		let t = sin(h) * sqrt(3.0);
		let rx = sqrt(max(0.0, -c * (s + t + 2.0) + m2));
		let ry = sqrt(max(0.0, -c * (s - t + 2.0) + m2));
		co = (ry + sign(l) * rx + abs(g) / max(1e-12, rx * ry) - m) / 2.0;
	} else {
		let h = 2.0 * m * n * sqrt(d);
		let s = sign(q + h) * pow(abs(q + h), 1.0 / 3.0);
		let u = sign(q - h) * pow(abs(q - h), 1.0 / 3.0);
		let rx = -s - u - c * 4.0 + 2.0 * m2;
		let ry = (s - u) * sqrt(3.0);
		let rm = sqrt(rx * rx + ry * ry);
		co = (ry / sqrt(max(1e-12, rm - rx)) + 2.0 * g / max(1e-12, rm) - m) / 2.0;
	}
	let r = ab * vec2<f32>(co, sqrt(max(0.0, 1.0 - co * co)));
	return length(r - p) * sign(p.y - r.y);
}`,
	"gsdfBezierQ2D": `fn %NAME%(p: vec2<f32>, A: vec2<f32>, B: vec2<f32>, C: vec2<f32>, thick: f32) -> f32 {
	let a = B - A;
	let b = A + C - 2.0 * B;
	let c = a * 2.0;
	let d = A - p;
	let kk = 1.0 / max(1e-12, dot(b, b));
	let kx = kk * dot(a, b);
	let ky = kk * (2.0 * dot(a, a) + dot(d, b)) / 3.0;
	let kz = kk * dot(d, a);
	var res = 0.0;
	let g = ky - kx * kx;
	let q = kx * (2.0 * kx * kx - 3.0 * ky) + kz;
	let g3 = g * g * g;
	let q2 = q * q;
	var h = q2 + 4.0 * g3;
	if (h >= 0.0) {
		h = sqrt(h);
		var x = (vec2<f32>(h, -h) - vec2<f32>(q, q)) / 2.0;
		if (abs(g) < 0.001) {
			let k = (1.0 - g3 / max(1e-12, q2)) * g3 / select(q, 1e-6, abs(q) < 1e-6);
			x = vec2<f32>(k, -k - q);
		}
		let uv = sign(x) * pow(abs(x), vec2<f32>(1.0 / 3.0, 1.0 / 3.0));
		var t = uv.x + uv.y;
		t = t - (t * (t * t + 3.0 * g) + q) / max(1e-12, 3.0 * t * t + 3.0 * g);
		t = clamp(t - kx, 0.0, 1.0);
		let w = d + (c + b * t) * t;
		res = dot(w, w);
	} else {
		let z = sqrt(-g);
		let aux = clamp(q / (g * z * 2.0), -1.0, 1.0);
		let x = sqrt(max(0.0, 0.5 + 0.5 * aux));
		let m = x * (x * (x * (x * -0.008972 + 0.039071) - 0.107074) + 0.576975) + 0.5;
		let n = sqrt(max(0.0, 1.0 - m * m)) * sqrt(3.0);
		let t = clamp(vec3<f32>(m + m, -n - m, n - m) * z - vec3<f32>(kx, kx, kx), vec3<f32>(0.0), vec3<f32>(1.0));
		let qx = d + (c + b * t.x) * t.x;
		let dx = dot(qx, qx);
		let qy = d + (c + b * t.y) * t.y;
		let dy = dot(qy, qy);
		res = min(dx, dy);
	}
	return sqrt(max(0.0, res)) - thick;
}`,
}

type glslFunc struct {
	returnType string
	origName   string
	name       string
	params     string
	body       string
}

func transpileGLSLWithPrefix(glsl, prefix string) (string, string, error) {
	// Reject SSBO buffer layout blocks gracefully (handled via CPU fallback if ever triggered).
	if strings.Contains(glsl, "layout(std430") || strings.Contains(glsl, "buffer ") {
		return "", "", fmt.Errorf("transpile: GLSL SSBO buffer blocks require FlagNoShaderBuffers")
	}
	funcs, err := splitGLSLFunctions(glsl)
	if err != nil {
		return "", "", err
	}
	if len(funcs) == 0 {
		return "", "", fmt.Errorf("transpile: no GLSL function declarations found")
	}

	rename := make(map[string]string, len(funcs))
	declared := make(map[string]bool, len(funcs)*2)
	for _, f := range funcs {
		prefixed := prefix + f.origName
		rename[f.origName] = prefixed
		declared[f.origName] = true
		declared[prefixed] = true
	}

	var out strings.Builder
	for _, f := range funcs {
		f.name = rename[f.origName]
		if tmpl, ok := gsdfBuiltinWGSL[f.origName]; ok {
			out.WriteString(strings.ReplaceAll(tmpl, "%NAME%", f.name))
			out.WriteByte('\n')
			continue
		}
		f.body = preprocessGLSLBody(f.body)
		f.body = replaceWholeWords(f.body, rename)
		w, err := transpileGLSLFunction(f, declared)
		if err != nil {
			return "", "", err
		}
		out.WriteString(w)
		out.WriteByte('\n')
	}
	topName := rename[funcs[len(funcs)-1].origName]
	return out.String(), topName, nil
}

// preprocessGLSLBody strips // comments and expands local #define / #undef macros
// (such as #define Pi in forge/threads.Screw and #undef points in lines2D).
func preprocessGLSLBody(body string) string {
	defines := make(map[string]string)
	var out strings.Builder
	for _, rawLine := range strings.Split(body, "\n") {
		line := stripLineComment(rawLine)
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#define ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "#define "))
			if sp := strings.IndexAny(rest, " \t"); sp > 0 {
				k := strings.TrimSpace(rest[:sp])
				v := strings.TrimSpace(rest[sp+1:])
				if k != "" {
					defines[k] = v
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#undef ") {
			k := strings.TrimSpace(strings.TrimPrefix(trimmed, "#undef "))
			delete(defines, k)
			continue
		}
		if len(defines) > 0 {
			line = replaceWholeWords(line, defines)
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

func stripLineComment(line string) string {
	if idx := strings.Index(line, "//"); idx >= 0 {
		return line[:idx]
	}
	return line
}

func splitGLSLFunctions(glsl string) ([]glslFunc, error) {
	var funcs []glslFunc
	i := 0
	n := len(glsl)
	for i < n {
		for i < n && isSpace(glsl[i]) {
			i++
		}
		if i+1 < n && glsl[i] == '/' && glsl[i+1] == '/' {
			for i < n && glsl[i] != '\n' {
				i++
			}
			continue
		}
		if i >= n {
			break
		}
		retStart := i
		for i < n && isIdentChar(glsl[i]) {
			i++
		}
		returnType := glsl[retStart:i]
		if returnType == "" {
			return nil, fmt.Errorf("transpile: expected return type at offset %d", i)
		}
		for i < n && isSpace(glsl[i]) {
			i++
		}
		nameStart := i
		for i < n && isIdentChar(glsl[i]) {
			i++
		}
		name := glsl[nameStart:i]
		if name == "" {
			return nil, fmt.Errorf("transpile: expected function name after %q", returnType)
		}
		for i < n && isSpace(glsl[i]) {
			i++
		}
		if i >= n || glsl[i] != '(' {
			return nil, fmt.Errorf("transpile: expected '(' after %q", name)
		}
		i++
		paramStart := i
		for i < n && glsl[i] != ')' {
			i++
		}
		if i >= n {
			return nil, fmt.Errorf("transpile: unterminated parameter list for %q", name)
		}
		params := glsl[paramStart:i]
		i++
		for i < n && isSpace(glsl[i]) {
			i++
		}
		if i >= n || glsl[i] != '{' {
			return nil, fmt.Errorf("transpile: expected '{' for %q body", name)
		}
		i++
		bodyStart := i
		depth := 1
		for i < n && depth > 0 {
			switch glsl[i] {
			case '{':
				depth++
			case '}':
				depth--
			}
			if depth == 0 {
				break
			}
			i++
		}
		if depth != 0 {
			return nil, fmt.Errorf("transpile: unterminated body for %q", name)
		}
		body := glsl[bodyStart:i]
		i++
		funcs = append(funcs, glslFunc{
			returnType: returnType,
			origName:   name,
			name:       name,
			params:     params,
			body:       body,
		})
	}
	return funcs, nil
}

type funcScope struct {
	declared   map[string]bool
	vars       map[string]string // varName -> GLSL base type ("float", "int", "vec2", "vec3", "vec4", ...)
	arraySizes map[string]int
}

func transpileGLSLFunction(f glslFunc, declared map[string]bool) (string, error) {
	retType, err := mapGLSLType(f.returnType)
	if err != nil {
		return "", fmt.Errorf("transpile %s: return type: %w", f.name, err)
	}
	pTypes := paramTypeMap(f.params)
	pNames := make(map[string]bool, len(pTypes))
	for k := range pTypes {
		pNames[k] = true
	}
	mutated := assignedParams(f.body, pNames)
	params, err := rewriteParams(f.params, mutated)
	if err != nil {
		return "", fmt.Errorf("transpile %s: %w", f.name, err)
	}

	sc := &funcScope{
		declared:   declared,
		vars:       pTypes,
		arraySizes: make(map[string]int),
	}
	body, err := rewriteBody(f.body, sc)
	if err != nil {
		return "", fmt.Errorf("transpile %s: %w", f.name, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "fn %s(%s) -> %s {\n", f.name, params, retType)
	for _, name := range orderedParamNames(f.params) {
		if mutated[name] {
			fmt.Fprintf(&b, "var %s = %s_in;\n", name, name)
		}
	}
	b.WriteString(body)
	b.WriteString("\n}")
	return b.String(), nil
}

func rewriteParams(params string, mutated map[string]bool) (string, error) {
	params = strings.TrimSpace(params)
	if params == "" {
		return "", nil
	}
	parts := strings.Split(params, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		fields := strings.Fields(p)
		if len(fields) != 2 {
			return "", fmt.Errorf("malformed parameter %q", p)
		}
		wt, err := mapGLSLType(fields[0])
		if err != nil {
			return "", err
		}
		name := fields[1]
		if mutated[name] {
			name += "_in"
		}
		out = append(out, fmt.Sprintf("%s: %s", name, wt))
	}
	return strings.Join(out, ", "), nil
}

func orderedParamNames(params string) []string {
	params = strings.TrimSpace(params)
	if params == "" {
		return nil
	}
	var names []string
	for _, p := range strings.Split(params, ",") {
		fields := strings.Fields(strings.TrimSpace(p))
		if len(fields) == 2 {
			names = append(names, fields[1])
		}
	}
	return names
}

func paramTypeMap(params string) map[string]string {
	out := make(map[string]string)
	params = strings.TrimSpace(params)
	if params == "" {
		return out
	}
	for _, p := range strings.Split(params, ",") {
		fields := strings.Fields(strings.TrimSpace(p))
		if len(fields) == 2 {
			out[fields[1]] = fields[0]
		}
	}
	return out
}

func assignedParams(body string, params map[string]bool) map[string]bool {
	assigned := make(map[string]bool)
	toks := tokenize(body)
	for i := 0; i < len(toks); i++ {
		name := toks[i]
		if !params[name] {
			continue
		}
		j := i + 1
		if j+1 < len(toks) && toks[j] == "." && isIdentStart(toks[j+1][0]) {
			j += 2
		}
		if j >= len(toks) {
			continue
		}
		switch toks[j] {
		case "=":
			if j+1 >= len(toks) || toks[j+1] != "=" {
				assigned[name] = true
			}
		case "+", "-", "*", "/":
			if j+1 < len(toks) && toks[j+1] == "=" {
				assigned[name] = true
			}
		}
	}
	return assigned
}

func mapGLSLType(t string) (string, error) {
	switch t {
	case "float":
		return "f32", nil
	case "int":
		return "i32", nil
	case "vec2":
		return "vec2<f32>", nil
	case "vec3":
		return "vec3<f32>", nil
	case "vec4":
		return "vec4<f32>", nil
	case "mat2":
		return "mat2x2<f32>", nil
	case "mat3":
		return "mat3x3<f32>", nil
	case "mat4":
		return "mat4x4<f32>", nil
	default:
		return "", fmt.Errorf("unsupported type %q", t)
	}
}

func rewriteBody(body string, sc *funcScope) (string, error) {
	body = normalizeFloatLiterals(body)
	body = rewriteTwoArgAtan(body)
	body = rewriteStatementBlock(body, sc)
	body = rewriteTypeKeywords(body)
	if err := validateIdents(body, sc); err != nil {
		return "", err
	}
	return body, nil
}

func rewriteStatementBlock(body string, sc *funcScope) string {
	stmts := splitTopStatements(body)
	var out strings.Builder
	for _, s := range stmts {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		out.WriteString(rewriteStatement(trimmed, sc))
		out.WriteString("\n")
	}
	return out.String()
}

// splitTopStatements splits a GLSL block into top-level statements, keeping
// `if (...) { ... }` and `for (...) { ... }` control structures intact.
func splitTopStatements(body string) []string {
	var stmts []string
	n := len(body)
	i := 0
	for i < n {
		for i < n && isSpace(body[i]) {
			i++
		}
		if i >= n {
			break
		}
		if hasKeywordAt(body, i, "if") || hasKeywordAt(body, i, "for") {
			end := scanControlStmtEnd(body, i)
			stmts = append(stmts, body[i:end])
			i = end
			continue
		}
		if body[i] == '{' {
			end := scanBalancedBrace(body, i)
			stmts = append(stmts, body[i:end])
			i = end
			continue
		}
		start := i
		parenDepth := 0
		for i < n {
			switch body[i] {
			case '(', '[':
				parenDepth++
			case ')', ']':
				if parenDepth > 0 {
					parenDepth--
				}
			case ';':
				if parenDepth == 0 {
					stmts = append(stmts, body[start:i])
					i++
					goto nextStmt
				}
			}
			i++
		}
		if rest := strings.TrimSpace(body[start:]); rest != "" {
			stmts = append(stmts, rest)
		}
	nextStmt:
	}
	return stmts
}

func hasKeywordAt(s string, pos int, kw string) bool {
	if pos+len(kw) > len(s) || s[pos:pos+len(kw)] != kw {
		return false
	}
	if pos > 0 && isIdentChar(s[pos-1]) {
		return false
	}
	if pos+len(kw) < len(s) && isIdentChar(s[pos+len(kw)]) {
		return false
	}
	return true
}

func scanBalancedParen(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func scanBalancedBrace(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func scanControlStmtEnd(s string, start int) int {
	n := len(s)
	i := start
	for i < n && isIdentChar(s[i]) {
		i++
	}
	for i < n && isSpace(s[i]) {
		i++
	}
	if i < n && s[i] == '(' {
		i = scanBalancedParen(s, i)
	}
	for i < n && isSpace(s[i]) {
		i++
	}
	if i >= n {
		return n
	}
	if s[i] == '{' {
		i = scanBalancedBrace(s, i)
		save := i
		for i < n && isSpace(s[i]) {
			i++
		}
		if hasKeywordAt(s, i, "else") {
			i += 4
			for i < n && isSpace(s[i]) {
				i++
			}
			if i < n && s[i] == '{' {
				return scanBalancedBrace(s, i)
			}
			if hasKeywordAt(s, i, "if") {
				return scanControlStmtEnd(s, i)
			}
		}
		return save
	}
	// Braceless body (e.g. `for (...) for (...) { ... }` or `if (...) x = 1;`)
	if hasKeywordAt(s, i, "for") || hasKeywordAt(s, i, "if") {
		return scanControlStmtEnd(s, i)
	}
	parenDepth := 0
	for i < n {
		switch s[i] {
		case '(', '[':
			parenDepth++
		case ')', ']':
			if parenDepth > 0 {
				parenDepth--
			}
		case ';':
			if parenDepth == 0 {
				return i + 1
			}
		}
		i++
	}
	return n
}

func rewriteStatement(s string, sc *funcScope) string {
	s = replaceArrayLengths(s, sc)
	s = rewriteVecScalarMinMax(s, sc)
	s = rewriteVecIntArgs(s, sc)

	toks := tokenize(s)
	if len(toks) == 0 {
		return ""
	}
	if toks[0] == "{" && strings.HasSuffix(strings.TrimSpace(s), "}") {
		inner := strings.TrimSpace(s)
		inner = inner[1 : len(inner)-1]
		return "{\n" + rewriteStatementBlock(inner, sc) + "}"
	}
	if toks[0] == "if" {
		return rewriteIfStmt(s, sc)
	}
	if toks[0] == "for" {
		return rewriteForStmt(s, sc)
	}
	// Fixed-size array declaration: `vec2[6] v=vec2[6](...);` or `vec4[3] points=vec4[3](...);`
	if arrStmt, ok := rewriteFixedArrayDecl(s, sc); ok {
		return arrStmt
	}
	if prelude, rewritten := hoistParenSwizzle(s); len(prelude) > 0 {
		var b strings.Builder
		for _, p := range prelude {
			b.WriteString(p)
			b.WriteString("\n")
		}
		b.WriteString(rewriteStatement(rewritten, sc))
		return b.String()
	}
	if toks[0] == "const" && len(toks) >= 3 && glslDeclTypes[toks[1]] {
		sc.vars[toks[2]] = toks[1]
		return "let " + stripDeclHead(s, true) + ";"
	}
	if glslDeclTypes[toks[0]] && len(toks) >= 2 && isIdentStart(toks[1][0]) && !glslDeclTypes[toks[1]] {
		sc.vars[toks[1]] = toks[0]
		return "var " + stripDeclHead(s, false) + ";"
	}
	if exp, ok := expandSwizzleWrite(s); ok {
		return exp
	}
	if inc, ok := rewriteIncDecExpr(s); ok {
		return inc + ";"
	}
	return s + ";"
}

func rewriteFixedArrayDecl(s string, sc *funcScope) (string, bool) {
	// Matches `<elemType>[<N>] <varName> = <elemType>[<N>](<elems...>)`
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "const "))
	brOpen := strings.IndexByte(s, '[')
	brClose := strings.IndexByte(s, ']')
	eqIdx := strings.IndexByte(s, '=')
	if brOpen <= 0 || brClose <= brOpen+1 || eqIdx <= brClose {
		return "", false
	}
	elemGLSL := strings.TrimSpace(s[:brOpen])
	elemWGSL, err := mapGLSLType(elemGLSL)
	if err != nil {
		return "", false
	}
	n, nErr := strconv.Atoi(strings.TrimSpace(s[brOpen+1 : brClose]))
	if nErr != nil || n <= 0 {
		return "", false
	}
	varName := strings.TrimSpace(s[brClose+1 : eqIdx])
	if varName == "" {
		return "", false
	}
	rhs := strings.TrimSpace(s[eqIdx+1:])
	parenOpen := strings.IndexByte(rhs, '(')
	if parenOpen < 0 || !strings.HasSuffix(rhs, ")") {
		return "", false
	}
	args := rhs[parenOpen+1 : len(rhs)-1]
	sc.vars[varName] = elemGLSL
	sc.arraySizes[varName] = n
	return fmt.Sprintf("var %s = array<%s, %d>(%s);", varName, elemWGSL, n, args), true
}

func replaceArrayLengths(s string, sc *funcScope) string {
	for name, sz := range sc.arraySizes {
		needle := name + ".length()"
		if strings.Contains(s, needle) {
			s = strings.ReplaceAll(s, needle, strconv.Itoa(sz))
		}
	}
	return s
}

func rewriteIfStmt(s string, sc *funcScope) string {
	s = strings.TrimSpace(s)
	openIdx := strings.IndexByte(s, '(')
	if openIdx < 0 {
		return s + ";"
	}
	afterCond := scanBalancedParen(s, openIdx)
	cond := strings.TrimSpace(s[openIdx:afterCond])
	rest := strings.TrimSpace(s[afterCond:])
	if rest == "" {
		return "if " + cond + " { }"
	}
	if rest[0] == '{' {
		endBrace := scanBalancedBrace(rest, 0)
		thenBody := rewriteStatementBlock(rest[1:endBrace-1], sc)
		tail := strings.TrimSpace(rest[endBrace:])
		if strings.HasPrefix(tail, "else") {
			elseRest := strings.TrimSpace(strings.TrimPrefix(tail, "else"))
			if strings.HasPrefix(elseRest, "{") && strings.HasSuffix(elseRest, "}") {
				elseBody := rewriteStatementBlock(elseRest[1:len(elseRest)-1], sc)
				return "if " + cond + " {\n" + thenBody + "} else {\n" + elseBody + "}"
			}
			return "if " + cond + " {\n" + thenBody + "} else {\n" + rewriteStatement(elseRest, sc) + "\n}"
		}
		return "if " + cond + " {\n" + thenBody + "}"
	}
	rest = strings.TrimSuffix(rest, ";")
	return "if " + cond + " {\n" + rewriteStatement(rest, sc) + "\n}"
}

// rewriteForStmt lowers GLSL `for (init; cond; post) body` (including comma
// multi-declarators like `for (int i=0, j=num-1; i<num; j=i, i++)`) into a
// WGSL scoped `loop { if !(cond) { break; } ... continuing { ... } }`.
func rewriteForStmt(s string, sc *funcScope) string {
	s = strings.TrimSpace(s)
	openIdx := strings.IndexByte(s, '(')
	if openIdx < 0 {
		return s
	}
	afterHeader := scanBalancedParen(s, openIdx)
	header := s[openIdx+1 : afterHeader-1]
	bodyRaw := strings.TrimSpace(s[afterHeader:])

	parts := splitTopChar(header, ';')
	if len(parts) != 3 {
		return s
	}
	initStr := strings.TrimSpace(parts[0])
	condStr := strings.TrimSpace(parts[1])
	postStr := strings.TrimSpace(parts[2])

	var b strings.Builder
	b.WriteString("{\n")
	if initStr != "" {
		b.WriteString(rewriteForInit(initStr, sc))
	}
	b.WriteString("loop {\n")
	if condStr != "" {
		fmt.Fprintf(&b, "if !(%s) { break; }\n", condStr)
	}
	if strings.HasPrefix(bodyRaw, "{") && strings.HasSuffix(bodyRaw, "}") {
		b.WriteString(rewriteStatementBlock(bodyRaw[1:len(bodyRaw)-1], sc))
	} else {
		bodyRaw = strings.TrimSuffix(bodyRaw, ";")
		b.WriteString(rewriteStatement(bodyRaw, sc))
		b.WriteString("\n")
	}
	if postStr != "" {
		b.WriteString("continuing {\n")
		for _, p := range splitTopChar(postStr, ',') {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if inc, ok := rewriteIncDecExpr(p); ok {
				b.WriteString(inc + ";\n")
			} else {
				b.WriteString(rewriteStatement(p, sc))
				b.WriteString("\n")
			}
		}
		b.WriteString("}\n")
	}
	b.WriteString("}\n}")
	return b.String()
}

func rewriteForInit(initStr string, sc *funcScope) string {
	toks := tokenize(initStr)
	if len(toks) >= 2 && glslDeclTypes[toks[0]] {
		baseType := toks[0]
		rest := stripDeclHead(initStr, false)
		var b strings.Builder
		for _, clause := range splitTopChar(rest, ',') {
			clause = strings.TrimSpace(clause)
			if clause == "" {
				continue
			}
			cToks := tokenize(clause)
			if len(cToks) > 0 {
				sc.vars[cToks[0]] = baseType
			}
			wt, err := mapGLSLType(baseType)
			if err == nil && strings.Contains(clause, "=") {
				eq := strings.IndexByte(clause, '=')
				lhs := strings.TrimSpace(clause[:eq])
				rhs := strings.TrimSpace(clause[eq+1:])
				fmt.Fprintf(&b, "var %s: %s = %s;\n", lhs, wt, rhs)
			} else {
				fmt.Fprintf(&b, "var %s;\n", clause)
			}
		}
		return b.String()
	}
	var b strings.Builder
	for _, clause := range splitTopChar(initStr, ',') {
		clause = strings.TrimSpace(clause)
		if clause != "" {
			b.WriteString(rewriteStatement(clause, sc))
			b.WriteString("\n")
		}
	}
	return b.String()
}

func rewriteIncDecExpr(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "++") {
		v := strings.TrimSpace(strings.TrimSuffix(s, "++"))
		return fmt.Sprintf("%s = %s + 1", v, v), true
	}
	if strings.HasSuffix(s, "--") {
		v := strings.TrimSpace(strings.TrimSuffix(s, "--"))
		return fmt.Sprintf("%s = %s - 1", v, v), true
	}
	if strings.HasPrefix(s, "++") {
		v := strings.TrimSpace(strings.TrimPrefix(s, "++"))
		return fmt.Sprintf("%s = %s + 1", v, v), true
	}
	if strings.HasPrefix(s, "--") {
		v := strings.TrimSpace(strings.TrimPrefix(s, "--"))
		return fmt.Sprintf("%s = %s - 1", v, v), true
	}
	return "", false
}

// rewriteTwoArgAtan rewrites GLSL 2-argument `atan(y, x)` to WGSL `atan2(y, x)`
// while leaving 1-argument `atan(x)` untouched.
func rewriteTwoArgAtan(s string) string {
	var b strings.Builder
	n := len(s)
	i := 0
	for i < n {
		if hasKeywordAt(s, i, "atan") {
			j := i + 4
			for j < n && isSpace(s[j]) {
				j++
			}
			if j < n && s[j] == '(' {
				end := scanBalancedParen(s, j)
				inner := s[j+1 : end-1]
				args := splitTopChar(inner, ',')
				if len(args) == 2 {
					b.WriteString("atan2(")
					b.WriteString(rewriteTwoArgAtan(args[0]))
					b.WriteString(", ")
					b.WriteString(rewriteTwoArgAtan(args[1]))
					b.WriteByte(')')
					i = end
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// rewriteVecScalarMinMax rewrites GLSL vector-scalar broadcasts like `max(w, 0.0)`
// (emitted by gsdf's Extrude and Elongate) into WGSL `max(w, vec2<f32>(0.0))`.
func rewriteVecScalarMinMax(s string, sc *funcScope) string {
	for _, fn := range []string{"max", "min"} {
		s = rewriteVecScalarCall(s, fn, sc)
	}
	return s
}

// rewriteVecIntArgs casts `int` loop indices passed to `vec2(...)`/`vec3(...)`/`vec4(...)`
// (such as `vec3(i, j, k)` in gsdf's Array / Array2D) to `f32(...)` for WGSL.
func rewriteVecIntArgs(s string, sc *funcScope) string {
	for _, fn := range []string{"vec2", "vec3", "vec4"} {
		s = rewriteSingleVecIntCall(s, fn, sc)
	}
	return s
}

func rewriteSingleVecIntCall(s, fn string, sc *funcScope) string {
	var b strings.Builder
	n := len(s)
	i := 0
	for i < n {
		if hasKeywordAt(s, i, fn) {
			j := i + len(fn)
			if j < n && s[j] == '(' {
				end := scanBalancedParen(s, j)
				inner := s[j+1 : end-1]
				args := splitTopChar(inner, ',')
				changed := false
				for k, raw := range args {
					trimmed := strings.TrimSpace(raw)
					if sc.vars[trimmed] == "int" {
						args[k] = "f32(" + trimmed + ")"
						changed = true
					} else {
						sub := rewriteSingleVecIntCall(trimmed, fn, sc)
						if sub != trimmed {
							args[k] = sub
							changed = true
						}
					}
				}
				if changed {
					b.WriteString(fn)
					b.WriteByte('(')
					b.WriteString(strings.Join(args, ", "))
					b.WriteByte(')')
					i = end
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func rewriteVecScalarCall(s, fn string, sc *funcScope) string {
	var b strings.Builder
	n := len(s)
	i := 0
	for i < n {
		if hasKeywordAt(s, i, fn) {
			j := i + len(fn)
			for j < n && isSpace(s[j]) {
				j++
			}
			if j < n && s[j] == '(' {
				end := scanBalancedParen(s, j)
				inner := s[j+1 : end-1]
				args := splitTopChar(inner, ',')
				if len(args) == 2 {
					a0 := rewriteVecScalarCall(strings.TrimSpace(args[0]), fn, sc)
					a1 := rewriteVecScalarCall(strings.TrimSpace(args[1]), fn, sc)
					if vt, ok := inferSimpleVecType(a0, sc); ok && isScalarFloatLiteral(a1) {
						fmt.Fprintf(&b, "%s(%s, %s(%s))", fn, a0, vt, a1)
						i = end
						continue
					}
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func inferSimpleVecType(expr string, sc *funcScope) (string, bool) {
	t, ok := sc.vars[strings.TrimSpace(expr)]
	if !ok {
		return "", false
	}
	switch t {
	case "vec2":
		return "vec2<f32>", true
	case "vec3":
		return "vec3<f32>", true
	case "vec4":
		return "vec4<f32>", true
	default:
		return "", false
	}
}

func isScalarFloatLiteral(expr string) bool {
	expr = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(expr), "-"))
	if expr == "" {
		return false
	}
	dot := false
	for i := 0; i < len(expr); i++ {
		if expr[i] == '.' {
			if dot {
				return false
			}
			dot = true
			continue
		}
		if !isDigit(expr[i]) {
			return false
		}
	}
	return true
}

func splitTopChar(s string, sep byte) []string {
	var out []string
	start := 0
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case sep:
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

type parenSwizzleSpan struct {
	start  int
	lhsEnd int
}

func hoistParenSwizzle(s string) ([]string, string) {
	rewritten := s
	var prelude []string
	n := 0
	for {
		idx, group, swz, found := findParenSwizzle(rewritten)
		if !found {
			break
		}
		name := fmt.Sprintf("_hs%d", n)
		n++
		prelude = append(prelude, fmt.Sprintf("var %s = (%s);", name, group))
		rewritten = rewritten[:idx.start] + name + "." + swz + rewritten[idx.lhsEnd:]
	}
	if n == 0 {
		return nil, s
	}
	return prelude, rewritten
}

var swizzleComponents = map[byte]string{'x': "x", 'y': "y", 'z': "z", 'w': "w"}

func findParenSwizzle(s string) (parenSwizzleSpan, string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] != '(' {
			continue
		}
		prev := byte(0)
		for j := i - 1; j >= 0; j-- {
			if isSpace(s[j]) {
				continue
			}
			prev = s[j]
			break
		}
		if isIdentChar(prev) || prev == ')' || prev == ']' {
			continue
		}
		depth := 0
		closeIdx := -1
		for j := i; j < len(s); j++ {
			switch s[j] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					closeIdx = j
				}
			}
			if closeIdx >= 0 {
				break
			}
		}
		if closeIdx < 0 {
			return parenSwizzleSpan{}, "", "", false
		}
		if closeIdx+1 >= len(s) || s[closeIdx+1] != '.' {
			continue
		}
		k := closeIdx + 2
		swStart := k
		for k < len(s) {
			if _, ok := swizzleComponents[s[k]]; ok {
				k++
				continue
			}
			break
		}
		sw := s[swStart:k]
		if len(sw) < 2 {
			continue
		}
		if k < len(s) && isIdentChar(s[k]) {
			continue
		}
		return parenSwizzleSpan{start: i, lhsEnd: k}, strings.TrimSpace(s[i+1 : closeIdx]), sw, true
	}
	return parenSwizzleSpan{}, "", "", false
}

func expandSwizzleWrite(s string) (string, bool) {
	s = strings.TrimSpace(s)
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case '=':
			if depth != 0 {
				continue
			}
			if i+1 < len(s) && s[i+1] == '=' {
				return "", false
			}
			if i > 0 && (s[i-1] == '=' || s[i-1] == '<' || s[i-1] == '>' || s[i-1] == '!') {
				return "", false
			}
			op := byte(0)
			lhsEnd := i
			if i > 0 && (s[i-1] == '+' || s[i-1] == '-' || s[i-1] == '*' || s[i-1] == '/') {
				op = s[i-1]
				lhsEnd = i - 1
			}
			return buildSwizzleExpansion(strings.TrimSpace(s[:lhsEnd]), op, strings.TrimSpace(s[i+1:]))
		}
	}
	return "", false
}

func buildSwizzleExpansion(lhs string, op byte, rhs string) (string, bool) {
	dot := strings.LastIndexByte(lhs, '.')
	if dot <= 0 {
		return "", false
	}
	base := strings.TrimSpace(lhs[:dot])
	swz := lhs[dot+1:]
	if len(swz) < 2 {
		return "", false
	}
	for i := 0; i < len(swz); i++ {
		if _, ok := swizzleComponents[swz[i]]; !ok {
			return "", false
		}
	}
	for i := 0; i < len(base); i++ {
		if !isIdentChar(base[i]) {
			return "", false
		}
	}
	var b strings.Builder
	b.WriteString("{ let _swz = (")
	b.WriteString(rhs)
	b.WriteString(");")
	for i := 0; i < len(swz); i++ {
		comp := string(swz[i])
		b.WriteString(" ")
		b.WriteString(base)
		b.WriteString(".")
		b.WriteString(comp)
		b.WriteString(" = ")
		if op != 0 {
			b.WriteString(base)
			b.WriteString(".")
			b.WriteString(comp)
			b.WriteString(" ")
			b.WriteByte(op)
			b.WriteString(" ")
		}
		b.WriteString("(_swz).")
		b.WriteString(comp)
		b.WriteString(";")
	}
	b.WriteString(" }")
	return b.String(), true
}

func stripDeclHead(s string, constDecl bool) string {
	s = strings.TrimSpace(s)
	if constDecl {
		s = strings.TrimSpace(strings.TrimPrefix(s, "const"))
	}
	for kw := range glslDeclTypes {
		if strings.HasPrefix(s, kw) && len(s) > len(kw) && isSpace(s[len(kw)]) {
			return strings.TrimSpace(s[len(kw):])
		}
	}
	return s
}

func rewriteTypeKeywords(body string) string {
	return replaceWholeWords(body, map[string]string{
		"vec2": "vec2<f32>",
		"vec3": "vec3<f32>",
		"vec4": "vec4<f32>",
		"mat2": "mat2x2<f32>",
		"mat3": "mat3x3<f32>",
		"mat4": "mat4x4<f32>",
	})
}

func validateIdents(body string, sc *funcScope) error {
	for _, id := range identifiers(body) {
		if glslBuiltins[id] || sc.declared[id] || sc.vars[id] != "" || strings.HasPrefix(id, "_hs") {
			continue
		}
		return fmt.Errorf("unsupported GLSL identifier %q", id)
	}
	return nil
}

var glslBuiltins = map[string]bool{
	"length": true, "abs": true, "min": true, "max": true, "clamp": true,
	"dot": true, "normalize": true, "sign": true, "sqrt": true, "mix": true,
	"floor": true, "fract": true, "mod": true, "round": true, "pow": true,
	"sin": true, "cos": true, "tan": true, "asin": true, "acos": true,
	"atan": true, "atan2": true, "select": true,
	"vec2": true, "vec3": true, "vec4": true,
	"mat2": true, "mat3": true, "mat4": true,
	"f32": true, "i32": true, "u32": true, "bool": true, "array": true,
	"mat2x2": true, "mat3x3": true, "mat4x4": true,
	"return": true, "const": true, "if": true, "else": true, "float": true, "int": true,
	"loop": true, "break": true, "continuing": true,
	"var": true, "let": true, "_swz": true,
}

var glslDeclTypes = map[string]bool{
	"float": true, "int": true, "vec2": true, "vec3": true, "vec4": true,
	"mat2": true, "mat3": true, "mat4": true,
}

func tokenize(s string) []string {
	var toks []string
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if isSpace(c) {
			i++
			continue
		}
		if isIdentStart(c) {
			start := i
			for i < n && isIdentChar(s[i]) {
				i++
			}
			toks = append(toks, s[start:i])
			continue
		}
		toks = append(toks, string(c))
		i++
	}
	return toks
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func identifiers(s string) []string {
	var ids []string
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if isDigit(c) {
			i = skipNumberLiteral(s, i)
			continue
		}
		if isIdentStart(c) {
			start := i
			for i < n && isIdentChar(s[i]) {
				i++
			}
			if start > 0 && s[start-1] == '.' {
				continue
			}
			ids = append(ids, s[start:i])
			continue
		}
		i++
	}
	return ids
}

func skipNumberLiteral(s string, i int) int {
	n := len(s)
	for i < n && isDigit(s[i]) {
		i++
	}
	if i < n && s[i] == '.' {
		i++
		for i < n && isDigit(s[i]) {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		for i < n && isDigit(s[i]) {
			i++
		}
	}
	return i
}

func replaceWholeWords(s string, repl map[string]string) string {
	var b strings.Builder
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if isIdentStart(c) {
			start := i
			for i < n && isIdentChar(s[i]) {
				i++
			}
			word := s[start:i]
			precededByDot := start > 0 && s[start-1] == '.'
			followedByAngle := i < n && s[i] == '<'
			if r, ok := repl[word]; ok && !precededByDot && !followedByAngle {
				b.WriteString(r)
			} else {
				b.WriteString(word)
			}
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func normalizeFloatLiterals(s string) string {
	var b strings.Builder
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if isIdentStart(c) {
			start := i
			for i < n && isIdentChar(s[i]) {
				i++
			}
			b.WriteString(s[start:i])
			continue
		}
		if isDigit(c) {
			start := i
			for i < n && isDigit(s[i]) {
				i++
			}
			if i < n && s[i] == '.' {
				i++
				fracStart := i
				for i < n && isDigit(s[i]) {
					i++
				}
				b.WriteString(s[start : fracStart-1])
				b.WriteByte('.')
				if fracStart == i {
					b.WriteByte('0')
				} else {
					b.WriteString(s[fracStart:i])
				}
			} else {
				b.WriteString(s[start:i])
			}
			if i < n && (s[i] == 'e' || s[i] == 'E') {
				expStart := i
				i++
				if i < n && (s[i] == '+' || s[i] == '-') {
					i++
				}
				for i < n && isDigit(s[i]) {
					i++
				}
				b.WriteString(s[expStart:i])
			}
			continue
		}
		if c == '.' && i+1 < n && isDigit(s[i+1]) {
			prev := byte(0)
			if i > 0 {
				prev = s[i-1]
			}
			if !isIdentChar(prev) && prev != ')' && prev != ']' {
				b.WriteString("0.")
				i++
				for i < n && isDigit(s[i]) {
					b.WriteByte(s[i])
					i++
				}
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}
