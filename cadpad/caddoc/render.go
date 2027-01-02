// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"

	"github.com/chewxy/math32"
	"github.com/soypat/geometry/ms2"
	"github.com/soypat/geometry/ms3"
	"github.com/soypat/gsdf/gleval"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// CameraParams configures orbit/pan/zoom framing around a CAD bounding box.
type CameraParams struct {
	AzimuthDeg   float64
	ElevationDeg float64
	Zoom         float64
	PanX         float64
	PanY         float64
	FOVDeg       float64
}

// DefaultCameraParams returns cadpad's default isometric-perspective corner view.
func DefaultCameraParams() CameraParams {
	return CameraParams{
		AzimuthDeg:   35.0,
		ElevationDeg: 26.0,
		Zoom:         1.0,
		FOVDeg:       45.0,
	}
}

type orbitCam struct {
	eye     ms3.Vec
	forward ms3.Vec
	right   ms3.Vec
	up      ms3.Vec
	fov     float32
	diag    float32
}

// PartsBounds computes the union AABB across parts.
func PartsBounds(parts []*Part) (ms3.Box, bool) {
	if len(parts) == 0 {
		return ms3.Box{}, false
	}
	out := parts[0].Bounds
	for _, p := range parts[1:] {
		out.Min = ms3.MinElem(out.Min, p.Bounds.Min)
		out.Max = ms3.MaxElem(out.Max, p.Bounds.Max)
	}
	return out, true
}

func resolveOrbitCam(bb ms3.Box, cp CameraParams) orbitCam {
	center := bb.Center()
	size := bb.Size()
	diag := math32.Sqrt(size.X*size.X + size.Y*size.Y + size.Z*size.Z)
	if diag <= 0 || math.IsNaN(float64(diag)) || math.IsInf(float64(diag), 0) {
		diag = 1
	}

	az := float32(cp.AzimuthDeg * math.Pi / 180.0)
	el := float32(math.Max(-87.0, math.Min(87.0, cp.ElevationDeg)) * math.Pi / 180.0)

	outDir := ms3.Unit(ms3.Vec{
		X: math32.Cos(el) * math32.Cos(az),
		Y: math32.Cos(el) * math32.Sin(az),
		Z: math32.Sin(el),
	})
	right := ms3.Unit(ms3.Vec{X: -math32.Sin(az), Y: math32.Cos(az), Z: 0})
	up := ms3.Unit(ms3.Cross(outDir, right))

	zoom := float32(cp.Zoom)
	if zoom <= 0 {
		zoom = 1
	}
	fovDeg := cp.FOVDeg
	if fovDeg < 15 || fovDeg > 110 {
		fovDeg = 45.0
	}

	dist := diag * 1.45 * zoom
	pan := ms3.Add(
		ms3.Scale(float32(cp.PanX)*diag*0.1, right),
		ms3.Scale(float32(cp.PanY)*diag*0.1, up),
	)
	lookAt := ms3.Add(center, pan)
	eye := ms3.Add(lookAt, ms3.Scale(dist, outDir))

	fwd := ms3.Unit(ms3.Sub(lookAt, eye))
	r := ms3.Unit(ms3.Cross(fwd, up))
	u := ms3.Cross(r, fwd)

	return orbitCam{
		eye:     eye,
		forward: fwd,
		right:   r,
		up:      u,
		fov:     float32(fovDeg * math.Pi / 180.0),
		diag:    diag,
	}
}

