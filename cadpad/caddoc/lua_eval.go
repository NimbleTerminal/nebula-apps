// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package caddoc implements sandboxed Lua SDF evaluation (binding the full
// github.com/soypat/gsdf 2D/3D CAD builder, ms2.PolygonBuilder sketcher,
// forge/threads mechanical fasteners, and forge/textsdf ISO-3098 lettering),
// GLSL-to-WGSL shader transpilation, CPU octree mesh extraction, orthographic
// cross-sections, 4-view contact sheets, STL export, and LLM tool helpers.
package caddoc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image/color"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chewxy/math32"
	"github.com/soypat/geometry/ms2"
	"github.com/soypat/geometry/ms3"
	"github.com/soypat/gsdf/forge/threads"
	"github.com/soypat/gsdf/gleval"
	"github.com/soypat/gsdf/glrender"
	"github.com/soypat/gsdf/gpusdf/glbuild"
	lua "github.com/yuin/gopher-lua"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nt3d"
	nt3dmath "nimbleterminal.dev/nt3d/math"
)

const (
	// DefaultLuaTimeout bounds execution of a single Lua CAD script.
	DefaultLuaTimeout = 5 * time.Second
	// MaxConsoleBytes caps captured Lua print(...) output per run.
	MaxConsoleBytes = 32 * 1024
	// MaxLuaBytes bounds incoming Lua script size.
	MaxLuaBytes = 256 * 1024
	// MaxRegisteredParts bounds registered SDF parts in a single scene.
	MaxRegisteredParts = 32

	defaultPreviewMeshDivisions = 48
)

// DefaultPartColor is cadpad's signature CAD cyan-ice surface tint.
var DefaultPartColor = color.NRGBA{R: 217, G: 242, B: 255, A: 255}

// PartMeta summarizes one registered 3D SDF part for JSON telemetry and UI inspection.
type PartMeta struct {
	Name  string     `json:"name"`
	Color string     `json:"color,omitempty"`
	Min   [3]float64 `json:"min"`
	Max   [3]float64 `json:"max"`
	Size  [3]float64 `json:"size"`
}

// Metadata summarizes an evaluated CAD Document.
type Metadata struct {
	PartCount int        `json:"part_count"`
	Selected  string     `json:"selected"`
	BoundsMin [3]float64 `json:"bounds_min"`
	BoundsMax [3]float64 `json:"bounds_max"`
	BoundsSz  [3]float64 `json:"bounds_size"`
	Parts     []PartMeta `json:"parts"`
}

// Part holds an evaluated, immutable named SDF3 shape, its display tint,
// its pre-validated bounding box, and a lazy cached triangle mesh.
type Part struct {
	Name     string
	SDF      SDF3
	ColorHex string
	Color    color.NRGBA
	Bounds   ms3.Box

	meshOnce sync.Once
	meshTris []ms3.Triangle
	meshErr  error
}

// Triangles marches p.SDF into a triangle mesh on first demand and caches the result.
func (p *Part) Triangles() ([]ms3.Triangle, error) {
	p.meshOnce.Do(func() {
		p.meshTris, p.meshErr = MeshSDF(p.SDF, 0)
	})
	return p.meshTris, p.meshErr
}

// Document is an immutable, validated CAD assembly produced from a Lua script.
type Document struct {
	Hash     string
	Lua      string
	Console  string
	Parts    []*Part
	Selected string
	Bounds   ms3.Box
	Metadata Metadata
}

