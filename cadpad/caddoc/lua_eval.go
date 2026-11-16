// Package caddoc implements sandboxed Lua SDF evaluation, GLSL-to-WGSL shader
// transpilation, CPU octree mesh extraction, orthographic cross-sections,
// 4-view contact sheets, STL export, and LLM tool/prompt helpers for cadpad.
package caddoc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image/color"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/chewxy/math32"
	"github.com/soypat/geometry/ms3"
	"github.com/soypat/gsdf/gleval"
	"github.com/soypat/gsdf/glrender"
	"github.com/soypat/gsdf/gsdfaux/simplesdf"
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

var (
	// DefaultPartColor is cadpad's signature CAD cyan-ice surface tint.
	DefaultPartColor = color.NRGBA{R: 217, G: 242, B: 255, A: 255}
	evalGlobalMu     sync.Mutex // guards simplesdf's package-global error accumulator
)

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
	SDF      simplesdf.SDF3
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
			Specular:  0.42,
			Shininess: 44,
		},
	}
	g.Bounds = nt3d.GeometryBounds(g)
	return g
}

// MeshSDF marches s3 to a triangle mesh via gsdf's octree mesher.
func MeshSDF(s3 simplesdf.SDF3, cubeResolution float32) ([]ms3.Triangle, error) {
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

// EvaluateLua executes script inside cadpad's capability-free Lua sandbox
// (5s timeout, no OS/IO/filesystem access, bounded print capture) and validates
// that at least one finite, error-free SDF3 part was registered via sdf.register.
func EvaluateLua(ctx context.Context, script string) (*Document, error) {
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

	evalGlobalMu.Lock()
	defer evalGlobalMu.Unlock()
	simplesdf.ClearErrors()

	L := lua.NewState(lua.Options{
		SkipOpenLibs:  true,
		CallStackSize: 256,
		RegistrySize:  1024 * 32,
	})
	defer L.Close()
	openSafeLuaLibs(L)

	var (
		console    strings.Builder
		truncated  bool
		order      []string
		byName     = make(map[string]*stagedPart)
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

	installSDFModule(L, func(name string, s simplesdf.SDF3, colHex string, col color.NRGBA) error {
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
		byName[name] = &stagedPart{
			name:     name,
			sdf:      s,
			colorHex: colHex,
			color:    col,
		}
		return nil
	})
	L.SetGlobal("require", L.NewFunction(func(L *lua.LState) int {
		modName := L.CheckString(1)
		if modName != "sdf" {
			L.RaiseError("module %q is not available in the cadpad sandbox (only require(\"sdf\") is allowed)", modName)
			return 0
		}
		L.Push(L.GetGlobal("sdf"))
		return 1
	}))

	execCtx, cancel := context.WithTimeout(ctx, DefaultLuaTimeout)
	defer cancel()
	L.SetContext(execCtx)
	err := L.DoString(script)
	L.RemoveContext()

	consoleOut := console.String()
	if truncated {
		consoleOut += "\n[Lua output truncated]"
	}
	if err != nil {
		if consoleOut != "" {
			return nil, fmt.Errorf("Lua runtime error: %w\nConsole:\n%s", err, strings.TrimSpace(consoleOut))
		}
		return nil, fmt.Errorf("Lua runtime error: %w", err)
	}
	if sdfErr := simplesdf.Err(); sdfErr != nil {
		simplesdf.ClearErrors()
		return nil, fmt.Errorf("SDF construction error (check non-positive radii/dimensions): %w", sdfErr)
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
	sdf      simplesdf.SDF3
	colorHex string
	color    color.NRGBA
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
	for _, forbidden := range []string{
		"collectgarbage", "dofile", "loadfile", "module", "print", "_printregs",
	} {
		L.SetGlobal(forbidden, lua.LNil)
	}
}

func installSDFModule(L *lua.LState, onRegister func(name string, s simplesdf.SDF3, colHex string, col color.NRGBA) error) {
	mt := L.NewTypeMetatable("sdf3")
	L.SetField(mt, "__index", L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"union": func(L *lua.LState) int {
			self := checkLuaSDF3(L, 1)
			others := make([]simplesdf.SDF3, 0, L.GetTop()-1)
			for i := 2; i <= L.GetTop(); i++ {
				others = append(others, checkLuaSDF3(L, i))
			}
			return pushLuaSDF3(L, self.Union(others...))
		},
		"diff": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Diff(checkLuaSDF3(L, 2)))
		},
		"intersect": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Intersect(checkLuaSDF3(L, 2)))
		},
		"xor": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Xor(checkLuaSDF3(L, 2)))
		},
		"k": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).K(float64(L.CheckNumber(2))))
		},
		"translate": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Translate(
				float64(L.CheckNumber(2)),
				float64(L.CheckNumber(3)),
				float64(L.CheckNumber(4)),
			))
		},
		"scale": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Scale(float64(L.CheckNumber(2))))
		},
		"rotate": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Rotate(
				float64(L.CheckNumber(2)),
				float64(L.CheckNumber(3)),
				float64(L.CheckNumber(4)),
				float64(L.CheckNumber(5)),
			))
		},
		"rotate_x": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).RotateX(float64(L.CheckNumber(2))))
		},
		"rotate_y": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).RotateY(float64(L.CheckNumber(2))))
		},
		"rotate_z": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).RotateZ(float64(L.CheckNumber(2))))
		},
		"offset": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Offset(float64(L.CheckNumber(2))))
		},
		"shell": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Shell(float64(L.CheckNumber(2))))
		},
		"elongate": func(L *lua.LState) int {
			return pushLuaSDF3(L, checkLuaSDF3(L, 1).Elongate(
				float64(L.CheckNumber(2)),
				float64(L.CheckNumber(3)),
				float64(L.CheckNumber(4)),
			))
		},
	}))

	mod := L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"sphere": func(L *lua.LState) int {
			return pushLuaSDF3(L, simplesdf.Sphere(float64(L.CheckNumber(1))))
		},
		"box": func(L *lua.LState) int {
			x := float64(L.CheckNumber(1))
			y := float64(L.CheckNumber(2))
			z := float64(L.CheckNumber(3))
			round := 0.0
			if L.GetTop() >= 4 {
				round = float64(L.CheckNumber(4))
			}
			return pushLuaSDF3(L, simplesdf.Box(x, y, z, round))
		},
		"cylinder": func(L *lua.LState) int {
			r := float64(L.CheckNumber(1))
			h := float64(L.CheckNumber(2))
			round := 0.0
			if L.GetTop() >= 3 {
				round = float64(L.CheckNumber(3))
			}
			return pushLuaSDF3(L, simplesdf.Cylinder(r, h, round))
		},
		"torus": func(L *lua.LState) int {
			return pushLuaSDF3(L, simplesdf.Torus(float64(L.CheckNumber(1)), float64(L.CheckNumber(2))))
		},
		"hexprism": func(L *lua.LState) int {
			return pushLuaSDF3(L, simplesdf.HexPrism(float64(L.CheckNumber(1)), float64(L.CheckNumber(2))))
		},
		"triprism": func(L *lua.LState) int {
			return pushLuaSDF3(L, simplesdf.TriPrism(float64(L.CheckNumber(1)), float64(L.CheckNumber(2))))
		},
		"boxframe": func(L *lua.LState) int {
			return pushLuaSDF3(L, simplesdf.BoxFrame(
				float64(L.CheckNumber(1)),
				float64(L.CheckNumber(2)),
				float64(L.CheckNumber(3)),
				float64(L.CheckNumber(4)),
			))
		},
		"register": func(L *lua.LState) int {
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
		},
	})
	L.SetGlobal("sdf", mod)
}

func pushLuaSDF3(L *lua.LState, s simplesdf.SDF3) int {
	ud := L.NewUserData()
	ud.Value = s
	L.SetMetatable(ud, L.GetTypeMetatable("sdf3"))
	L.Push(ud)
	return 1
}

func checkLuaSDF3(L *lua.LState, idx int) simplesdf.SDF3 {
	ud := L.CheckUserData(idx)
	if s, ok := ud.Value.(simplesdf.SDF3); ok {
		return s
	}
	L.ArgError(idx, "sdf3 expected")
	return simplesdf.SDF3{}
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
