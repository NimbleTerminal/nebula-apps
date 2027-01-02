// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// DefaultSheetTimes are the four timestamps (in seconds) sampled into a 2x2
// temporal motion contact sheet so multimodal critics can verify animation.
var DefaultSheetTimes = [4]float32{0.0, 0.6, 1.4, 2.6}

// ComposeTemporalSheet stitches four rendered frames (corresponding to times)
// into a labeled 2x2 RGBA contact sheet and computes the mean inter-frame RGB
// motion percentage (0..100).
func ComposeTemporalSheet(width, height int, times [4]float32, quads [4]*image.RGBA) (*image.RGBA, float64) {
	if width < 64 {
		width = 768
	}
	if height < 64 {
		height = 512
	}
	halfW := width / 2
	halfH := height / 2

	sheet := image.NewNRGBA(image.Rect(0, 0, width, height))
	rects := [4]image.Rectangle{
		image.Rect(0, 0, halfW, halfH),
		image.Rect(halfW, 0, width, halfH),
		image.Rect(0, halfH, halfW, height),
		image.Rect(halfW, halfH, width, height),
	}
	for i, r := range rects {
		if quads[i] != nil {
			draw.Draw(sheet, r, quads[i], quads[i].Bounds().Min, draw.Src)
		}
	}

	motionPct := MeasureTemporalMotionPercent(quads)

	borderCol := color.NRGBA{R: 71, G: 85, B: 105, A: 255}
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

	drawSheetBadge(sheet, 8, 8, fmt.Sprintf("T = %.2fs  (MOTION %.1f%%)", times[0], motionPct))
	drawSheetBadge(sheet, halfW+8, 8, fmt.Sprintf("T = %.2fs", times[1]))
	drawSheetBadge(sheet, 8, halfH+8, fmt.Sprintf("T = %.2fs", times[2]))
	drawSheetBadge(sheet, halfW+8, halfH+8, fmt.Sprintf("T = %.2fs", times[3]))

	out := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(out, out.Bounds(), sheet, image.Point{}, draw.Src)
	return out, motionPct
}

// MeasureTemporalMotionPercent computes the average normalized RGB difference
// (0..100%) across consecutive quadrants so static/frozen shaders are flagged.
func MeasureTemporalMotionPercent(quads [4]*image.RGBA) float64 {
	var totalDiff float64
	var samples int64
	for k := 0; k < 3; k++ {
		a, b := quads[k], quads[k+1]
		if a == nil || b == nil {
			continue
		}
		ab, bb := a.Bounds(), b.Bounds()
		w := min(ab.Dx(), bb.Dx())
		h := min(ab.Dy(), bb.Dy())
		for y := 0; y < h; y += 2 {
			offA := (ab.Min.Y+y-a.Rect.Min.Y)*a.Stride + (ab.Min.X-a.Rect.Min.X)*4
			offB := (bb.Min.Y+y-b.Rect.Min.Y)*b.Stride + (bb.Min.X-b.Rect.Min.X)*4
			for x := 0; x < w; x += 2 {
				pa := offA + x*4
				pb := offB + x*4
				dr := math.Abs(float64(a.Pix[pa]) - float64(b.Pix[pb]))
				dg := math.Abs(float64(a.Pix[pa+1]) - float64(b.Pix[pb+1]))
				db := math.Abs(float64(a.Pix[pa+2]) - float64(b.Pix[pb+2]))
				totalDiff += (dr + dg + db) / (3.0 * 255.0)
				samples++
			}
		}
	}
	if samples == 0 {
		return 0
	}
	return (totalDiff / float64(samples)) * 100.0
}

func drawSheetBadge(dst *image.NRGBA, x, y int, label string) {
	face := basicfont.Face7x13
	textW := len(label) * 7
	padX, padY := 6, 3
	bgRect := image.Rect(x, y, x+textW+padX*2, y+13+padY*2).Intersect(dst.Bounds())
	for py := bgRect.Min.Y; py < bgRect.Max.Y; py++ {
		for px := bgRect.Min.X; px < bgRect.Max.X; px++ {
			dst.SetNRGBA(px, py, color.NRGBA{R: 15, G: 23, B: 42, A: 232})
		}
	}
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(color.NRGBA{R: 233, G: 213, B: 255, A: 255}),
		Face: face,
		Dot:  fixed.P(x+padX, y+padY+11),
	}
	d.DrawString(label)
}

// EncodePNG encodes img as PNG bytes.
func EncodePNG(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("tripdoc: nil image")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