// RenderPartsMeshInto rasterizes parts' cached triangle meshes into dst with
// z-buffering and two-sided CAD lighting (used as deterministic CPU fallback
// when hardware WebGPU is unavailable or an SDF uses non-transpilable ops).
func RenderPartsMeshInto(dst *image.NRGBA, parts []*Part, cp CameraParams) error {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	for y := range h {
		t := float32(y) / float32(max(1, h-1))
		bgR := uint8(27 - 12*t)
		bgG := uint8(34 - 14*t)
		bgB := uint8(50 - 20*t)
		rowOff := y * dst.Stride
		for x := range w {
			off := rowOff + x*4
			dst.Pix[off] = bgR
			dst.Pix[off+1] = bgG
			dst.Pix[off+2] = bgB
			dst.Pix[off+3] = 255
		}
	}
	if len(parts) == 0 {
		return nil
	}

	bb, ok := PartsBounds(parts)
	if !ok {
		return nil
	}
	cam := resolveOrbitCam(bb, cp)
	aspect := float32(w) / float32(h)
	tanHalf := math32.Tan(cam.fov / 2)
	const near = 1e-4

	zbuf := make([]float32, w*h)
	for i := range zbuf {
		zbuf[i] = math32.Inf(1)
	}

	project := func(p ms3.Vec) (sx, sy, vz float32, vis bool) {
		rel := ms3.Sub(p, cam.eye)
		vx := ms3.Dot(rel, cam.right)
		vy := ms3.Dot(rel, cam.up)
		vz = ms3.Dot(rel, cam.forward)
		if vz <= near {
			return 0, 0, vz, false
		}
		ndcX := (vx / vz) / (tanHalf * aspect)
		ndcY := (vy / vz) / tanHalf
		sx = (ndcX + 1) * 0.5 * float32(w)
		sy = (1 - ndcY) * 0.5 * float32(h)
		return sx, sy, vz, true
	}

	keyLight := ms3.Unit(ms3.Vec{X: 0.65, Y: -0.55, Z: 0.85})
	fillLight := ms3.Unit(ms3.Vec{X: -0.75, Y: 0.65, Z: 0.25})

	for _, part := range parts {
		tris, err := part.Triangles()
		if err != nil {
			return err
		}
		tint := part.Color
		if tint.A == 0 {
			tint = DefaultPartColor
		}
		for _, tri := range tris {
			x0, y0, z0, ok0 := project(tri[0])
			x1, y1, z1, ok1 := project(tri[1])
			x2, y2, z2, ok2 := project(tri[2])
			if !ok0 || !ok1 || !ok2 {
				continue
			}

			n := ms3.Cross(ms3.Sub(tri[1], tri[0]), ms3.Sub(tri[2], tri[0]))
			nl := ms3.Norm(n)
			shade := float32(0.65)
			if nl > 1e-12 {
				un := ms3.Scale(1/nl, n)
				kd := math32.Abs(ms3.Dot(un, keyLight))
				fd := math32.Abs(ms3.Dot(un, fillLight))
				shade = min(1.0, 0.24+0.64*kd+0.18*fd)
			}
			cr := uint8(min(255.0, float32(tint.R)*shade+14*shade*shade))
			cg := uint8(min(255.0, float32(tint.G)*shade+18*shade*shade))
			cb := uint8(min(255.0, float32(tint.B)*shade+22*shade*shade))

			minX := max(0, int(math32.Floor(min(x0, min(x1, x2)))))
			maxX := min(w-1, int(math32.Ceil(max(x0, max(x1, x2)))))
			minY := max(0, int(math32.Floor(min(y0, min(y1, y2)))))
			maxY := min(h-1, int(math32.Ceil(max(y0, max(y1, y2)))))

			area := edgeFn(x0, y0, x1, y1, x2, y2)
			if area == 0 {
				continue
			}
			invArea := 1 / area
			for py := minY; py <= maxY; py++ {
				fy := float32(py) + 0.5
				for px := minX; px <= maxX; px++ {
					fx := float32(px) + 0.5
					w0 := edgeFn(x1, y1, x2, y2, fx, fy) * invArea
					w1 := edgeFn(x2, y2, x0, y0, fx, fy) * invArea
					w2 := edgeFn(x0, y0, x1, y1, fx, fy) * invArea
					if (w0 < 0 || w1 < 0 || w2 < 0) && (w0 > 0 || w1 > 0 || w2 > 0) {
						continue
					}
					z := w0*z0 + w1*z1 + w2*z2
					idx := py*w + px
					if z >= zbuf[idx] {
						continue
					}
					zbuf[idx] = z
					off := (b.Min.Y+py-dst.Rect.Min.Y)*dst.Stride + (b.Min.X+px-dst.Rect.Min.X)*4
					dst.Pix[off] = cr
					dst.Pix[off+1] = cg
					dst.Pix[off+2] = cb
					dst.Pix[off+3] = 255
				}
			}
		}
	}
	return nil
}

