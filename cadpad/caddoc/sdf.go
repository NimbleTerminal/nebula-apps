// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"fmt"
	"math"
	"strings"

	"github.com/chewxy/math32"
	"github.com/soypat/geometry/ms2"
	"github.com/soypat/geometry/ms3"
	"github.com/soypat/gsdf"
	"github.com/soypat/gsdf/forge/textsdf"
	"github.com/soypat/gsdf/forge/threads"
	"github.com/soypat/gsdf/gpusdf/glbuild"
)

// SDF3 is an immutable 3D signed-distance-function value backed directly by
// gsdf's glbuild.Shader3D AST (with optional pending smooth-blend radius k).
type SDF3 struct {
	s glbuild.Shader3D
	k float32
}

// NewSDF3 wraps a raw glbuild.Shader3D in an immutable SDF3 value.
func NewSDF3(s glbuild.Shader3D) SDF3 {
	return SDF3{s: s}
}

// Shader returns the underlying glbuild.Shader3D AST node.
func (s SDF3) Shader() glbuild.Shader3D { return s.s }

// PendingK returns the pending smooth-blend radius for the next boolean op.
func (s SDF3) PendingK() float32 { return s.k }

// WithK returns a copy of s carrying smooth-blend radius k for the next 3D boolean op.
func (s SDF3) WithK(k float32) SDF3 {
	s.k = k
	return s
}

// Bounds returns the 3D axis-aligned bounding box of s.
func (s SDF3) Bounds() ms3.Box {
	if s.s == nil {
		return ms3.Box{}
	}
	return s.s.Bounds()
}

// Union joins s with others using a fresh non-panicking gsdf.Builder (convenience
// helper for Go callers such as ExportSTL).
func (s SDF3) Union(others ...SDF3) (SDF3, error) {
	b := NewSDFBuilder()
	return b.Union3D(s, others...)
}

// SDF2 is an immutable 2D signed-distance-function profile backed directly by
// gsdf's glbuild.Shader2D AST (ready for Extrude / Revolve into 3D).
type SDF2 struct {
	s glbuild.Shader2D
}

// NewSDF2 wraps a raw glbuild.Shader2D in an immutable SDF2 value.
func NewSDF2(s glbuild.Shader2D) SDF2 {
	return SDF2{s: s}
}

// Shader returns the underlying glbuild.Shader2D AST node.
func (s SDF2) Shader() glbuild.Shader2D { return s.s }

// Bounds returns the 2D axis-aligned bounding box of s.
func (s SDF2) Bounds() ms2.Box {
	if s.s == nil {
		return ms2.Box{}
	}
	return s.s.Bounds()
}

// SDFBuilder owns an isolated, non-panicking gsdf.Builder (plus lazy ISO-3098
// engineering font) for a single Lua VM evaluation—eliminating package-global
// state so multiple Nebula CAD nodes evaluate concurrently.
type SDFBuilder struct {
	bld     gsdf.Builder
	isoFont *textsdf.Font
}

// NewSDFBuilder constructs an isolated SDFBuilder configured to inline shader
// vertex slices (FlagNoShaderBuffers) and accumulate errors without panicking
// (FlagNoDimensionPanic).
func NewSDFBuilder() *SDFBuilder {
	var b SDFBuilder
	_ = b.bld.SetFlags(gsdf.FlagNoDimensionPanic | gsdf.FlagNoShaderBuffers)
	return &b
}

// Raw returns the underlying *gsdf.Builder.
func (b *SDFBuilder) Raw() *gsdf.Builder { return &b.bld }

func (b *SDFBuilder) run3D(op string, keepK float32, fn func() glbuild.Shader3D) (out SDF3, err error) {
	b.bld.ClearErrors()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: %v", op, r)
			out = SDF3{}
		}
	}()
	sh := fn()
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("%s: %w", op, bErr)
	}
	if sh == nil {
		return SDF3{}, fmt.Errorf("%s produced nil 3D shader", op)
	}
	return SDF3{s: sh, k: keepK}, nil
}

func (b *SDFBuilder) run2D(op string, fn func() glbuild.Shader2D) (out SDF2, err error) {
	b.bld.ClearErrors()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: %v", op, r)
			out = SDF2{}
		}
	}()
	sh := fn()
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF2{}, fmt.Errorf("%s: %w", op, bErr)
	}
	if sh == nil {
		return SDF2{}, fmt.Errorf("%s produced nil 2D shader", op)
	}
	return SDF2{s: sh}, nil
}

