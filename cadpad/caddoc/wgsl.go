package caddoc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/chewxy/math32"
	"github.com/soypat/geometry/ms3"
	"github.com/soypat/gsdf/glbuild"
	"github.com/soypat/gsdf/gsdfaux/simplesdf"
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
			let ao = clamp(0.55 + 0.45 * clamp(dShadow / max(0.05, cell * 0.8), 0.0, 1.0), 0.45, 1.0);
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
		glsl, err := generatePartGLSL(part.SDF)
		if err != nil {
			return "", fmt.Errorf("glsl %q: %w", part.Name, err)
		}
		prefix := fmt.Sprintf("part%d_", idx)
		wgslFuncs, topFn, err := transpileGLSLWithPrefix(glsl, prefix)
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

func generatePartGLSL(s simplesdf.SDF3) (string, error) {
	var buf bytes.Buffer
	prog := glbuild.NewDefaultProgrammer()
	if _, _, _, err := prog.WriteSDFDecl(&buf, s.Shader()); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// -----------------------------------------------------------------------------
// GLSL -> WGSL Transpiler (supporting multi-part function prefixing)
// -----------------------------------------------------------------------------

type glslFunc struct {
	returnType string
	name       string
	params     string
	body       string
}

func transpileGLSLWithPrefix(glsl, prefix string) (string, string, error) {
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
		prefixed := prefix + f.name
		rename[f.name] = prefixed
		declared[f.name] = true
		declared[prefixed] = true
	}

	var out strings.Builder
	for _, f := range funcs {
		f.name = rename[f.name]
		f.body = replaceWholeWords(f.body, rename)
		w, err := transpileGLSLFunction(f, declared)
		if err != nil {
			return "", "", err
		}
		out.WriteString(w)
		out.WriteByte('\n')
	}
	topName := rename[funcs[len(funcs)-1].name]
	return out.String(), topName, nil
}

func splitGLSLFunctions(glsl string) ([]glslFunc, error) {
	var funcs []glslFunc
	i := 0
	n := len(glsl)
	for i < n {
		for i < n && isSpace(glsl[i]) {
			i++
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
			name:       name,
			params:     params,
			body:       body,
		})
	}
	return funcs, nil
}

func transpileGLSLFunction(f glslFunc, declared map[string]bool) (string, error) {
	retType, err := mapGLSLType(f.returnType)
	if err != nil {
		return "", fmt.Errorf("transpile %s: return type: %w", f.name, err)
	}
	mutated := assignedParams(f.body, paramNames(f.params))
	params, err := rewriteParams(f.params, mutated)
	if err != nil {
		return "", fmt.Errorf("transpile %s: %w", f.name, err)
	}
	scope := paramNames(f.params)
	for name := range collectLocals(f.body) {
		scope[name] = true
	}
	body, err := rewriteBody(f.body, declared, scope)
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
	case "vec2":
		return "vec2<f32>", nil
	case "vec3":
		return "vec3<f32>", nil
	case "vec4":
		return "vec4<f32>", nil
	case "mat3":
		return "mat3x3<f32>", nil
	case "mat4":
		return "mat4x4<f32>", nil
	default:
		return "", fmt.Errorf("unsupported type %q", t)
	}
}

func rewriteBody(body string, declared, scope map[string]bool) (string, error) {
	body = normalizeFloatLiterals(body)
	body = rewriteStatements(body)
	body = rewriteTypeKeywords(body)
	if err := validateIdents(body, declared, scope); err != nil {
		return "", err
	}
	return body, nil
}

func rewriteStatements(body string) string {
	stmts := splitStatements(body)
	var out strings.Builder
	for _, s := range stmts {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		out.WriteString(rewriteStatement(trimmed))
		out.WriteString("\n")
	}
	return out.String()
}