func edgeFn(ax, ay, bx, by, px, py float32) float32 {
	return (px-ax)*(by-ay) - (py-ay)*(bx-ax)
}

// RenderSlice renders an exact 2D orthographic SDF cross-section ("xy", "xz",
// or "yz") across parts into dst, showing solid interior fill, zero-contour
// boundary, and distance isolines.
func RenderSlice(dst *image.NRGBA, parts []*Part, proj string) error {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	if len(parts) == 0 {
		return fmt.Errorf("caddoc: no parts to slice")
	}

	evals := make([]*gleval.SDF3CPU, 0, len(parts))
	colors := make([]color.NRGBA, 0, len(parts))
	for _, p := range parts {
		cpu, err := gleval.NewCPUSDF3(p.SDF.Shader())
		if err != nil {
			return err
		}
		evals = append(evals, cpu)
		c := p.Color
		if c.A == 0 {
			c = DefaultPartColor
		}
		colors = append(colors, c)
	}

	bb3, _ := PartsBounds(parts)
	center := bb3.Center()
	var bb2 ms2.Box
	switch proj {
	case "xy":
		bb2 = ms2.Box{Min: ms2.Vec{X: bb3.Min.X, Y: bb3.Min.Y}, Max: ms2.Vec{X: bb3.Max.X, Y: bb3.Max.Y}}
	case "xz":
		bb2 = ms2.Box{Min: ms2.Vec{X: bb3.Min.X, Y: bb3.Min.Z}, Max: ms2.Vec{X: bb3.Max.X, Y: bb3.Max.Z}}
	case "yz":
		bb2 = ms2.Box{Min: ms2.Vec{X: bb3.Min.Y, Y: bb3.Min.Z}, Max: ms2.Vec{X: bb3.Max.Y, Y: bb3.Max.Z}}
	default:
		return fmt.Errorf("unsupported slice projection %q", proj)
	}

	spanX := max(float32(1e-3), bb2.Max.X-bb2.Min.X)
	spanY := max(float32(1e-3), bb2.Max.Y-bb2.Min.Y)
	// Fit aspect ratio cleanly with 18% margin around geometry.
	targetAspect := float32(w) / float32(h)
	boxAspect := spanX / spanY
	if boxAspect > targetAspect {
		spanX *= 1.30
		spanY = spanX / targetAspect
	} else {
		spanY *= 1.30
		spanX = spanY * targetAspect
	}
	cx := (bb2.Min.X + bb2.Max.X) * 0.5
	cy := (bb2.Min.Y + bb2.Max.Y) * 0.5
	minU := cx - spanX*0.5
	minV := cy - spanY*0.5
	pixelWorld := spanX / float32(w)

	pts := make([]ms3.Vec, w)
	dists := make([]float32, w)
	bestDist := make([]float32, w)
	bestIdx := make([]int, w)

	for py := range h {
		// Flip Y so +Y / +Z points upward on screen.
		v := minV + (1.0-(float32(py)+0.5)/float32(h))*spanY
		for px := range w {
			u := minU + ((float32(px)+0.5)/float32(w))*spanX
			switch proj {
			case "xy":
				pts[px] = ms3.Vec{X: u, Y: v, Z: center.Z}
			case "xz":
				pts[px] = ms3.Vec{X: u, Y: center.Y, Z: v}
			case "yz":
				pts[px] = ms3.Vec{X: center.X, Y: u, Z: v}
			}
			bestDist[px] = math32.Inf(1)
			bestIdx[px] = 0
		}

		for pi, ev := range evals {
			if err := ev.Evaluate(pts, dists, nil); err != nil {
				return err
			}
			for px, d := range dists {
				if d < bestDist[px] {
					bestDist[px] = d
					bestIdx[px] = pi
				}
			}
		}

		for px := range w {
			d := bestDist[px]
			off := (b.Min.Y+py-dst.Rect.Min.Y)*dst.Stride + (b.Min.X+px-dst.Rect.Min.X)*4
			c := colors[bestIdx[px]]

			// Subtle axis hairlines through world origin (0,0)
			u := minU + ((float32(px)+0.5)/float32(w))*spanX
			onAxis := math32.Abs(u) < pixelWorld*0.75 || math32.Abs(v) < pixelWorld*0.75

			if math32.Abs(d) <= pixelWorld*1.15 {
				// Crisp zero-level CAD boundary contour
				dst.Pix[off] = 248
				dst.Pix[off+1] = 250
				dst.Pix[off+2] = 252
				dst.Pix[off+3] = 255
			} else if d < 0 {
				// Solid interior with subtle depth isolines
				band := 0.80 + 0.14*(0.5+0.5*math32.Cos(d/(pixelWorld*6.0)))
				dst.Pix[off] = uint8(min(255.0, float32(c.R)*band))
				dst.Pix[off+1] = uint8(min(255.0, float32(c.G)*band))
				dst.Pix[off+2] = uint8(min(255.0, float32(c.B)*band))
				dst.Pix[off+3] = 255
			} else {
				// Exterior blueprint distance field
				wave := 0.5 + 0.5*math32.Cos(d/(pixelWorld*9.0))
				fade := math32.Exp(-d / (spanX * 0.35))
				r := float32(16) + 18*wave*fade
				g := float32(23) + 32*wave*fade
				bl := float32(38) + 52*wave*fade
				if onAxis {
					r += 18
					g += 28
					bl += 42
				}
				dst.Pix[off] = uint8(min(255.0, r))
				dst.Pix[off+1] = uint8(min(255.0, g))
				dst.Pix[off+2] = uint8(min(255.0, bl))
				dst.Pix[off+3] = 255
			}
		}
	}
	return nil
}