// --- 3D Primitives ---

func (b *SDFBuilder) Sphere(r float32) (SDF3, error) {
	if !(r > 0) || math32.IsInf(r, 0) {
		return SDF3{}, fmt.Errorf("sphere: zero or negative sphere radius (%g)", r)
	}
	return b.run3D("sphere", 0, func() glbuild.Shader3D { return b.bld.NewSphere(r) })
}

func (b *SDFBuilder) Box(x, y, z, round float32) (SDF3, error) {
	return b.run3D("box", 0, func() glbuild.Shader3D { return b.bld.NewBox(x, y, z, round) })
}

func (b *SDFBuilder) BoxFrame(x, y, z, thick float32) (SDF3, error) {
	return b.run3D("box_frame", 0, func() glbuild.Shader3D { return b.bld.NewBoxFrame(x, y, z, thick) })
}

func (b *SDFBuilder) BoundsBoxFrame(bb ms3.Box) (SDF3, error) {
	return b.run3D("bounds_frame", 0, func() glbuild.Shader3D { return b.bld.NewBoundsBoxFrame(bb) })
}

func (b *SDFBuilder) Cylinder(r, h, round float32) (SDF3, error) {
	return b.run3D("cylinder", 0, func() glbuild.Shader3D { return b.bld.NewCylinder(r, h, round) })
}

func (b *SDFBuilder) Torus(major, minor float32) (SDF3, error) {
	return b.run3D("torus", 0, func() glbuild.Shader3D { return b.bld.NewTorus(major, minor) })
}

func (b *SDFBuilder) HexPrism(faceToFace, h float32) (SDF3, error) {
	return b.run3D("hex_prism", 0, func() glbuild.Shader3D { return b.bld.NewHexagonalPrism(faceToFace, h) })
}

func (b *SDFBuilder) TriPrism(triHeight, extrudeLen float32) (SDF3, error) {
	return b.run3D("tri_prism", 0, func() glbuild.Shader3D { return b.bld.NewTriangularPrism(triHeight, extrudeLen) })
}

// --- 3D Operations ---

func (b *SDFBuilder) Union3D(first SDF3, others ...SDF3) (SDF3, error) {
	if first.s == nil {
		return SDF3{}, fmt.Errorf("union: nil receiver SDF3")
	}
	if len(others) == 0 {
		return SDF3{s: first.s}, nil
	}
	hasK := first.k > 0
	for _, o := range others {
		if o.s == nil {
			return SDF3{}, fmt.Errorf("union: nil argument SDF3")
		}
		if o.k > 0 {
			hasK = true
		}
	}
	if hasK {
		return b.run3D("smooth_union", 0, func() glbuild.Shader3D {
			cur := first.s
			for _, o := range others {
				k := max(first.k, o.k)
				if k > 0 {
					cur = b.bld.SmoothUnion(k, cur, o.s)
				} else {
					cur = b.bld.Union(cur, o.s)
				}
			}
			return cur
		})
	}
	shaders := make([]glbuild.Shader3D, 1+len(others))
	shaders[0] = first.s
	for i, o := range others {
		shaders[i+1] = o.s
	}
	return b.run3D("union", 0, func() glbuild.Shader3D { return b.bld.Union(shaders...) })
}

func (b *SDFBuilder) SmoothUnion3D(k float32, first SDF3, others ...SDF3) (SDF3, error) {
	if !(k > 0) {
		return b.Union3D(first, others...)
	}
	return b.Union3D(first.WithK(k), others...)
}

func (b *SDFBuilder) Diff3D(a, sub SDF3) (SDF3, error) {
	if a.s == nil || sub.s == nil {
		return SDF3{}, fmt.Errorf("diff: nil SDF3")
	}
	k := max(a.k, sub.k)
	if k > 0 {
		return b.run3D("smooth_diff", 0, func() glbuild.Shader3D { return b.bld.SmoothDifference(k, a.s, sub.s) })
	}
	return b.run3D("diff", 0, func() glbuild.Shader3D { return b.bld.Difference(a.s, sub.s) })
}

func (b *SDFBuilder) SmoothDiff3D(k float32, a, sub SDF3) (SDF3, error) {
	if !(k > 0) {
		return b.Diff3D(a, sub)
	}
	return b.Diff3D(a.WithK(k), sub)
}

