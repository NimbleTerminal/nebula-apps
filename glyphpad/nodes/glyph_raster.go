// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"strings"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/glyphpad/glyphdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// GlyphRasterID identifies the ANSI/Unicode glyph-to-RGBA8 rasterizer node.
var GlyphRasterID = nodegraph.MustParseTypeID("transform/glyph-raster@1")

// GlyphRasterDescriptor returns the NodeDescriptor for transform/glyph-raster@1.
func GlyphRasterDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          GlyphRasterID,
			Description: "Rasterizes truecolor ANSI glyph grids into crisp JetBrains Mono + vector box/Braille RGBA8 frames (with optional X/Y coordinate rulers for multimodal vision critics).",
			Inlets: []nodegraph.PortDef{
				{Name: "tty", Type: nodegraph.TypeString, Required: true, Description: "Truecolor ANSI glyph grid from transform/glyph-doc@1 or transform/glyph-fx@1 (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "frame", Type: frameRGBA8Type, Description: "Rendered RGBA8 bitmap frame."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "width",
					Type:        nodegraph.ParamInt,
					Default:     glyphdoc.DefaultWidth,
					Min:         nodegraph.FloatBound(16),
					Max:         nodegraph.FloatBound(float64(glyphdoc.MaxWidth)),
					Description: "Minimum cell grid width.",
				},
				{
					Name:        "height",
					Type:        nodegraph.ParamInt,
					Default:     glyphdoc.DefaultHeight,
					Min:         nodegraph.FloatBound(6),
					Max:         nodegraph.FloatBound(float64(glyphdoc.MaxHeight)),
					Description: "Minimum cell grid height.",
				},
				{
					Name:        "rulers",
					Type:        nodegraph.ParamBool,
					Default:     false,
					Description: "Render X/Y cell coordinate rulers around the grid so vision models can cite exact column/row coordinates.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"tty": true,
		},
		Factory: func(init nebula.NodeInit) (nebula.Node, error) {
			return &glyphRasterNode{
				width:  int(init.Params.Int("width", int64(glyphdoc.DefaultWidth))),
				height: int(init.Params.Int("height", int64(glyphdoc.DefaultHeight))),
				rulers: init.Params.Bool("rulers", false),
			}, nil
		},
	}
}

type glyphRasterNode struct {
	width  int
	height int
	rulers bool
}

func (n *glyphRasterNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	if inlet != "tty" {
		return nil
	}
	s, ok := val.StringVal()
	if !ok || strings.TrimSpace(s) == "" {
		return nil
	}
	rgba := glyphdoc.RenderANSIToRGBA(s, n.width, n.height, glyphdoc.RasterOptions{
		ShowRulers: n.rulers,
	})
	frm, err := nebula.NewRGBAFrame(rgba)
	if err != nil {
		return err
	}
	fv, err := nebula.FrameValue(frm)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "frame", fv)
}

func (n *glyphRasterNode) Close() error { return nil }