// RenderContactSheet rasterizes a labeled 2x2 CAD inspection sheet
// (3D ISO + XY TOP + XZ FRONT + YZ SIDE) into an RGBA image for multimodal
// vision critiques and multi-view inspection.
func RenderContactSheet(doc *Document, width, height int) (*image.RGBA, error) {
	if doc == nil || len(doc.Parts) == 0 {
		return nil, fmt.Errorf("caddoc: empty CAD document")
	}
	if width < 64 {
		width = 768
	}
	if height < 64 {
		height = 576
	}
	parts := doc.VisibleParts("*")
	sheet := image.NewNRGBA(image.Rect(0, 0, width, height))

	halfW := width / 2
	halfH := height / 2

	qISO := sheet.SubImage(image.Rect(0, 0, halfW, halfH)).(*image.NRGBA)
	qXY := sheet.SubImage(image.Rect(halfW, 0, width, halfH)).(*image.NRGBA)
	qXZ := sheet.SubImage(image.Rect(0, halfH, halfW, height)).(*image.NRGBA)
	qYZ := sheet.SubImage(image.Rect(halfW, halfH, width, height)).(*image.NRGBA)

	if err := RenderPartsMeshInto(qISO, parts, CameraParams{
		AzimuthDeg:   38,
		ElevationDeg: 28,
		Zoom:         1.0,
		FOVDeg:       45,
	}); err != nil {
		return nil, err
	}
	if err := RenderSlice(qXY, parts, "xy"); err != nil {
		return nil, err
	}
	if err := RenderSlice(qXZ, parts, "xz"); err != nil {
		return nil, err
	}
	if err := RenderSlice(qYZ, parts, "yz"); err != nil {
		return nil, err
	}

	DecorateContactSheet(sheet, doc, len(parts))

	rgba := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(rgba, rgba.Bounds(), sheet, image.Point{}, draw.Src)
	return rgba, nil
}

// DecorateContactSheet draws the 2px quadrant crosshairs and engineering view
// badges onto a 2x2 CAD contact sheet.
func DecorateContactSheet(sheet *image.NRGBA, doc *Document, partCount int) {
	b := sheet.Bounds()
	width, height := b.Dx(), b.Dy()
	halfW := width / 2
	halfH := height / 2

	borderCol := color.NRGBA{R: 56, G: 76, B: 112, A: 255}
	for y := range height {
		for dx := -1; dx <= 0; dx++ {
			x := halfW + dx
			if x >= 0 && x < width {
				sheet.SetNRGBA(x, y, borderCol)
			}
		}
	}
	for x := range width {
		for dy := -1; dy <= 0; dy++ {
			y := halfH + dy
			if y >= 0 && y < height {
				sheet.SetNRGBA(x, y, borderCol)
			}
		}
	}

	var sz [3]float64
	if doc != nil {
		sz = doc.Metadata.BoundsSz
	}
	drawBadgeLabel(sheet, 8, 8, fmt.Sprintf("3D ISO  %.1fx%.1fx%.1f (%d parts)", sz[0], sz[1], sz[2], partCount))
	drawBadgeLabel(sheet, halfW+8, 8, "XY TOP (MIDPLANE)")
	drawBadgeLabel(sheet, 8, halfH+8, "XZ FRONT (MIDPLANE)")
	drawBadgeLabel(sheet, halfW+8, halfH+8, "YZ SIDE (MIDPLANE)")
}