// FindPart returns the named *Part or nil.
func (d *Document) FindPart(name string) *Part {
	if d == nil {
		return nil
	}
	for _, p := range d.Parts {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// VisibleParts returns the subset of parts to display in 3D:
//   - If selectedOverride names a valid part, returns just that part.
//   - Otherwise, if 2+ parts carry explicit colors, returns all colored parts
//     (or all parts when every part in a multi-part assembly was registered).
//   - Otherwise returns the primary (last-registered) part.
func (d *Document) VisibleParts(selectedOverride string) []*Part {
	if d == nil || len(d.Parts) == 0 {
		return nil
	}
	if selectedOverride != "" && selectedOverride != "*" && selectedOverride != "all" {
		if p := d.FindPart(selectedOverride); p != nil {
			return []*Part{p}
		}
	}
	if selectedOverride == "*" || selectedOverride == "all" || len(d.Parts) > 1 {
		colored := 0
		for _, p := range d.Parts {
			if p.ColorHex != "" {
				colored++
			}
		}
		if selectedOverride == "*" || selectedOverride == "all" || colored >= 2 {
			return append([]*Part(nil), d.Parts...)
		}
	}
	if p := d.FindPart(d.Selected); p != nil {
		return []*Part{p}
	}
	return []*Part{d.Parts[len(d.Parts)-1]}
}

// DocumentFromScene extracts the analytical *Document attached to a Nebula
// "scene<sdf>" Value, if present.
func DocumentFromScene(scn *nebula.Scene) (*Document, bool) {
	if scn == nil {
		return nil, false
	}
	doc, ok := scn.Payload().(*Document)
	return doc, ok && doc != nil
}

// ToNebulaScene wraps doc in a first-class Nebula "scene<sdf>" Scene whose
// analytical SDF payload is immediately available to GPU raymarchers and 2D
// slice nodes, while polygon SceneObjects are octree-marched lazily on first
// Objects(ctx) demand (e.g. for surface/nt3d@1, gpu/scene3d@1, or Studio taps).
func (d *Document) ToNebulaScene() (*nebula.Scene, error) {
	if d == nil || len(d.Parts) == 0 {
		return nil, fmt.Errorf("caddoc: cannot wrap empty CAD document as Scene")
	}
	name := d.Selected
	if len(d.Parts) > 1 {
		name = fmt.Sprintf("%s (+%d)", d.Selected, len(d.Parts)-1)
	}
	return nebula.NewLazyScene(nebula.SceneOptions{
		Format:          "sdf",
		Name:            name,
		Payload:         d,
		ObjectCountHint: len(d.Parts),
		NormalizeToUnit: true,
	}, func(ctx context.Context) ([]nebula.SceneObject, error) {
		parts := d.VisibleParts("*")
		objs := make([]nebula.SceneObject, 0, len(parts))
		for _, part := range parts {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			tris, err := part.Triangles()
			if err != nil {
				return nil, fmt.Errorf("mesh %q: %w", part.Name, err)
			}
			geom := trianglesToNT3DGeometry(tris, part.Color)
			objs = append(objs, nebula.SceneObject{
				Name:      part.Name,
				Geometry:  geom,
				Transform: nt3dmath.Identity(),
				Color:     color.RGBA{R: part.Color.R, G: part.Color.G, B: part.Color.B, A: 255},
				Textured:  false,
			})
		}
		return objs, nil
	})
}

func trianglesToNT3DGeometry(tris []ms3.Triangle, tint color.NRGBA) nt3d.Geometry {
	col := color.RGBA{R: tint.R, G: tint.G, B: tint.B, A: 255}
	if tint.A == 0 {
		col = color.RGBA{R: DefaultPartColor.R, G: DefaultPartColor.G, B: DefaultPartColor.B, A: 255}
	}
	verts := make([]nt3d.Vertex, 0, len(tris)*3)
	indices := make([]uint32, 0, len(tris)*3)
	for _, tri := range tris {
		e1 := ms3.Sub(tri[1], tri[0])
		e2 := ms3.Sub(tri[2], tri[0])
		n := ms3.Cross(e1, e2)
		nl := ms3.Norm(n)
		if nl > 1e-12 {
			n = ms3.Scale(1/nl, n)
		} else {
			n = ms3.Vec{Z: 1}
		}
		nv := nt3dmath.Vec3{X: n.X, Y: n.Y, Z: n.Z}
		base := uint32(len(verts))
		for k := range 3 {
			verts = append(verts, nt3d.Vertex{
				Position: nt3dmath.Vec3{X: tri[k].X, Y: tri[k].Y, Z: tri[k].Z},
				Normal:   nv,
				Color:    col,
			})
		}
		indices = append(indices, base, base+1, base+2)
	}
	g := nt3d.Geometry{
		Vertices: verts,
		Indices:  indices,
		Material: &nt3d.Material{
			Phong: nt3d.PhongStyle{Specular: 0.42, Shininess: 44},
		},
	}
	g.Bounds = nt3d.GeometryBounds(g)
	return g
}

// MeshSDF marches s3 to a triangle mesh via gsdf's octree mesher.
func MeshSDF(s3 SDF3, cubeResolution float32) ([]ms3.Triangle, error) {
	if s3.Shader() == nil {
		return nil, fmt.Errorf("nil SDF3 shader")
	}
	sdf, err := gleval.NewCPUSDF3(s3.Shader())
	if err != nil {
		return nil, fmt.Errorf("NewCPUSDF3: %w", err)
	}
	if cubeResolution <= 0 {
		bb := sdf.Bounds()
		sz := bb.Size()
		diag := math32.Sqrt(sz.X*sz.X + sz.Y*sz.Y + sz.Z*sz.Z)
		if diag <= 0 || math.IsNaN(float64(diag)) || math.IsInf(float64(diag), 0) {
			diag = 1
		}
		cubeResolution = diag / defaultPreviewMeshDivisions
	}
	oct, err := glrender.NewOctreeRenderer(sdf, cubeResolution, 1<<14)
	if err != nil {
		return nil, fmt.Errorf("octree renderer: %w", err)
	}
	tris, err := glrender.RenderAll(oct, nil)
	if err != nil {
		return nil, fmt.Errorf("march SDF: %w", err)
	}
	return tris, nil
}

// EvalOptions configures sandboxed Lua evaluation (such as an attached
// *os.Root-confined parametric module Library for `require(...)`).
type EvalOptions struct {
	Library *Library
}

// EvaluateLua executes script inside cadpad's capability-free Lua sandbox
// (5s timeout, isolated per-VM gsdf.Builder, built-in `std.*` modules, no
// OS/IO/filesystem access, bounded print capture) and validates that at least
// one finite, error-free SDF3 part was registered via sdf.register.
func EvaluateLua(ctx context.Context, script string) (*Document, error) {
	return EvaluateLuaWithOptions(ctx, script, EvalOptions{Library: DefaultReadOnlyLibrary()})
}

// EvaluateLuaWithOptions executes script with explicit EvalOptions (allowing
// `require("<module>")` against a configured parametric Library).
func EvaluateLuaWithOptions(ctx context.Context, script string, opts EvalOptions) (*Document, error) {
	trimmed := strings.TrimSpace(script)
	if trimmed == "" {
		return nil, fmt.Errorf("caddoc: empty Lua script")
	}
	if len(script) > MaxLuaBytes {
		return nil, fmt.Errorf("caddoc: Lua script (%d B) exceeds max %d B", len(script), MaxLuaBytes)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lib := opts.Library
	if lib == nil {
		lib = DefaultReadOnlyLibrary()
	}

	L := lua.NewState(lua.Options{
		SkipOpenLibs:  true,
		CallStackSize: 256,
		RegistrySize:  1024 * 32,
	})
	defer L.Close()
	openSafeLuaLibs(L)

	var (
		bld       = NewSDFBuilder()
		console   strings.Builder
		truncated bool
		order     []string
		byName    = make(map[string]*stagedPart)
	)

	L.SetGlobal("print", L.NewFunction(func(L *lua.LState) int {
		write := func(text string) {
			rem := MaxConsoleBytes - console.Len()
			if rem <= 0 {
				truncated = true
				return
			}
			if len(text) > rem {
				text = text[:rem]
				truncated = true
			}
			console.WriteString(text)
		}
		for i, top := 1, L.GetTop(); i <= top; i++ {
			if i > 1 {
				write("\t")
			}
			write(L.ToStringMeta(L.Get(i)).String())
		}
		write("\n")
		return 0
	}))

	installSDFModule(L, bld, func(name string, s SDF3, colHex string, col color.NRGBA) error {
		name = strings.TrimSpace(name)
		if name == "" {
			return fmt.Errorf("sdf.register: part name must not be empty")
		}
		if _, exists := byName[name]; !exists {
			if len(order) >= MaxRegisteredParts {
				return fmt.Errorf("sdf.register: exceeded maximum of %d parts", MaxRegisteredParts)
			}
			order = append(order, name)
		}
		sh := s.Shader()
		if sh != nil {
			_ = glbuild.ShortenNames3D(&sh, 32)
			s = NewSDF3(sh)
		}
		byName[name] = &stagedPart{
			name:     name,
			sdf:      s,
			colorHex: colHex,
			color:    col,
		}
		return nil
	})
	installSandboxedRequire(L, lib, nil)

	execCtx, cancel := context.WithTimeout(ctx, DefaultLuaTimeout)
	defer cancel()
	L.SetContext(scriptContext(execCtx))
	err := L.DoString(script)
	L.RemoveContext()

	consoleOut := console.String()
	if truncated {
		consoleOut += "\n[Lua output truncated]"
	}
	if err != nil {
		formatted := formatLuaEvalError(script, err)
		if consoleOut != "" {
			return nil, fmt.Errorf("%s\nConsole:\n%s", formatted, strings.TrimSpace(consoleOut))
		}
		return nil, fmt.Errorf("%s", formatted)
	}
	if sdfErr := bld.Raw().Err(); sdfErr != nil {
		bld.Raw().ClearErrors()
		return nil, fmt.Errorf("SDF construction error: %w", sdfErr)
	}
	if len(order) == 0 {
		return nil, fmt.Errorf("Lua script finished without calling sdf.register(name, shape); register at least one 3D part")
	}

	parts := make([]*Part, 0, len(order))
	partMetas := make([]PartMeta, 0, len(order))
	var totalBB ms3.Box
	hasTotalBB := false

	for _, name := range order {
		sp := byName[name]
		if sp.sdf.Shader() == nil {
			return nil, fmt.Errorf("part %q registered a nil SDF3 shader", name)
		}
		cpuEval, cErr := gleval.NewCPUSDF3(sp.sdf.Shader())
		if cErr != nil {
			return nil, fmt.Errorf("part %q invalid SDF shader: %w", name, cErr)
		}
		bb := cpuEval.Bounds()
		sz := bb.Size()
		if !isFiniteVec(bb.Min) || !isFiniteVec(bb.Max) || sz.X <= 0 || sz.Y <= 0 || sz.Z <= 0 {
			return nil, fmt.Errorf("part %q has invalid or degenerate bounding box min=%v max=%v", name, bb.Min, bb.Max)
		}

		tint := sp.color
		if tint.A == 0 {
			tint = DefaultPartColor
		}
		p := &Part{
			Name:     name,
			SDF:      sp.sdf,
			ColorHex: sp.colorHex,
			Color:    tint,
			Bounds:   bb,
		}
		parts = append(parts, p)
		partMetas = append(partMetas, PartMeta{
			Name:  name,
			Color: sp.colorHex,
			Min:   [3]float64{round3(bb.Min.X), round3(bb.Min.Y), round3(bb.Min.Z)},
			Max:   [3]float64{round3(bb.Max.X), round3(bb.Max.Y), round3(bb.Max.Z)},
			Size:  [3]float64{round3(sz.X), round3(sz.Y), round3(sz.Z)},
		})
		if !hasTotalBB {
			totalBB = bb
			hasTotalBB = true
		} else {
			totalBB.Min = ms3.MinElem(totalBB.Min, bb.Min)
			totalBB.Max = ms3.MaxElem(totalBB.Max, bb.Max)
		}
	}

	selected := parts[len(parts)-1].Name
	tsz := totalBB.Size()
	sum := sha256.Sum256([]byte(script))

	return &Document{
		Hash:     hex.EncodeToString(sum[:16]),
		Lua:      script,
		Console:  consoleOut,
		Parts:    parts,
		Selected: selected,
		Bounds:   totalBB,
		Metadata: Metadata{
			PartCount: len(parts),
			Selected:  selected,
			BoundsMin: [3]float64{round3(totalBB.Min.X), round3(totalBB.Min.Y), round3(totalBB.Min.Z)},
			BoundsMax: [3]float64{round3(totalBB.Max.X), round3(totalBB.Max.Y), round3(totalBB.Max.Z)},
			BoundsSz:  [3]float64{round3(tsz.X), round3(tsz.Y), round3(tsz.Z)},
			Parts:     partMetas,
		},
	}, nil
}

type stagedPart struct {
	name     string
	sdf      SDF3
	colorHex string
	color    color.NRGBA
}

type luaSketch struct {
	poly ms2.PolygonBuilder
}

func isFiniteVec(v ms3.Vec) bool {
	return !math.IsNaN(float64(v.X)) && !math.IsInf(float64(v.X), 0) &&
		!math.IsNaN(float64(v.Y)) && !math.IsInf(float64(v.Y), 0) &&
		!math.IsNaN(float64(v.Z)) && !math.IsInf(float64(v.Z), 0)
}

func round3(v float32) float64 {
	return math.Round(float64(v)*1000) / 1000
}

func openSafeLuaLibs(L *lua.LState) {
	for _, open := range []lua.LGFunction{
		lua.OpenBase,
		lua.OpenTable,
		lua.OpenString,
		lua.OpenMath,
		lua.OpenCoroutine,
	} {
		L.Push(L.NewFunction(open))
		L.Call(0, 0)
	}
	limitLuaStrings(L)
	// Lua 5.3+ compatibility: allow math.atan(y, x) with 2 arguments in addition to 1-arg math.atan(x).
	if mathTbl, ok := L.GetGlobal("math").(*lua.LTable); ok {
		mathTbl.RawSetString("atan", L.NewFunction(func(L *lua.LState) int {
			y := float64(L.CheckNumber(1))
			if L.GetTop() >= 2 && L.Get(2) != lua.LNil {
				x := float64(L.CheckNumber(2))
				L.Push(lua.LNumber(math.Atan2(y, x)))
				return 1
			}
			L.Push(lua.LNumber(math.Atan(y)))
			return 1
		}))
	}
	for _, forbidden := range []string{
		"collectgarbage", "dofile", "loadfile", "module", "print", "_printregs",
	} {
		L.SetGlobal(forbidden, lua.LNil)
	}
}

var luaErrorLineRE = regexp.MustCompile(`<[^>]+>(?::|\s+line:)(\d+)`)

func installSandboxedRequire(L *lua.LState, lib *Library, overrides map[string]string) {
	loaded := make(map[string]lua.LValue)
	inProgress := make(map[string]bool)
	var stack []string

	L.SetGlobal("require", L.NewFunction(func(L *lua.LState) int {
		rawMod := L.CheckString(1)
		if rawMod == "sdf" {
			L.Push(L.GetGlobal("sdf"))
			return 1
		}
		modName, _, nErr := NormalizeModuleName(rawMod)
		if nErr != nil {
			L.RaiseError("require(%q): %v", rawMod, nErr)
			return 0
		}
		if cached, ok := loaded[modName]; ok {
			L.Push(cached)
			return 1
		}
		if inProgress[modName] {
			chain := append(append([]string(nil), stack...), modName)
			L.RaiseError("circular require detected: %s", strings.Join(chain, " -> "))
			return 0
		}

		var (
			modSrc string
			found  bool
		)
		if overrides != nil {
			modSrc, found = overrides[modName]
		}
		if !found && lib != nil {
			var rErr error
			_, modSrc, found, rErr = lib.ResolveSource(modName)
			if rErr != nil {
				L.RaiseError("require(%q): %v", modName, rErr)
				return 0
			}
		}
		if !found {
			L.RaiseError("module %q is not available in cadpad sandbox or parametric library (built-ins: \"sdf\", \"std.fasteners\", \"std.enclosures\", \"std.gears\")", rawMod)
			return 0
		}

		inProgress[modName] = true
		stack = append(stack, modName)
		defer func() {
			delete(inProgress, modName)
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}()

		fn, loadErr := L.Load(strings.NewReader(modSrc), "<"+modName+">")
		if loadErr != nil {
			L.RaiseError("%s", formatNamedLuaError(modName, modSrc, loadErr))
			return 0
		}
		L.Push(fn)
		if callErr := L.PCall(0, 1, nil); callErr != nil {
			L.RaiseError("%s", formatNamedLuaError(modName, modSrc, callErr))
			return 0
		}
		ret := L.Get(-1)
		L.Pop(1)
		if ret == lua.LNil {
			ret = lua.LTrue
		}
		loaded[modName] = ret
		L.Push(ret)
		return 1
	}))
}

func formatLuaEvalError(script string, err error) string {
	return formatNamedLuaError("string", script, err)
}

func formatNamedLuaError(chunkName, script string, err error) string {
	rawMsg := strings.TrimSpace(err.Error())
	lines := strings.Split(strings.ReplaceAll(script, "\r\n", "\n"), "\n")

	var b strings.Builder
	b.WriteString("Lua 5.1 error: ")
	b.WriteString(rawMsg)

	var errLine int
	chunkRE := regexp.MustCompile(`<` + regexp.QuoteMeta(chunkName) + `>(?::|\s+line:)(\d+)`)
	if m := chunkRE.FindStringSubmatch(rawMsg); len(m) == 2 {
		errLine, _ = strconv.Atoi(m[1])
	}
	if errLine >= 1 && errLine <= len(lines) {
		b.WriteString("\nSource context:\n")
		lo := max(1, errLine-2)
		hi := min(len(lines), errLine+2)
		for ln := lo; ln <= hi; ln++ {
			prefix := "   "
			if ln == errLine {
				prefix = ">> "
			}
			fmt.Fprintf(&b, "%s%3d | %s\n", prefix, ln, lines[ln-1])
		}
	} else {
		b.WriteByte('\n')
	}

	var hints []string
	checkArea := script
	if errLine >= 1 && errLine <= len(lines) {
		lo := max(0, errLine-3)
		hi := min(len(lines), errLine+2)
		checkArea = strings.Join(lines[lo:hi], "\n")
	}
	if strings.Contains(checkArea, "//") {
		hints = append(hints, "This sandbox runs Lua 5.1 (gopher-lua): `//` is INVALID for both comments and integer division — use `--` for comments and `math.floor(a / b)` for floor division.")
	}
	if strings.Contains(checkArea, "!=") {
		hints = append(hints, "Use `~=` instead of `!=` for inequality in Lua.")
	}
	if strings.Contains(checkArea, "+=") || strings.Contains(checkArea, "-=") || strings.Contains(checkArea, "*=") || strings.Contains(checkArea, "/=") {
		hints = append(hints, "Lua does not support `+=` / `-=` / `*=` compound assignment; write `x = x + ...`.")
	}
	if strings.Contains(checkArea, "continue") || strings.Contains(checkArea, "goto ") || strings.Contains(checkArea, "::") {
		hints = append(hints, "Lua 5.1 has no `continue` or `goto` statement; wrap the loop body in an `if ... then ... end` guard.")
	}
	if strings.Contains(checkArea, "<<") || strings.Contains(checkArea, ">>") || strings.Contains(checkArea, " & ") || strings.Contains(checkArea, " | ") {
		hints = append(hints, "Lua 5.1 has no bitwise operators (`<<`, `>>`, `&`, `|`).")
	}
	if strings.Contains(rawMsg, "expected sdf3") || strings.Contains(rawMsg, "expected sdf2") || strings.Contains(rawMsg, "attempt to index a non-table") {
		hints = append(hints, "Call SDF shape methods with colon syntax `shape:translate(...)` / `shape:union(...)` (not dot `shape.translate(...)`), and extrude 2D profiles (`:extrude(h)`) before 3D booleans or `sdf.register`.")
	}
	if len(hints) > 0 {
		b.WriteString("Hint: ")
		b.WriteString(strings.Join(hints, " "))
	}
	return strings.TrimRight(b.String(), "\n")
}

func installSDFModule(
	L *lua.LState,
	bld *SDFBuilder,
	onRegister func(name string, s SDF3, colHex string, col color.NRGBA) error,
) {
	must3D := func(L *lua.LState, s SDF3, err error) int {
		if err != nil {
			L.RaiseError("%v", err)
			return 0
		}
		return pushLuaSDF3(L, s)
	}
	must2D := func(L *lua.LState, s SDF2, err error) int {
		if err != nil {
			L.RaiseError("%v", err)
			return 0
		}
		return pushLuaSDF2(L, s)
	}

	// --- SDF3 Metatable ---
	mt3 := L.NewTypeMetatable("sdf3")
	translate3Fn := func(L *lua.LState) int {
		s, err := bld.Translate3D(
			checkLuaSDF3(L, 1),
			float32(L.CheckNumber(2)),
			float32(L.CheckNumber(3)),
			float32(L.CheckNumber(4)),
		)
		return must3D(L, s, err)
	}
	mirror3Fn := func(L *lua.LState) int {
		s, err := bld.Mirror3D(
			checkLuaSDF3(L, 1),
			L.OptBool(2, false),
			L.OptBool(3, false),
			L.OptBool(4, false),
		)
		return must3D(L, s, err)
	}
	L.SetField(mt3, "__index", L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"union": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			others := make([]SDF3, 0, max(0, L.GetTop()-1))
			for i := 2; i <= L.GetTop(); i++ {
				others = append(others, checkLuaSDF3(L, i))
			}
			s, err := bld.Union3D(self, others...)
			return must3D(L, s, err)
		},
		"smooth_union": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			k := float32(L.CheckNumber(2))
			others := make([]SDF3, 0, max(0, L.GetTop()-2))
			for i := 3; i <= L.GetTop(); i++ {
				others = append(others, checkLuaSDF3(L, i))
			}
			s, err := bld.SmoothUnion3D(k, self, others...)
			return must3D(L, s, err)
		},
		"diff": func(L *lua.LState) int {
			s, err := bld.Diff3D(checkLuaSDF3(L, 1), checkLuaSDF3(L, 2))
			return must3D(L, s, err)
		},
		"difference": func(L *lua.LState) int {
			s, err := bld.Diff3D(checkLuaSDF3(L, 1), checkLuaSDF3(L, 2))
			return must3D(L, s, err)
		},
		"sub": func(L *lua.LState) int {
			s, err := bld.Diff3D(checkLuaSDF3(L, 1), checkLuaSDF3(L, 2))
			return must3D(L, s, err)
		},
		"smooth_diff": func(L *lua.LState) int {
			s, err := bld.SmoothDiff3D(float32(L.CheckNumber(2)), checkLuaSDF3(L, 1), checkLuaSDF3(L, 3))
			return must3D(L, s, err)
		},
		"intersect": func(L *lua.LState) int {
			s, err := bld.Intersect3D(checkLuaSDF3(L, 1), checkLuaSDF3(L, 2))
			return must3D(L, s, err)
		},
		"smooth_intersect": func(L *lua.LState) int {
			s, err := bld.SmoothIntersect3D(float32(L.CheckNumber(2)), checkLuaSDF3(L, 1), checkLuaSDF3(L, 3))
			return must3D(L, s, err)
		},
		"xor": func(L *lua.LState) int {
			s, err := bld.Xor3D(checkLuaSDF3(L, 1), checkLuaSDF3(L, 2))
			return must3D(L, s, err)
		},
		"k": func(L *lua.LState) int {
			k := float32(L.CheckNumber(2))
			if k < 0 || math32.IsNaN(k) || math32.IsInf(k, 0) {
				L.ArgError(2, "blend radius k must be >= 0")
				return 0
			}
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).WithK(k))
		},
		"translate": translate3Fn,
		"move":      translate3Fn,
		"scale": func(L *lua.LState) int {
			s, err := bld.Scale3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)))
			return must3D(L, s, err)
		},
		"rotate": func(L *lua.LState) int {
			s, err := bld.Rotate3D(
				checkLuaSDF3(L, 1),
				float32(L.CheckNumber(2)),
				ms3.Vec{
					X: float32(L.CheckNumber(3)),
					Y: float32(L.CheckNumber(4)),
					Z: float32(L.CheckNumber(5)),
				},
			)
			return must3D(L, s, err)
		},
		"rotate_x": func(L *lua.LState) int {
			s, err := bld.Rotate3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)), ms3.Vec{X: 1})
			return must3D(L, s, err)
		},
		"rotate_y": func(L *lua.LState) int {
			s, err := bld.Rotate3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)), ms3.Vec{Y: 1})
			return must3D(L, s, err)
		},
		"rotate_z": func(L *lua.LState) int {
			s, err := bld.Rotate3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)), ms3.Vec{Z: 1})
			return must3D(L, s, err)
		},
		"mirror":   mirror3Fn,
		"symmetry": mirror3Fn,
		"transform": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			m := checkLuaMat4(L, 2)
			s, err := bld.Transform3D(self, m)
			return must3D(L, s, err)
		},
		"offset": func(L *lua.LState) int {
			s, err := bld.Offset3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)))
			return must3D(L, s, err)
		},
		"shell": func(L *lua.LState) int {
			s, err := bld.Shell3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)))
			return must3D(L, s, err)
		},
		"elongate": func(L *lua.LState) int {
			s, err := bld.Elongate3D(
				checkLuaSDF3(L, 1),
				float32(L.CheckNumber(2)),
				float32(L.CheckNumber(3)),
				float32(L.CheckNumber(4)),
			)
			return must3D(L, s, err)
		},
		"twist": func(L *lua.LState) int {
			s, err := bld.Twist3D(checkLuaSDF3(L, 1), float32(L.CheckNumber(2)))
			return must3D(L, s, err)
		},
		"array": func(L *lua.LState) int {
			s, err := bld.Array3D(
				checkLuaSDF3(L, 1),
				L.CheckInt(2), L.CheckInt(3), L.CheckInt(4),
				float32(L.CheckNumber(5)), float32(L.CheckNumber(6)), float32(L.CheckNumber(7)),
			)
			return must3D(L, s, err)
		},
		"circ_array": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			count := L.CheckInt(2)
			div := L.OptInt(3, count)
			s, err := bld.CircArray3D(self, count, div)
			return must3D(L, s, err)
		},
		"ground": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			z0 := float32(L.OptNumber(2, 0))
			bb := self.Bounds()
			s, err := bld.Translate3D(self, 0, 0, z0-bb.Min.Z)
			return must3D(L, s, err)
		},
		"center_xy": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			c := self.Bounds().Center()
			s, err := bld.Translate3D(self, -c.X, -c.Y, 0)
			return must3D(L, s, err)
		},
		"bounds": func(L *lua.LState) int {
			return pushLuaBox3(L, checkLuaSDF3(L, 1).Bounds())
		},
		"size": func(L *lua.LState) int {
			sz := checkLuaSDF3(L, 1).Bounds().Size()
			L.Push(lua.LNumber(sz.X))
			L.Push(lua.LNumber(sz.Y))
			L.Push(lua.LNumber(sz.Z))
			return 3
		},
		"center": func(L *lua.LState) int {
			c := checkLuaSDF3(L, 1).Bounds().Center()
			L.Push(lua.LNumber(c.X))
			L.Push(lua.LNumber(c.Y))
			L.Push(lua.LNumber(c.Z))
			return 3
		},
	}))

	// --- SDF2 Metatable ---
	mt2 := L.NewTypeMetatable("sdf2")
	translate2Fn := func(L *lua.LState) int {
		s, err := bld.Translate2D(
			checkLuaSDF2(L, 1),
			float32(L.CheckNumber(2)),
			float32(L.CheckNumber(3)),
		)
		return must2D(L, s, err)
	}
	mirror2Fn := func(L *lua.LState) int {
		s, err := bld.Mirror2D(checkLuaSDF2(L, 1), L.OptBool(2, false), L.OptBool(3, false))
		return must2D(L, s, err)
	}
	shell2Fn := func(L *lua.LState) int {
		s, err := bld.Shell2D(checkLuaSDF2(L, 1), float32(L.CheckNumber(2)))
		return must2D(L, s, err)
	}
	L.SetField(mt2, "__index", L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"union": func(L *lua.LState) int {
			self := checkLuaSDF2(L, 1)
			others := make([]SDF2, 0, max(0, L.GetTop()-1))
			for i := 2; i <= L.GetTop(); i++ {
				others = append(others, checkLuaSDF2(L, i))
			}
			s, err := bld.Union2D(self, others...)
			return must2D(L, s, err)
		},
		"diff": func(L *lua.LState) int {
			s, err := bld.Diff2D(checkLuaSDF2(L, 1), checkLuaSDF2(L, 2))
			return must2D(L, s, err)
		},
		"difference": func(L *lua.LState) int {
			s, err := bld.Diff2D(checkLuaSDF2(L, 1), checkLuaSDF2(L, 2))
			return must2D(L, s, err)
		},
		"intersect": func(L *lua.LState) int {
			s, err := bld.Intersect2D(checkLuaSDF2(L, 1), checkLuaSDF2(L, 2))
			return must2D(L, s, err)
		},
		"xor": func(L *lua.LState) int {
			s, err := bld.Xor2D(checkLuaSDF2(L, 1), checkLuaSDF2(L, 2))
			return must2D(L, s, err)
		},
		"translate": translate2Fn,
		"move":      translate2Fn,
		"scale": func(L *lua.LState) int {
			s, err := bld.Scale2D(checkLuaSDF2(L, 1), float32(L.CheckNumber(2)))
			return must2D(L, s, err)
		},
		"rotate": func(L *lua.LState) int {
			s, err := bld.Rotate2D(checkLuaSDF2(L, 1), float32(L.CheckNumber(2)))
			return must2D(L, s, err)
		},
		"mirror":   mirror2Fn,
		"symmetry": mirror2Fn,
		"offset": func(L *lua.LState) int {
			s, err := bld.Offset2D(checkLuaSDF2(L, 1), float32(L.CheckNumber(2)))
			return must2D(L, s, err)
		},
		"shell":   shell2Fn,
		"annulus": shell2Fn,
		"elongate": func(L *lua.LState) int {
			s, err := bld.Elongate2D(checkLuaSDF2(L, 1), float32(L.CheckNumber(2)), float32(L.CheckNumber(3)))
			return must2D(L, s, err)
		},
		"array": func(L *lua.LState) int {
			s, err := bld.Array2D(
				checkLuaSDF2(L, 1),
				L.CheckInt(2), L.CheckInt(3),
				float32(L.CheckNumber(4)), float32(L.CheckNumber(5)),
			)
			return must2D(L, s, err)
		},
		"circ_array": func(L *lua.LState) int {
			self := checkLuaSDF2(L, 1)
			count := L.CheckInt(2)
			div := L.OptInt(3, count)
			s, err := bld.CircArray2D(self, count, div)
			return must2D(L, s, err)
		},
		"extrude": func(L *lua.LState) int {
			s, err := bld.Extrude(checkLuaSDF2(L, 1), float32(L.CheckNumber(2)))
			return must3D(L, s, err)
		},
		"revolve": func(L *lua.LState) int {
			s, err := bld.Revolve(checkLuaSDF2(L, 1), float32(L.OptNumber(2, 0)))
			return must3D(L, s, err)
		},
		"bounds": func(L *lua.LState) int {
			return pushLuaBox2(L, checkLuaSDF2(L, 1).Bounds())
		},
		"size": func(L *lua.LState) int {
			sz := checkLuaSDF2(L, 1).Bounds().Size()
			L.Push(lua.LNumber(sz.X))
			L.Push(lua.LNumber(sz.Y))
			return 2
		},
		"center": func(L *lua.LState) int {
			c := checkLuaSDF2(L, 1).Bounds().Center()
			L.Push(lua.LNumber(c.X))
			L.Push(lua.LNumber(c.Y))
			return 2
		},
	}))

	// --- ms2.PolygonBuilder Sketch Metatable ---
	mtSketch := L.NewTypeMetatable("sdf_sketch")
	L.SetField(mtSketch, "__index", L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"xy": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			sk.poly.AddXY(float32(L.CheckNumber(2)), float32(L.CheckNumber(3)))
			L.Push(L.Get(1))
			return 1
		},
		"rel_xy": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			sk.poly.AddRelativeXY(float32(L.CheckNumber(2)), float32(L.CheckNumber(3)))
			L.Push(L.Get(1))
			return 1
		},
		"polar": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			sk.poly.AddPolarRTheta(float32(L.CheckNumber(2)), float32(L.CheckNumber(3)))
			L.Push(L.Get(1))
			return 1
		},
		"nagon": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			n := L.CheckInt(2)
			r := float32(L.CheckNumber(3))
			smoothR := float32(L.OptNumber(4, 0))
			facets := L.OptInt(5, 5)
			if smoothR > 0 {
				sk.poly.NagonSmoothed(n, r, facets, smoothR)
			} else {
				sk.poly.Nagon(n, r)
			}
			L.Push(L.Get(1))
			return 1
		},
		"smooth": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			cp := sk.poly.Last()
			if cp == nil {
				L.RaiseError("sketch:smooth called before adding a vertex")
				return 0
			}
			cp.Smooth(float32(L.CheckNumber(2)), L.OptInt(3, 5))
			L.Push(L.Get(1))
			return 1
		},
		"arc": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			cp := sk.poly.Last()
			if cp == nil {
				L.RaiseError("sketch:arc called before adding a vertex")
				return 0
			}
			cp.Arc(float32(L.CheckNumber(2)), L.OptInt(3, 8))
			L.Push(L.Get(1))
			return 1
		},
		"chamfer": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			cp := sk.poly.Last()
			if cp == nil {
				L.RaiseError("sketch:chamfer called before adding a vertex")
				return 0
			}
			cp.Chamfer(float32(L.CheckNumber(2)))
			L.Push(L.Get(1))
			return 1
		},
		"drop_last": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			sk.poly.DropLast()
			L.Push(L.Get(1))
			return 1
		},
		"clockwise": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			L.Push(lua.LBool(sk.poly.IsClockwise()))
			return 1
		},
		"vertices": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			vecs, err := sk.poly.AppendVecs(nil)
			if err != nil {
				L.RaiseError("sketch:vertices: %v", err)
				return 0
			}
			tbl := L.NewTable()
			for i, v := range vecs {
				pt := L.NewTable()
				pt.RawSetInt(1, lua.LNumber(v.X))
				pt.RawSetInt(2, lua.LNumber(v.Y))
				tbl.RawSetInt(i+1, pt)
			}
			L.Push(tbl)
			return 1
		},
		"polygon": func(L *lua.LState) int {
			sk := checkLuaSketch(L, 1)
			vecs, err := sk.poly.AppendVecs(nil)
			if err != nil {
				L.RaiseError("sketch:polygon: %v", err)
				return 0
			}
			s, pErr := bld.Polygon(vecs)
			return must2D(L, s, pErr)
		},
	}))

	// --- Module-level Constructors (3D, 2D, Sketch, Text, Threads/Fasteners) ---
	hexPrismFn := func(L *lua.LState) int {
		s, err := bld.HexPrism(float32(L.CheckNumber(1)), float32(L.CheckNumber(2)))
		return must3D(L, s, err)
	}
	triPrismFn := func(L *lua.LState) int {
		s, err := bld.TriPrism(float32(L.CheckNumber(1)), float32(L.CheckNumber(2)))
		return must3D(L, s, err)
	}
	boxFrameFn := func(L *lua.LState) int {
		s, err := bld.BoxFrame(
			float32(L.CheckNumber(1)),
			float32(L.CheckNumber(2)),
			float32(L.CheckNumber(3)),
			float32(L.CheckNumber(4)),
		)
		return must3D(L, s, err)
	}
	triangle2DFn := func(L *lua.LState) int {
		s, err := bld.Triangle2D(float32(L.CheckNumber(1)))
		return must2D(L, s, err)
	}

	mod := L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		// 3D Primitives
		"sphere": func(L *lua.LState) int {
			s, err := bld.Sphere(float32(L.CheckNumber(1)))
			return must3D(L, s, err)
		},
		"box": func(L *lua.LState) int {
			s, err := bld.Box(
				float32(L.CheckNumber(1)),
				float32(L.CheckNumber(2)),
				float32(L.CheckNumber(3)),
				float32(L.OptNumber(4, 0)),
			)
			return must3D(L, s, err)
		},
		"rounded_box": func(L *lua.LState) int {
			s, err := bld.Box(
				float32(L.CheckNumber(1)),
				float32(L.CheckNumber(2)),
				float32(L.CheckNumber(3)),
				float32(L.OptNumber(4, 0)),
			)
			return must3D(L, s, err)
		},
		"cylinder": func(L *lua.LState) int {
			s, err := bld.Cylinder(
				float32(L.CheckNumber(1)),
				float32(L.CheckNumber(2)),
				float32(L.OptNumber(3, 0)),
			)
			return must3D(L, s, err)
		},
		"torus": func(L *lua.LState) int {
			s, err := bld.Torus(float32(L.CheckNumber(1)), float32(L.CheckNumber(2)))
			return must3D(L, s, err)
		},
		"hex_prism": hexPrismFn,
		"hexprism":  hexPrismFn,
		"tri_prism": triPrismFn,
		"triprism":  triPrismFn,
		"box_frame": boxFrameFn,
		"boxframe":  boxFrameFn,
		"bounds_frame": func(L *lua.LState) int {
			var bb ms3.Box
			if ud, ok := L.Get(1).(*lua.LUserData); ok {
				if s3, ok := ud.Value.(SDF3); ok {
					bb = s3.Bounds()
				} else {
					L.ArgError(1, "expected sdf3 or min/max tables")
					return 0
				}
			} else {
				minV := checkLuaVec3Table(L, 1)
				maxV := checkLuaVec3Table(L, 2)
				bb = ms3.Box{Min: minV, Max: maxV}
			}
			s, err := bld.BoundsBoxFrame(bb)
			return must3D(L, s, err)
		},

		// 2D Primitives & Sketcher
		"circle": func(L *lua.LState) int {
			s, err := bld.Circle(float32(L.CheckNumber(1)))
			return must2D(L, s, err)
		},
		"rect": func(L *lua.LState) int {
			s, err := bld.Rect(
				float32(L.CheckNumber(1)),
				float32(L.CheckNumber(2)),
				float32(L.OptNumber(3, 0)),
			)
			return must2D(L, s, err)
		},
		"hexagon": func(L *lua.LState) int {
			s, err := bld.Hexagon(float32(L.CheckNumber(1)))
			return must2D(L, s, err)
		},
		"octagon": func(L *lua.LState) int {
			s, err := bld.Octagon(float32(L.CheckNumber(1)))
			return must2D(L, s, err)
		},
		"triangle2d":  triangle2DFn,
		"eq_triangle": triangle2DFn,
		"diamond2d": func(L *lua.LState) int {
			s, err := bld.Diamond2D(float32(L.CheckNumber(1)), float32(L.CheckNumber(2)))
			return must2D(L, s, err)
		},
		"rounded_x": func(L *lua.LState) int {
			s, err := bld.RoundedX2D(float32(L.CheckNumber(1)), float32(L.CheckNumber(2)))
			return must2D(L, s, err)
		},
		"ellipse": func(L *lua.LState) int {
			s, err := bld.Ellipse(float32(L.CheckNumber(1)), float32(L.CheckNumber(2)))
			return must2D(L, s, err)
		},
		"arc": func(L *lua.LState) int {
			s, err := bld.Arc(
				float32(L.CheckNumber(1)),
				float32(L.CheckNumber(2)),
				float32(L.CheckNumber(3)),
			)
			return must2D(L, s, err)
		},
		"line2d": func(L *lua.LState) int {
			s, err := bld.Line2D(
				float32(L.CheckNumber(1)),
				float32(L.CheckNumber(2)),
				float32(L.CheckNumber(3)),
				float32(L.CheckNumber(4)),
				float32(L.CheckNumber(5)),
			)
			return must2D(L, s, err)
		},
		"lines2d": func(L *lua.LState) int {
			segs := checkLuaLineSegments2D(L, 1)
			width := float32(L.CheckNumber(2))
			s, err := bld.Lines2D(segs, width)
			return must2D(L, s, err)
		},
		"bezier2d": func(L *lua.LState) int {
			a := ms2.Vec{X: float32(L.CheckNumber(1)), Y: float32(L.CheckNumber(2))}
			ctrl := ms2.Vec{X: float32(L.CheckNumber(3)), Y: float32(L.CheckNumber(4))}
			c := ms2.Vec{X: float32(L.CheckNumber(5)), Y: float32(L.CheckNumber(6))}
			thick := float32(L.CheckNumber(7))
			s, err := bld.Bezier2D(a, ctrl, c, thick)
			return must2D(L, s, err)
		},
		"polygon": func(L *lua.LState) int {
			verts := checkLuaVec2Slice(L, 1)
			s, err := bld.Polygon(verts)
			return must2D(L, s, err)
		},
		"sketch": func(L *lua.LState) int {
			ud := L.NewUserData()
			ud.Value = &luaSketch{}
			L.SetMetatable(ud, L.GetTypeMetatable("sdf_sketch"))
			L.Push(ud)
			return 1
		},

		// forge/textsdf (ISO-3098 Technical Lettering)
		"text": func(L *lua.LState) int {
			txt := L.CheckString(1)
			height := float32(10.0)
			center := true
			if L.GetTop() >= 2 {
				switch arg2 := L.Get(2).(type) {
				case lua.LNumber:
					height = float32(arg2)
				case *lua.LTable:
					height = tableFloat32(arg2, "height", 10.0)
					center = tableBool(arg2, "center", true)
				}
			}
			s, err := bld.Text2D(txt, height, center)
			return must2D(L, s, err)
		},

		// forge/threads (Screws, Bolts, Nuts, Heads, Knurling)
		"thread_iso": func(L *lua.LState) int {
			d, pitch, length, ext := parseISOThreadArgs(L)
			s, err := bld.Screw(length, threads.ISO{D: d, P: pitch, Ext: ext})
			return must3D(L, s, err)
		},
		"thread_uts": func(L *lua.LState) int {
			d := float32(L.CheckNumber(1))
			tpi := float32(L.CheckNumber(2))
			length := float32(L.CheckNumber(3))
			ext := L.OptBool(4, true)
			s, err := bld.Screw(length, threads.UTS{D: d, TPI: tpi, Ext: ext})
			return must3D(L, s, err)
		},
		"thread_acme": func(L *lua.LState) int {
			d := float32(L.CheckNumber(1))
			pitch := float32(L.CheckNumber(2))
			length := float32(L.CheckNumber(3))
			s, err := bld.Screw(length, threads.Acme{D: d, P: pitch})
			return must3D(L, s, err)
		},
		"thread_npt": func(L *lua.LState) int {
			nominal := float32(L.CheckNumber(1))
			length := float32(L.CheckNumber(2))
			var npt threads.NPT
			if err := npt.SetFromNominal(nominal); err != nil {
				L.RaiseError("thread_npt(%g): %v", nominal, err)
				return 0
			}
			s, err := bld.Screw(length, npt)
			return must3D(L, s, err)
		},
		"thread_ansi_buttress": func(L *lua.LState) int {
			d := float32(L.CheckNumber(1))
			pitch := float32(L.CheckNumber(2))
			length := float32(L.CheckNumber(3))
			s, err := bld.Screw(length, threads.ANSIButtress{D: d, P: pitch})
			return must3D(L, s, err)
		},
		"thread_plastic_buttress": func(L *lua.LState) int {
			d := float32(L.CheckNumber(1))
			pitch := float32(L.CheckNumber(2))
			length := float32(L.CheckNumber(3))
			s, err := bld.Screw(length, threads.PlasticButtress{D: d, P: pitch})
			return must3D(L, s, err)
		},
		"bolt": func(L *lua.LState) int {
			tbl := L.CheckTable(1)
			th := parseThreaderFromTable(L, tbl, true)
			totalLen := tableFloat32(tbl, "total_length", tableFloat32(tbl, "length", 16.0))
			shankLen := tableFloat32(tbl, "shank_length", totalLen*0.35)
			tol := tableFloat32(tbl, "tolerance", 0)
			style := parseNutStyle(tableString(tbl, "style", "hex"), threads.NutHex)
			s, err := bld.Bolt(threads.BoltParams{
				Thread:      th,
				Style:       style,
				Tolerance:   tol,
				TotalLength: totalLen,
				ShankLength: shankLen,
			})
			return must3D(L, s, err)
		},
		"nut": func(L *lua.LState) int {
			tbl := L.CheckTable(1)
			th := parseThreaderFromTable(L, tbl, false)
			tol := tableFloat32(tbl, "tolerance", 0)
			style := parseNutStyle(tableString(tbl, "style", "hex"), threads.NutHex)
			s, err := bld.Nut(threads.NutParams{
				Thread:    th,
				Style:     style,
				Tolerance: tol,
			})
			return must3D(L, s, err)
		},
		"hex_head": func(L *lua.LState) int {
			r := float32(L.CheckNumber(1))
			h := float32(L.CheckNumber(2))
			roundNeg := L.OptBool(3, false)
			roundPos := L.OptBool(4, true)
			s, err := bld.HexHead(r, h, roundNeg, roundPos)
			return must3D(L, s, err)
		},
		"knurl_head": func(L *lua.LState) int {
			r := float32(L.CheckNumber(1))
			h := float32(L.CheckNumber(2))
			pitch := float32(L.OptNumber(3, lua.LNumber(r*0.25)))
			s, err := bld.KnurledHead(r, h, pitch)
			return must3D(L, s, err)
		},
		"knurl": func(L *lua.LState) int {
			tbl := L.CheckTable(1)
			radius := tableFloat32(tbl, "radius", 8.0)
			length := tableFloat32(tbl, "length", 12.0)
			pitch := tableFloat32(tbl, "pitch", radius*0.25)
			height := tableFloat32(tbl, "height", pitch*0.3)
			thetaDeg := tableFloat32(tbl, "theta_deg", 45.0)
			thetaRad := tableFloat32(tbl, "theta", thetaDeg*math32.Pi/180.0)
			s, err := bld.Knurl(threads.KnurlParams{
				Length: length,
				Radius: radius,
				Pitch:  pitch,
				Height: height,
				Theta:  thetaRad,
			})
			return must3D(L, s, err)
		},

		// Part Registration (sdf.register / sdf.part)
		"register": makeRegisterLuaFn(onRegister),
		"part":     makeRegisterLuaFn(onRegister),
	})
	L.SetGlobal("sdf", mod)
}