func splitStatements(body string) []string {
	var stmts []string
	start := 0
	for i := 0; i < len(body); i++ {
		if body[i] == ';' {
			stmts = append(stmts, body[start:i])
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(body[start:]); rest != "" {
		stmts = append(stmts, body[start:])
	}
	return stmts
}

func rewriteStatement(s string) string {
	toks := tokenize(s)
	if len(toks) == 0 {
		return s + ";"
	}
	if toks[0] == "if" {
		return rewriteBracelessIf(s)
	}
	if prelude, rewritten := hoistParenSwizzle(s); len(prelude) > 0 {
		var b strings.Builder
		for _, p := range prelude {
			b.WriteString(p)
			b.WriteString("\n")
		}
		b.WriteString(rewriteStatement(rewritten))
		return b.String()
	}
	if toks[0] == "const" && len(toks) >= 3 && glslDeclTypes[toks[1]] {
		return "let " + stripDeclHead(s, true) + ";"
	}
	if glslDeclTypes[toks[0]] && len(toks) >= 2 && isIdentStart(toks[1][0]) && !glslDeclTypes[toks[1]] {
		return "var " + stripDeclHead(s, false) + ";"
	}
	if exp, ok := expandSwizzleWrite(s); ok {
		return exp
	}
	return s + ";"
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

func rewriteBracelessIf(s string) string {
	s = strings.TrimSpace(s)
	openIdx := strings.IndexByte(s, '(')
	if openIdx < 0 {
		return s + ";"
	}
	depth := 0
	closeIdx := -1
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				closeIdx = i
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 0 {
		return s + ";"
	}
	cond := strings.TrimSpace(s[openIdx : closeIdx+1])
	controlled := strings.TrimSpace(s[closeIdx+1:])
	if controlled == "" {
		return "if " + cond + " { }"
	}
	return "if " + cond + " { " + controlled + "; }"
}

func rewriteTypeKeywords(body string) string {
	return replaceWholeWords(body, map[string]string{
		"vec2": "vec2<f32>",
		"vec3": "vec3<f32>",
		"vec4": "vec4<f32>",
		"mat3": "mat3x3<f32>",
		"mat4": "mat4x4<f32>",
	})
}

func validateIdents(body string, declared, scope map[string]bool) error {
	for _, id := range identifiers(body) {
		if glslBuiltins[id] || declared[id] || scope[id] || strings.HasPrefix(id, "_hs") {
			continue
		}
		return fmt.Errorf("unsupported GLSL identifier %q", id)
	}
	return nil
}

var glslBuiltins = map[string]bool{
	"length": true, "abs": true, "min": true, "max": true, "clamp": true,
	"dot": true, "normalize": true, "sign": true, "sqrt": true, "mix": true,
	"floor": true, "fract": true, "mod": true, "sin": true, "cos": true,
	"tan": true, "asin": true, "acos": true, "atan": true,
	"vec2": true, "vec3": true, "vec4": true, "mat3": true, "mat4": true,
	"f32": true, "mat3x3": true, "mat4x4": true,
	"return": true, "const": true, "if": true, "float": true,
	"var": true, "let": true, "_swz": true,
}

var glslDeclTypes = map[string]bool{
	"float": true, "vec2": true, "vec3": true, "vec4": true,
	"mat3": true, "mat4": true,
}

func paramNames(params string) map[string]bool {
	names := make(map[string]bool)
	params = strings.TrimSpace(params)
	if params == "" {
		return names
	}
	for _, p := range strings.Split(params, ",") {
		fields := strings.Fields(strings.TrimSpace(p))
		if len(fields) == 2 {
			names[fields[1]] = true
		}
	}
	return names
}

func collectLocals(body string) map[string]bool {
	locals := make(map[string]bool)
	toks := tokenize(body)
	for i := 0; i < len(toks)-1; i++ {
		if !glslDeclTypes[toks[i]] {
			continue
		}
		next := toks[i+1]
		if next == "" || !isIdentStart(next[0]) || glslDeclTypes[next] {
			continue
		}
		locals[next] = true
	}
	return locals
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
			if r, ok := repl[word]; ok && !precededByDot {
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
