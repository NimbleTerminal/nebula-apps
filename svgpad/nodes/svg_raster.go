// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"bytes"
	"context"
	"encoding/json"
	"math"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
	"nimbleterminal.dev/ntsvg"
)

const (
	defaultRasterWidth  = 640
	defaultRasterHeight = 400
	maxRasterDim        = 4096
)

// SVGRasterID identifies the pure-Go oksvg/rasterx CPU rasterizer node.
var SVGRasterID = nodegraph.MustParseTypeID("transform/svg-raster@1")

// SVGRasterDescriptor returns the NodeDescriptor for transform/svg-raster@1.
func SVGRasterDescriptor() nebula.NodeDescriptor {
	frameOutType := nodegraph.MustParseDataType("frame<rgba8>")
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          SVGRasterID,
			Description: "Rasterizes validated SVG XML into an immutable frame<rgba8> buffer via pure-Go oksvg + rasterx.",
			Inlets: []nodegraph.PortDef{
				{Name: "svg", Type: nodegraph.TypeString, Required: true, Description: "SVG XML markup to rasterize (hot)."},
				{Name: "width", Type: nodegraph.TypeNumber, Description: "Target pixel width override 16..4096 (cold)."},
				{Name: "height", Type: nodegraph.TypeNumber, Description: "Target pixel height override 16..4096 (cold)."},
				{Name: "zoom", Type: nodegraph.TypeNumber, Description: "Center zoom multiplier 0.25..16 (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "frame", Type: frameOutType, Description: "Rasterized RGBA8 CPU frame ready for surface/image@1, GPU filters, or agent/vision@1."},
				{Name: "meta", Type: nodegraph.TypeJSON, Description: "Raster dimensions and active zoom telemetry."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "width",
					Type:        nodegraph.ParamInt,
					Default:     defaultRasterWidth,
					Min:         nodegraph.FloatBound(16),
					Max:         nodegraph.FloatBound(maxRasterDim),
					Description: "Default output frame width in pixels.",
				},
				{
					Name:        "height",
					Type:        nodegraph.ParamInt,
					Default:     defaultRasterHeight,
					Min:         nodegraph.FloatBound(16),
					Max:         nodegraph.FloatBound(maxRasterDim),
					Description: "Default output frame height in pixels.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"svg":    true,
			"width":  false,
			"height": false,
			"zoom":   false,
		},
		Factory: newSVGRasterNode,
	}
}

type svgRasterNode struct {
	defaultW int
	defaultH int
}

func newSVGRasterNode(init nebula.NodeInit) (nebula.Node, error) {
	return &svgRasterNode{
		defaultW: int(init.Params.Int("width", defaultRasterWidth)),
		defaultH: int(init.Params.Int("height", defaultRasterHeight)),
	}, nil
}

func (n *svgRasterNode) OnInput(ctx context.Context, inlet string, val nebula.Value, state nebula.InletState, out nebula.Emitter) error {
	if inlet != "svg" {
		return nil
	}
	svgText, ok := val.StringVal()
	if !ok || svgText == "" {
		return nil
	}

	w := n.defaultW
	if wv, ok := state.Get("width"); ok {
		if f, ok := wv.Number(); ok && f >= 16 {
			w = min(int(math.Round(f)), maxRasterDim)
		}
	}
	h := n.defaultH
	if hv, ok := state.Get("height"); ok {
		if f, ok := hv.Number(); ok && f >= 16 {
			h = min(int(math.Round(f)), maxRasterDim)
		}
	}
	zoom := 1.0
	if zv, ok := state.Get("zoom"); ok {
		if f, ok := zv.Number(); ok && f >= 0.25 && f <= 16.0 {
			zoom = f
		}
	}

	nx, ny, nw, nh := 0.0, 0.0, 1.0, 1.0
	if zoom > 1.0 {
		span := 1.0 / zoom
		offset := (1.0 - span) * 0.5
		nx, ny, nw, nh = offset, offset, span, span
	}

	rgba, svgMeta, err := svgdoc.RasterizeRegionRGBA([]byte(svgText), w, h, nx, ny, nw, nh)
	if err != nil {
		return err
	}
	frm, err := nebula.NewRGBAFrame(rgba)
	if err != nil {
		return err
	}
	fv, err := nebula.FrameValue(frm)
	if err != nil {
		return err
	}

	metaBytes, err := marshalNoEscape(struct {
		Width    int            `json:"width"`
		Height   int            `json:"height"`
		Zoom     float64        `json:"zoom"`
		Metadata ntsvg.Metadata `json:"metadata"`
	}{
		Width:    frm.Width(),
		Height:   frm.Height(),
		Zoom:     zoom,
		Metadata: svgMeta,
	})
	if err != nil {
		return err
	}
	mv, err := nebula.JSONValue(metaBytes)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "meta", mv); err != nil {
		return err
	}
	return out.Emit(ctx, "frame", fv)
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

func (n *svgRasterNode) Close() error { return nil }