func makeRegisterLuaFn(onRegister func(name string, s SDF3, colHex string, col color.NRGBA) error) lua.LGFunction {
	return func(L *lua.LState) int {
		name := L.CheckString(1)
		s := checkLuaSDF3(L, 2)
		rawCol := parseLuaColorArg(L, 3)
		var (
			normHex string
			parsedC color.NRGBA
			err     error
		)
		if rawCol != "" {
			normHex, parsedC, err = ParseDisplayColor(rawCol)
			if err != nil {
				L.ArgError(3, err.Error())
				return 0
			}
		}
		if err := onRegister(name, s, normHex, parsedC); err != nil {
			L.RaiseError("%v", err)
		}
		return 0
	}
}

func pushLuaSDF3(L *lua.LState, s SDF3) int {
	ud := L.NewUserData()
	ud.Value = s
	L.SetMetatable(ud, L.GetTypeMetatable("sdf3"))
	L.Push(ud)
	return 1
}

func checkLuaSDF3(L *lua.LState, idx int) SDF3 {
	ud := L.CheckUserData(idx)
	if s, ok := ud.Value.(SDF3); ok {
		return s
	}
	L.ArgError(idx, "sdf3 expected (did you forget :extrude(h) or :revolve() on a 2D profile?)")
	return SDF3{}
}