func (b *SDFBuilder) Intersect3D(a, other SDF3) (SDF3, error) {
	if a.s == nil || other.s == nil {
		return SDF3{}, fmt.Errorf("intersect: nil SDF3")
	}
	k := max(a.k, other.k)
	if k > 0 {
		return b.run3D("smooth_intersect", 0, func() glbuild.Shader3D { return b.bld.SmoothIntersect(k, a.s, other.s) })
	}
	return b.run3D("intersect", 0, func() glbuild.Shader3D { return b.bld.Intersection(a.s, other.s) })
}

func (b *SDFBuilder) SmoothIntersect3D(k float32, a, other SDF3) (SDF3, error) {
	if !(k > 0) {
		return b.Intersect3D(a, other)
	}
	return b.Intersect3D(a.WithK(k), other)
}

func (b *SDFBuilder) Xor3D(a, other SDF3) (SDF3, error) {
	if a.s == nil || other.s == nil {
		return SDF3{}, fmt.Errorf("xor: nil SDF3")
	}
	return b.run3D("xor", 0, func() glbuild.Shader3D { return b.bld.Xor(a.s, other.s) })
}

func (b *SDFBuilder) Translate3D(s SDF3, dx, dy, dz float32) (SDF3, error) {
	if dx == 0 && dy == 0 && dz == 0 {
		return s, nil
	}
	return b.run3D("translate", s.k, func() glbuild.Shader3D { return b.bld.Translate(s.s, dx, dy, dz) })
}

func (b *SDFBuilder) Scale3D(s SDF3, factor float32) (SDF3, error) {
	return b.run3D("scale", s.k, func() glbuild.Shader3D { return b.bld.Scale(s.s, factor) })
}

func (b *SDFBuilder) Rotate3D(s SDF3, radians float32, axis ms3.Vec) (SDF3, error) {
	if radians == 0 {
		return s, nil
	}
	return b.run3D("rotate", s.k, func() glbuild.Shader3D { return b.bld.Rotate(s.s, radians, axis) })
}

func (b *SDFBuilder) Mirror3D(s SDF3, mx, my, mz bool) (SDF3, error) {
	if !mx && !my && !mz {
		return s, nil
	}
	return b.run3D("mirror", s.k, func() glbuild.Shader3D { return b.bld.Symmetry(s.s, mx, my, mz) })
}

func (b *SDFBuilder) Transform3D(s SDF3, m ms3.Mat4) (SDF3, error) {
	return b.run3D("transform", s.k, func() glbuild.Shader3D { return b.bld.Transform(s.s, m) })
}

func (b *SDFBuilder) Offset3D(s SDF3, delta float32) (SDF3, error) {
	return b.run3D("offset", s.k, func() glbuild.Shader3D { return b.bld.Offset(s.s, delta) })
}

func (b *SDFBuilder) Shell3D(s SDF3, thick float32) (SDF3, error) {
	return b.run3D("shell", s.k, func() glbuild.Shader3D { return b.bld.Shell(s.s, thick) })
}

func (b *SDFBuilder) Elongate3D(s SDF3, ex, ey, ez float32) (SDF3, error) {
	return b.run3D("elongate", s.k, func() glbuild.Shader3D { return b.bld.Elongate(s.s, ex, ey, ez) })
}

func (b *SDFBuilder) Twist3D(s SDF3, k float32) (SDF3, error) {
	return b.run3D("twist", s.k, func() glbuild.Shader3D { return b.bld.Twist(s.s, k) })
}

func (b *SDFBuilder) Array3D(s SDF3, nx, ny, nz int, sx, sy, sz float32) (SDF3, error) {
	if s.s == nil {
		return SDF3{}, fmt.Errorf("array: nil SDF3")
	}
	bsz := s.Bounds().Size()
	if nx == 1 && sx == 0 {
		sx = max(float32(1.0), bsz.X*2)
	}
	if ny == 1 && sy == 0 {
		sy = max(float32(1.0), bsz.Y*2)
	}
	if nz == 1 && sz == 0 {
		sz = max(float32(1.0), bsz.Z*2)
	}
	return b.run3D("array", s.k, func() glbuild.Shader3D { return b.bld.Array(s.s, sx, sy, sz, nx, ny, nz) })
}

