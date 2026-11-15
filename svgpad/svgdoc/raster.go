// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/png"

	"nimbleterminal.dev/ntsvg"
)

const (
	defaultMaxRenderPixels = 16_000_000 // 16 MP per frame cap
	defaultMaxRenderEdge   = 4096
)

var defaultFactory = ntsvg.DefaultRendererFactoryWithLimits(ntsvg.Limits{
	MaxFileBytes:    MaxSVGBytes,
	MaxElements:     100_000,
	MaxRenderPixels: defaultMaxRenderPixels,
	MaxRenderEdge:   defaultMaxRenderEdge,
})

// RasterizeRGBA parses and rasterizes raw SVG bytes into an aspect-preserving
// *image.RGBA bounded by maxW x maxH (and conservative pixel/edge safety caps),
// returning the extracted ntsvg.Metadata alongside the image.
func RasterizeRGBA(data []byte, maxW, maxH int) (*image.RGBA, ntsvg.Metadata, error) {
	return RasterizeRegionRGBA(data, maxW, maxH, 0, 0, 1, 1)
}

// RasterizeRegionRGBA rasterizes the normalized [0, 1] sub-rectangle (nx, ny,
// nw, nh) of an SVG document at full vector sharpness.
func RasterizeRegionRGBA(data []byte, maxW, maxH int, nx, ny, nw, nh float64) (*image.RGBA, ntsvg.Metadata, error) {
	if len(data) == 0 {
		return nil, ntsvg.Metadata{}, fmt.Errorf("svgdoc: empty SVG data")
	}
	if len(data) > MaxSVGBytes {
		return nil, ntsvg.Metadata{}, fmt.Errorf("svgdoc: SVG data (%d bytes) exceeds %d byte limit", len(data), MaxSVGBytes)
	}
	if maxW <= 0 {
		maxW = 512
	}
	if maxH <= 0 {
		maxH = 512
	}

	renderer, err := defaultFactory("svgpad.svg", data)
	if renderer != nil {
		defer func() { _ = renderer.Close() }()
	}
	if err != nil {
		return nil, ntsvg.Metadata{}, err
	}

	var meta ntsvg.Metadata
	if mp, ok := renderer.(ntsvg.MetadataProvider); ok {
		meta = sanitizeMetadata(mp.Metadata())
	} else {
		vbW, vbH := renderer.ViewBox()
		meta = ntsvg.Metadata{ViewBox: [4]float64{0, 0, vbW, vbH}}
	}

	img, err := renderer.RenderRegion(maxW, maxH, nx, ny, nw, nh)
	if err != nil {
		return nil, meta, err
	}
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba, meta, nil
	}

	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst, meta, nil
}

// EncodePNG encodes img as a PNG byte slice suitable for multimodal LLM vision
// inputs (llm.Image{MediaType: "image/png"}).
func EncodePNG(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("svgdoc: nil image")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("svgdoc: encode png: %w", err)
	}
	return buf.Bytes(), nil
}