func pushLuaSDF2(L *lua.LState, s SDF2) int {
	ud := L.NewUserData()
	ud.Value = s
	L.SetMetatable(ud, L.GetTypeMetatable("sdf2"))
	L.Push(ud)
	return 1
}

func checkLuaSDF2(L *lua.LState, idx int) SDF2 {
	ud := L.CheckUserData(idx)
	if s, ok := ud.Value.(SDF2); ok {
		return s
	}
	L.ArgError(idx, "sdf2 2D profile expected")
	return SDF2{}
}

func checkLuaSketch(L *lua.LState, idx int) *luaSketch {
	ud := L.CheckUserData(idx)
	if sk, ok := ud.Value.(*luaSketch); ok && sk != nil {
		return sk
	}
	L.ArgError(idx, "sdf_sketch expected")
	return &luaSketch{}
}

func pushLuaBox3(L *lua.LState, bb ms3.Box) int {
	sz := bb.Size()
	c := bb.Center()
	tbl := L.NewTable()
	tbl.RawSetString("min", newVec3LuaTable(L, bb.Min))
	tbl.RawSetString("max", newVec3LuaTable(L, bb.Max))
	tbl.RawSetString("size", newVec3LuaTable(L, sz))
	tbl.RawSetString("center", newVec3LuaTable(L, c))
	tbl.RawSetString("diag", lua.LNumber(bb.Diagonal()))
	L.Push(tbl)
	return 1
}