func (b *SDFBuilder) CircArray3D(s SDF3, count, circleDiv int) (SDF3, error) {
	return b.run3D("circ_array", s.k, func() glbuild.Shader3D { return b.bld.CircularArray(s.s, count, circleDiv) })
}

// --- 2D Primitives & Operations ---

func (b *SDFBuilder) Circle(r float32) (SDF2, error) {
	return b.run2D("circle", func() glbuild.Shader2D { return b.bld.NewCircle(r) })
}

func (b *SDFBuilder) Rect(x, y, round float32) (SDF2, error) {
	return b.run2D("rect", func() glbuild.Shader2D { return b.bld.NewRectangle(x, y, round) })
}

func (b *SDFBuilder) Hexagon(side float32) (SDF2, error) {
	return b.run2D("hexagon", func() glbuild.Shader2D { return b.bld.NewHexagon(side) })
}

func (b *SDFBuilder) Octagon(constrain float32) (SDF2, error) {
	return b.run2D("octagon", func() glbuild.Shader2D { return b.bld.NewOctagon(constrain) })
}

func (b *SDFBuilder) Triangle2D(height float32) (SDF2, error) {
	return b.run2D("triangle2d", func() glbuild.Shader2D { return b.bld.NewEquilateralTriangle(height) })
}

func (b *SDFBuilder) Diamond2D(w, h float32) (SDF2, error) {
	return b.run2D("diamond2d", func() glbuild.Shader2D { return b.bld.NewDiamond2D(w, h) })
}

func (b *SDFBuilder) RoundedX2D(w, thick float32) (SDF2, error) {
	return b.run2D("rounded_x", func() glbuild.Shader2D { return b.bld.NewRoundedX(w, thick) })
}

func (b *SDFBuilder) Ellipse(a, bSemi float32) (SDF2, error) {
	return b.run2D("ellipse", func() glbuild.Shader2D { return b.bld.NewEllipse(a, bSemi) })
}

func (b *SDFBuilder) Arc(radius, angleRad, thick float32) (SDF2, error) {
	return b.run2D("arc", func() glbuild.Shader2D { return b.bld.NewArc(radius, angleRad, thick) })
}

func (b *SDFBuilder) Line2D(x0, y0, x1, y1, width float32) (SDF2, error) {
	return b.run2D("line2d", func() glbuild.Shader2D { return b.bld.NewLine2D(x0, y0, x1, y1, width) })
}

func (b *SDFBuilder) Lines2D(segments [][2]ms2.Vec, width float32) (SDF2, error) {
	return b.run2D("lines2d", func() glbuild.Shader2D { return b.bld.NewLines2D(segments, width) })
}

func (b *SDFBuilder) Bezier2D(a, ctrl, c ms2.Vec, thick float32) (SDF2, error) {
	return b.run2D("bezier2d", func() glbuild.Shader2D { return b.bld.NewQuadraticBezier2D(a, ctrl, c, thick) })
}

func (b *SDFBuilder) Polygon(verts []ms2.Vec) (SDF2, error) {
	if len(verts) < 3 {
		return SDF2{}, fmt.Errorf("polygon requires at least 3 vertices (got %d)", len(verts))
	}
	return b.run2D("polygon", func() glbuild.Shader2D { return b.bld.NewPolygon(verts) })
}

func (b *SDFBuilder) Union2D(first SDF2, others ...SDF2) (SDF2, error) {
	if first.s == nil {
		return SDF2{}, fmt.Errorf("union2d: nil receiver")
	}
	if len(others) == 0 {
		return first, nil
	}
	shaders := make([]glbuild.Shader2D, 1+len(others))
	shaders[0] = first.s
	for i, o := range others {
		if o.s == nil {
			return SDF2{}, fmt.Errorf("union2d: nil argument")
		}
		shaders[i+1] = o.s
	}
	return b.run2D("union2d", func() glbuild.Shader2D { return b.bld.Union2D(shaders...) })
}

func (b *SDFBuilder) Diff2D(a, sub SDF2) (SDF2, error) {
	return b.run2D("diff2d", func() glbuild.Shader2D { return b.bld.Difference2D(a.s, sub.s) })
}

func (b *SDFBuilder) Intersect2D(a, other SDF2) (SDF2, error) {
	return b.run2D("intersect2d", func() glbuild.Shader2D { return b.bld.Intersection2D(a.s, other.s) })
}