func drawBadgeLabel(dst *image.NRGBA, x, y int, label string) {
	face := basicfont.Face7x13
	textW := len(label) * 7
	padX, padY := 6, 3
	bgRect := image.Rect(x, y, x+textW+padX*2, y+13+padY*2)
	bgRect = bgRect.Intersect(dst.Bounds())
	for py := bgRect.Min.Y; py < bgRect.Max.Y; py++ {
		for px := bgRect.Min.X; px < bgRect.Max.X; px++ {
			dst.SetNRGBA(px, py, color.NRGBA{R: 11, G: 16, B: 28, A: 235})
		}
	}
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(color.NRGBA{R: 186, G: 230, B: 253, A: 255}),
		Face: face,
		Dot:  fixed.P(x+padX, y+padY+11),
	}
	d.DrawString(label)
}

// ExportSTL writes a binary STL mesh of the selected part (or union of all
// parts when partName == "" && len(doc.Parts) > 1) into w.
func ExportSTL(w io.Writer, doc *Document, partName string, divisions int) (int, error) {
	if doc == nil || len(doc.Parts) == 0 {
		return 0, fmt.Errorf("caddoc: nothing to export")
	}
	if divisions < 32 {
		divisions = 192
	}
	if divisions > 1024 {
		divisions = 1024
	}

	target := doc.Parts[len(doc.Parts)-1].SDF
	if partName != "" {
		p := doc.FindPart(partName)
		if p == nil {
			return 0, fmt.Errorf("caddoc: part %q not found", partName)
		}
		target = p.SDF
	} else if len(doc.Parts) > 1 {
		target = doc.Parts[0].SDF
		for _, p := range doc.Parts[1:] {
			var uErr error
			target, uErr = target.Union(p.SDF)
			if uErr != nil {
				return 0, uErr
			}
		}
	}

	cpu, err := gleval.NewCPUSDF3(target.Shader())
	if err != nil {
		return 0, err
	}
	bb := cpu.Bounds()
	sz := bb.Size()
	diag := math32.Sqrt(sz.X*sz.X + sz.Y*sz.Y + sz.Z*sz.Z)
	if diag <= 0 {
		diag = 1
	}
	tris, err := MeshSDF(target, diag/float32(divisions))
	if err != nil {
		return 0, err
	}
	if err := writeBinarySTL(w, tris); err != nil {
		return 0, err
	}
	return len(tris), nil
}

func writeBinarySTL(w io.Writer, tris []ms3.Triangle) error {
	var header [80]byte
	copy(header[:], "cadpad nebula-apps binary STL")
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, uint32(len(tris))); err != nil {
		return err
	}
	var rec [50]byte
	putF32 := func(off int, v float32) {
		binary.LittleEndian.PutUint32(rec[off:off+4], math.Float32bits(v))
	}
	for _, t := range tris {
		n := ms3.Cross(ms3.Sub(t[1], t[0]), ms3.Sub(t[2], t[0]))
		nl := ms3.Norm(n)
		if nl > 1e-12 {
			n = ms3.Scale(1/nl, n)
		}
		putF32(0, n.X)
		putF32(4, n.Y)
		putF32(8, n.Z)
		for k := range 3 {
			base := 12 + k*12
			putF32(base, t[k].X)
			putF32(base+4, t[k].Y)
			putF32(base+8, t[k].Z)
		}
		rec[48] = 0
		rec[49] = 0
		if _, err := w.Write(rec[:]); err != nil {
			return err
		}
	}
	return nil
}

// EncodePNG encodes img as PNG bytes.
func EncodePNG(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("caddoc: nil image")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