func newVec3LuaTable(L *lua.LState, v ms3.Vec) *lua.LTable {
	t := L.NewTable()
	t.RawSetInt(1, lua.LNumber(v.X))
	t.RawSetInt(2, lua.LNumber(v.Y))
	t.RawSetInt(3, lua.LNumber(v.Z))
	t.RawSetString("x", lua.LNumber(v.X))
	t.RawSetString("y", lua.LNumber(v.Y))
	t.RawSetString("z", lua.LNumber(v.Z))
	return t
}

func pushLuaBox2(L *lua.LState, bb ms2.Box) int {
	sz := bb.Size()
	c := bb.Center()
	tbl := L.NewTable()
	tbl.RawSetString("min", newVec2LuaTable(L, bb.Min))
	tbl.RawSetString("max", newVec2LuaTable(L, bb.Max))
	tbl.RawSetString("size", newVec2LuaTable(L, sz))
	tbl.RawSetString("center", newVec2LuaTable(L, c))
	tbl.RawSetString("diag", lua.LNumber(bb.Diagonal()))
	L.Push(tbl)
	return 1
}

func newVec2LuaTable(L *lua.LState, v ms2.Vec) *lua.LTable {
	t := L.NewTable()
	t.RawSetInt(1, lua.LNumber(v.X))
	t.RawSetInt(2, lua.LNumber(v.Y))
	t.RawSetString("x", lua.LNumber(v.X))
	t.RawSetString("y", lua.LNumber(v.Y))
	return t
}