func (b *SDFBuilder) Xor2D(a, other SDF2) (SDF2, error) {
	return b.run2D("xor2d", func() glbuild.Shader2D { return b.bld.Xor2D(a.s, other.s) })
}

func (b *SDFBuilder) Translate2D(s SDF2, dx, dy float32) (SDF2, error) {
	if dx == 0 && dy == 0 {
		return s, nil
	}
	return b.run2D("translate2d", func() glbuild.Shader2D { return b.bld.Translate2D(s.s, dx, dy) })
}

func (b *SDFBuilder) Scale2D(s SDF2, factor float32) (SDF2, error) {
	return b.run2D("scale2d", func() glbuild.Shader2D { return b.bld.Scale2D(s.s, factor) })
}

func (b *SDFBuilder) Rotate2D(s SDF2, radians float32) (SDF2, error) {
	if radians == 0 {
		return s, nil
	}
	return b.run2D("rotate2d", func() glbuild.Shader2D { return b.bld.Rotate2D(s.s, radians) })
}

func (b *SDFBuilder) Mirror2D(s SDF2, mx, my bool) (SDF2, error) {
	if !mx && !my {
		return s, nil
	}
	return b.run2D("mirror2d", func() glbuild.Shader2D { return b.bld.Symmetry2D(s.s, mx, my) })
}

func (b *SDFBuilder) Offset2D(s SDF2, delta float32) (SDF2, error) {
	return b.run2D("offset2d", func() glbuild.Shader2D { return b.bld.Offset2D(s.s, delta) })
}

func (b *SDFBuilder) Shell2D(s SDF2, halfThick float32) (SDF2, error) {
	return b.run2D("shell2d", func() glbuild.Shader2D { return b.bld.Annulus(s.s, halfThick) })
}

func (b *SDFBuilder) Elongate2D(s SDF2, ex, ey float32) (SDF2, error) {
	return b.run2D("elongate2d", func() glbuild.Shader2D { return b.bld.Elongate2D(s.s, ex, ey) })
}

func (b *SDFBuilder) Array2D(s SDF2, nx, ny int, sx, sy float32) (SDF2, error) {
	if s.s == nil {
		return SDF2{}, fmt.Errorf("array2d: nil SDF2")
	}
	bsz := s.Bounds().Size()
	if nx == 1 && sx == 0 {
		sx = max(float32(1.0), bsz.X*2)
	}
	if ny == 1 && sy == 0 {
		sy = max(float32(1.0), bsz.Y*2)
	}
	return b.run2D("array2d", func() glbuild.Shader2D { return b.bld.Array2D(s.s, sx, sy, nx, ny) })
}

func (b *SDFBuilder) CircArray2D(s SDF2, count, circleDiv int) (SDF2, error) {
	return b.run2D("circ_array2d", func() glbuild.Shader2D { return b.bld.CircularArray2D(s.s, count, circleDiv) })
}

func (b *SDFBuilder) Extrude(s SDF2, h float32) (SDF3, error) {
	return b.run3D("extrude", 0, func() glbuild.Shader3D { return b.bld.Extrude(s.s, h) })
}

func (b *SDFBuilder) Revolve(s SDF2, offset float32) (SDF3, error) {
	return b.run3D("revolve", 0, func() glbuild.Shader3D { return b.bld.Revolve(s.s, offset) })
}

// --- forge/textsdf (ISO-3098 Technical Lettering) ---