func checkLuaVec2Slice(L *lua.LState, idx int) []ms2.Vec {
	tbl := L.CheckTable(idx)
	n := tbl.Len()
	out := make([]ms2.Vec, 0, n)
	for i := 1; i <= n; i++ {
		pt, ok := tbl.RawGetInt(i).(*lua.LTable)
		if !ok {
			L.ArgError(idx, fmt.Sprintf("vertex[%d] must be {x, y}", i))
			return nil
		}
		x, okX := luaTableCoord(pt, 1, "x")
		y, okY := luaTableCoord(pt, 2, "y")
		if !okX || !okY {
			L.ArgError(idx, fmt.Sprintf("vertex[%d] missing numeric x/y", i))
			return nil
		}
		out = append(out, ms2.Vec{X: x, Y: y})
	}
	return out
}

func checkLuaLineSegments2D(L *lua.LState, idx int) [][2]ms2.Vec {
	tbl := L.CheckTable(idx)
	n := tbl.Len()
	if n == 0 {
		L.ArgError(idx, "lines2d requires at least 2 segments or 3 polyline points")
		return nil
	}
	first, ok := tbl.RawGetInt(1).(*lua.LTable)
	if !ok {
		L.ArgError(idx, "expected table of points {{x,y},...} or segments {{{x0,y0},{x1,y1}},...}")
		return nil
	}
	// Detect segment pairs {{{x0,y0},{x1,y1}}, ...} vs polyline {{x0,y0},{x1,y1},{x2,y2},...}.
	if _, nested := first.RawGetInt(1).(*lua.LTable); nested {
		segs := make([][2]ms2.Vec, 0, n)
		for i := 1; i <= n; i++ {
			pair, ok := tbl.RawGetInt(i).(*lua.LTable)
			if !ok {
				L.ArgError(idx, fmt.Sprintf("segment[%d] must be {{x0,y0},{x1,y1}}", i))
				return nil
			}
			p0, ok0 := pair.RawGetInt(1).(*lua.LTable)
			p1, ok1 := pair.RawGetInt(2).(*lua.LTable)
			if !ok0 || !ok1 {
				L.ArgError(idx, fmt.Sprintf("segment[%d] must contain 2 point tables", i))
				return nil
			}
			x0, okX0 := luaTableCoord(p0, 1, "x")
			y0, okY0 := luaTableCoord(p0, 2, "y")
			x1, okX1 := luaTableCoord(p1, 1, "x")
			y1, okY1 := luaTableCoord(p1, 2, "y")
			if !okX0 || !okY0 || !okX1 || !okY1 {
				L.ArgError(idx, fmt.Sprintf("segment[%d] has non-numeric coordinates", i))
				return nil
			}
			segs = append(segs, [2]ms2.Vec{{X: x0, Y: y0}, {X: x1, Y: y1}})
		}
		return segs
	}

	pts := checkLuaVec2Slice(L, idx)
	if len(pts) < 3 {
		// Note: gsdf.NewLines2D requires len(segments) >= 2; if 2 points are given,
		// split at the midpoint so a 2-point polyline works seamlessly too.
		if len(pts) == 2 {
			mid := ms2.Scale(0.5, ms2.Add(pts[0], pts[1]))
			return [][2]ms2.Vec{{pts[0], mid}, {mid, pts[1]}}
		}
		L.ArgError(idx, "lines2d polyline requires at least 2 points")
		return nil
	}
	segs := make([][2]ms2.Vec, 0, len(pts)-1)
	for i := 0; i < len(pts)-1; i++ {
		segs = append(segs, [2]ms2.Vec{pts[i], pts[i+1]})
	}
	return segs
}