// Text2D generates a 2D SDF string using gsdf's embedded ISO-3098 engineering
// font, scaled to targetHeight (> 0) and centered at the origin when center=true.
func (b *SDFBuilder) Text2D(text string, targetHeight float32, center bool) (SDF2, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return SDF2{}, fmt.Errorf("text: string must contain at least one visible character")
	}
	if len(text) > 64 {
		return SDF2{}, fmt.Errorf("text: string length %d exceeds max 64 characters", len(text))
	}
	if !(targetHeight > 0) || math32.IsInf(targetHeight, 0) {
		return SDF2{}, fmt.Errorf("text: height must be positive (got %g)", targetHeight)
	}
	if b.isoFont == nil {
		var f textsdf.Font
		if err := f.LoadTTFBytes(textsdf.ISO3098TTF()); err != nil {
			return SDF2{}, fmt.Errorf("load ISO-3098 font: %w", err)
		}
		if err := f.Configure(textsdf.FontConfig{
			Builder:                &b.bld,
			RelativeGlyphTolerance: 0.05,
		}); err != nil {
			return SDF2{}, fmt.Errorf("configure ISO-3098 font: %w", err)
		}
		b.isoFont = &f
	}

	b.bld.ClearErrors()
	raw, err := b.isoFont.TextLine(text)
	if err != nil {
		b.bld.ClearErrors()
		return SDF2{}, fmt.Errorf("text %q: %w", text, err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF2{}, fmt.Errorf("text %q: %w", text, bErr)
	}

	bb := raw.Bounds()
	rawH := bb.Size().Y
	if rawH <= 1e-6 {
		rawH = 1.0
	}
	out := SDF2{s: raw}
	if center {
		c := bb.Center()
		out, err = b.Translate2D(out, -c.X, -c.Y)
		if err != nil {
			return SDF2{}, err
		}
	}
	scale := targetHeight / rawH
	if math32.Abs(scale-1.0) > 1e-4 {
		out, err = b.Scale2D(out, scale)
		if err != nil {
			return SDF2{}, err
		}
	}
	return out, nil
}

// --- forge/threads (ISO / UTS / Acme / NPT / Buttress Screws, Bolts, Nuts, Knurls) ---

var isoCoarsePitchMM = []struct {
	d     float32
	pitch float32
}{
	{1.6, 0.35},
	{2.0, 0.40},
	{2.5, 0.45},
	{3.0, 0.50},
	{4.0, 0.70},
	{5.0, 0.80},
	{6.0, 1.00},
	{8.0, 1.25},
	{10.0, 1.50},
	{12.0, 1.75},
	{14.0, 2.00},
	{16.0, 2.00},
	{20.0, 2.50},
	{24.0, 3.00},
}

// DefaultISOCoarsePitch returns the standard ISO coarse pitch [mm] for nominal diameter d [mm].
func DefaultISOCoarsePitch(d float32) float32 {
	for _, row := range isoCoarsePitchMM {
		if math.Abs(float64(row.d-d)) < 0.05 {
			return row.pitch
		}
	}
	// Reasonable fallback heuristic for custom diameters
	return max(float32(0.35), math32.Round(d*1.5)/10.0)
}

func (b *SDFBuilder) Screw(length float32, t threads.Threader) (SDF3, error) {
	b.bld.ClearErrors()
	sh, err := threads.Screw(&b.bld, length, t)
	if err != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("screw: %w", err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("screw: %w", bErr)
	}
	return SDF3{s: sh}, nil
}

func (b *SDFBuilder) Bolt(params threads.BoltParams) (SDF3, error) {
	b.bld.ClearErrors()
	sh, err := threads.Bolt(&b.bld, params)
	if err != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("bolt: %w", err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("bolt: %w", bErr)
	}
	return SDF3{s: sh}, nil
}

func (b *SDFBuilder) Nut(params threads.NutParams) (SDF3, error) {
	b.bld.ClearErrors()
	sh, err := threads.Nut(&b.bld, params)
	if err != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("nut: %w", err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("nut: %w", bErr)
	}
	return SDF3{s: sh}, nil
}

func (b *SDFBuilder) HexHead(radius, height float32, roundNeg, roundPos bool) (SDF3, error) {
	b.bld.ClearErrors()
	sh, err := threads.HexHead(&b.bld, radius, height, roundNeg, roundPos)
	if err != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("hex_head: %w", err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("hex_head: %w", bErr)
	}
	return SDF3{s: sh}, nil
}

func (b *SDFBuilder) KnurledHead(radius, height, pitch float32) (SDF3, error) {
	b.bld.ClearErrors()
	sh, err := threads.KnurledHead(&b.bld, radius, height, pitch)
	if err != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("knurl_head: %w", err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("knurl_head: %w", bErr)
	}
	return SDF3{s: sh}, nil
}

func (b *SDFBuilder) Knurl(params threads.KnurlParams) (SDF3, error) {
	b.bld.ClearErrors()
	sh, err := threads.Knurl(&b.bld, params)
	if err != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("knurl: %w", err)
	}
	if bErr := b.bld.Err(); bErr != nil {
		b.bld.ClearErrors()
		return SDF3{}, fmt.Errorf("knurl: %w", bErr)
	}
	return SDF3{s: sh}, nil
}