func checkLuaVec3Table(L *lua.LState, idx int) ms3.Vec {
	tbl := L.CheckTable(idx)
	x, okX := luaTableCoord(tbl, 1, "x")
	y, okY := luaTableCoord(tbl, 2, "y")
	z, okZ := luaTableCoord(tbl, 3, "z")
	if !okX || !okY || !okZ {
		L.ArgError(idx, "expected {x, y, z} numeric table")
		return ms3.Vec{}
	}
	return ms3.Vec{X: x, Y: y, Z: z}
}

func checkLuaMat4(L *lua.LState, idx int) ms3.Mat4 {
	tbl := L.CheckTable(idx)
	if tbl.Len() != 16 {
		L.ArgError(idx, "expected 16-element row-major 4x4 matrix table")
		return ms3.Mat4{}
	}
	var vals [16]float32
	for i := 0; i < 16; i++ {
		n, ok := tbl.RawGetInt(i + 1).(lua.LNumber)
		if !ok {
			L.ArgError(idx, fmt.Sprintf("matrix[%d] must be a number", i+1))
			return ms3.Mat4{}
		}
		vals[i] = float32(n)
	}
	return ms3.NewMat4(vals[:])
}

func luaTableCoord(tbl *lua.LTable, idx int, key string) (float32, bool) {
	if v, ok := tbl.RawGetInt(idx).(lua.LNumber); ok {
		return float32(v), true
	}
	if v, ok := tbl.RawGetString(key).(lua.LNumber); ok {
		return float32(v), true
	}
	return 0, false
}

func parseISOThreadArgs(L *lua.LState) (d, pitch, length float32, ext bool) {
	if tbl, ok := L.Get(1).(*lua.LTable); ok {
		d = tableFloat32(tbl, "d", tableFloat32(tbl, "m", 6.0))
		pitch = tableFloat32(tbl, "pitch", DefaultISOCoarsePitch(d))
		length = tableFloat32(tbl, "length", 12.0)
		ext = tableBool(tbl, "external", true)
		return d, pitch, length, ext
	}
	d = float32(L.CheckNumber(1))
	pitch = float32(L.CheckNumber(2))
	length = float32(L.CheckNumber(3))
	ext = L.OptBool(4, true)
	return d, pitch, length, ext
}

func parseThreaderFromTable(L *lua.LState, tbl *lua.LTable, defaultExt bool) threads.Threader {
	kind := strings.ToLower(tableString(tbl, "kind", "iso"))
	d := tableFloat32(tbl, "d", tableFloat32(tbl, "m", 6.0))
	ext := tableBool(tbl, "external", defaultExt)
	switch kind {
	case "iso", "metric", "":
		pitch := tableFloat32(tbl, "pitch", DefaultISOCoarsePitch(d))
		return threads.ISO{D: d, P: pitch, Ext: ext}
	case "uts", "imperial":
		tpi := tableFloat32(tbl, "tpi", 20.0)
		return threads.UTS{D: d, TPI: tpi, Ext: ext}
	case "acme":
		pitch := tableFloat32(tbl, "pitch", max(float32(1.0), d*0.2))
		return threads.Acme{D: d, P: pitch}
	case "npt":
		var npt threads.NPT
		nom := tableFloat32(tbl, "nominal", d)
		if err := npt.SetFromNominal(nom); err != nil {
			L.RaiseError("npt nominal %g: %v", nom, err)
			return nil
		}
		return npt
	case "ansi_buttress":
		pitch := tableFloat32(tbl, "pitch", DefaultISOCoarsePitch(d))
		return threads.ANSIButtress{D: d, P: pitch}
	case "plastic_buttress":
		pitch := tableFloat32(tbl, "pitch", max(float32(1.5), d*0.15))
		return threads.PlasticButtress{D: d, P: pitch}
	default:
		L.RaiseError("unsupported thread kind %q (expected iso, uts, acme, npt, ansi_buttress, or plastic_buttress)", kind)
		return nil
	}
}

func parseNutStyle(raw string, def threads.NutStyle) threads.NutStyle {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "hex":
		return threads.NutHex
	case "knurl", "knurled":
		return threads.NutKnurl
	case "circular", "round":
		return threads.NutCircular
	default:
		return def
	}
}

func tableFloat32(tbl *lua.LTable, key string, def float32) float32 {
	if v, ok := tbl.RawGetString(key).(lua.LNumber); ok {
		return float32(v)
	}
	return def
}

func tableBool(tbl *lua.LTable, key string, def bool) bool {
	if v, ok := tbl.RawGetString(key).(lua.LBool); ok {
		return bool(v)
	}
	return def
}

func tableString(tbl *lua.LTable, key, def string) string {
	if v, ok := tbl.RawGetString(key).(lua.LString); ok {
		return string(v)
	}
	return def
}

func parseLuaColorArg(L *lua.LState, idx int) string {
	if L.GetTop() < idx {
		return ""
	}
	v := L.Get(idx)
	switch x := v.(type) {
	case *lua.LNilType:
		return ""
	case lua.LString:
		return string(x)
	case *lua.LTable:
		c := x.RawGetString("color")
		if c == lua.LNil {
			return ""
		}
		if s, ok := c.(lua.LString); ok {
			return string(s)
		}
		L.ArgError(idx, "options.color must be a string")
	default:
		L.ArgError(idx, "expected color string or {color=...} table")
	}
	return ""
}

var namedColors = map[string]string{
	"red":     "#ef4444",
	"orange":  "#f97316",
	"amber":   "#f59e0b",
	"yellow":  "#eab308",
	"lime":    "#84cc16",
	"green":   "#22c55e",
	"emerald": "#10b981",
	"teal":    "#14b8a6",
	"cyan":    "#06b6d4",
	"sky":     "#38bdf8",
	"blue":    "#3b82f6",
	"indigo":  "#6366f1",
	"violet":  "#8b5cf6",
	"purple":  "#a855f7",
	"pink":    "#ec4899",
	"rose":    "#f43f5e",
	"white":   "#f8fafc",
	"silver":  "#cbd5e1",
	"gray":    "#94a3b8",
	"grey":    "#94a3b8",
	"slate":   "#64748b",
	"steel":   "#7dd3fc",
	"gold":    "#fbbf24",
	"copper":  "#fb923c",
	"brass":   "#eab308",
}

// ParseDisplayColor normalizes a #RRGGBB, #RGB, or common color name.
func ParseDisplayColor(raw string) (string, color.NRGBA, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", color.NRGBA{}, nil
	}
	if hexNamed, ok := namedColors[s]; ok {
		s = hexNamed
	}
	if !strings.HasPrefix(s, "#") {
		return "", color.NRGBA{}, fmt.Errorf("unsupported color %q (use #RRGGBB or a color name like cyan/amber/steel)", raw)
	}
	hexPart := s[1:]
	if len(hexPart) == 3 {
		hexPart = string([]byte{hexPart[0], hexPart[0], hexPart[1], hexPart[1], hexPart[2], hexPart[2]})
	}
	if len(hexPart) != 6 {
		return "", color.NRGBA{}, fmt.Errorf("invalid hex color %q", raw)
	}
	bytesOut, err := hex.DecodeString(hexPart)
	if err != nil {
		return "", color.NRGBA{}, fmt.Errorf("invalid hex color %q: %w", raw, err)
	}
	return "#" + hexPart, color.NRGBA{R: bytesOut[0], G: bytesOut[1], B: bytesOut[2], A: 255}, nil
}
