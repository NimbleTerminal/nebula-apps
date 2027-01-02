// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"sync"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/cadpad/caddoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// CADSheetID identifies the 2x2 multi-view CAD contact-sheet rasterizer node.
var CADSheetID = nodegraph.MustParseTypeID("transform/cad-sheet@1")

var frameRGBA8Type = nodegraph.MustParseDataType("frame<rgba8>")

// CADSheetDescriptor returns the NodeDescriptor for transform/cad-sheet@1.
func CADSheetDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          CADSheetID,
			Description: "Rasterizes a labeled 2x2 engineering contact sheet (3D ISO + XY TOP + XZ FRONT + YZ SIDE) from scene<sdf> into frame<rgba8> for multimodal vision critics and inspection.",
			Inlets: []nodegraph.PortDef{
				{Name: "scene", Type: sceneSDFType, Required: true, Description: "Evaluated scene<sdf> assembly from transform/cad-doc@1 (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "frame", Type: frameRGBA8Type, Description: "2x2 labeled CAD contact-sheet raster."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "width",
					Type:        nodegraph.ParamInt,
					Default:     768,
					Min:         nodegraph.FloatBound(128),
					Max:         nodegraph.FloatBound(2048),
					Description: "Contact sheet width in pixels.",
				},
				{
					Name:        "height",
					Type:        nodegraph.ParamInt,
					Default:     576,
					Min:         nodegraph.FloatBound(128),
					Max:         nodegraph.FloatBound(2048),
					Description: "Contact sheet height in pixels.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"scene": true,
		},
		Factory: newCADSheetNode,
	}
}

type cadSheetNode struct {
	host   nebula.HostServices
	width  int
	height int

	mu         sync.Mutex
	cachedHash string
	cachedWGSL string
	cachedErr  error
}

func newCADSheetNode(init nebula.NodeInit) (nebula.Node, error) {
	w := int(init.Params.Int("width", 768))
	h := int(init.Params.Int("height", 576))
	if w < 128 || w > 2048 || h < 128 || h > 2048 {
		return nil, fmt.Errorf("%w: sheet dimensions %dx%d outside 128..2048", nodegraph.ErrInvalidParam, w, h)
	}
	return &cadSheetNode{
		host:   init.Host,
		width:  w,
		height: h,
	}, nil
}

func (n *cadSheetNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	if inlet != "scene" {
		return nil
	}
	scn, ok := val.Scene()
	if !ok || scn == nil {
		return nil
	}
	doc, ok := caddoc.DocumentFromScene(scn)
	if !ok || len(doc.Parts) == 0 {
		return nil
	}
	rgba, err := n.renderSheet(ctx, doc)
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
	return out.Emit(ctx, "frame", fv)
}

func (n *cadSheetNode) renderSheet(ctx context.Context, doc *caddoc.Document) (*image.RGBA, error) {
	if n.host != nil && n.host.GPU() != nil && n.host.GPU().Authorized() == nil {
		if rgba, err := n.renderSheetGPU(ctx, doc); err == nil {
			return rgba, nil
		}
	}
	return caddoc.RenderContactSheet(doc, n.width, n.height)
}

func (n *cadSheetNode) renderSheetGPU(ctx context.Context, doc *caddoc.Document) (*image.RGBA, error) {
	parts := doc.VisibleParts("*")
	if len(parts) == 0 {
		return nil, fmt.Errorf("caddoc: empty parts")
	}
	wgsl, err := n.wgslForDoc(doc.Hash, parts)
	if err != nil {
		return nil, err
	}

	halfW := n.width / 2
	halfH := n.height / 2
	rightW := n.width - halfW
	botH := n.height - halfH
	bb, _ := caddoc.PartsBounds(parts)

	isoCam := caddoc.CameraParams{
		AzimuthDeg:   38,
		ElevationDeg: 28,
		Zoom:         1.0,
		FOVDeg:       45,
	}

	type quadJob struct {
		proj string
		w, h int
		rect image.Rectangle
	}
	quads := [4]quadJob{
		{proj: "perspective", w: halfW, h: halfH, rect: image.Rect(0, 0, halfW, halfH)},
		{proj: "xy", w: rightW, h: halfH, rect: image.Rect(halfW, 0, n.width, halfH)},
		{proj: "xz", w: halfW, h: botH, rect: image.Rect(0, halfH, halfW, n.height)},
		{proj: "yz", w: rightW, h: botH, rect: image.Rect(halfW, halfH, n.width, n.height)},
	}

	sheet := image.NewNRGBA(image.Rect(0, 0, n.width, n.height))
	for _, q := range quads {
		isSlice := q.proj != "perspective"
		quality := caddoc.SettledRaymarchQuality(1.0)
		if isSlice {
			quality = caddoc.InteractiveRaymarchQuality
		}
		uni := caddoc.EncodeRaymarchUniformsForBounds(bb, isoCam, q.proj, !isSlice, q.w, q.h, quality)
		proj := q.proj
		tex, rErr := n.host.GPU().RunShader(ctx, "sheet_quad", nebula.GPUShaderSpec{
			Mode:       nebula.GPUShaderCompute,
			WGSL:       wgsl,
			EntryPoint: "main",
			Width:      q.w,
			Height:     q.h,
			Uniforms:   uni[:],
			SoftwareFallback: func(dst *image.NRGBA, _ [3]*image.NRGBA) error {
				if isSlice {
					return caddoc.RenderSlice(dst, parts, proj)
				}
				return caddoc.RenderPartsMeshInto(dst, parts, isoCam)
			},
		})
		if rErr != nil {
			return nil, rErr
		}
		frm, dErr := n.host.GPU().ReadTexture(ctx, tex)
		if dErr != nil {
			return nil, dErr
		}
		draw.Draw(sheet, q.rect, frm.RGBA(), image.Point{}, draw.Src)
	}

	caddoc.DecorateContactSheet(sheet, doc, len(parts))
	rgba := image.NewRGBA(image.Rect(0, 0, n.width, n.height))
	draw.Draw(rgba, rgba.Bounds(), sheet, image.Point{}, draw.Src)
	return rgba, nil
}

func (n *cadSheetNode) wgslForDoc(hash string, parts []*caddoc.Part) (string, error) {
	n.mu.Lock()
	if n.cachedHash == hash {
		w, err := n.cachedWGSL, n.cachedErr
		n.mu.Unlock()
		return w, err
	}
	n.mu.Unlock()

	wgsl, err := caddoc.BuildRaymarchWGSL(parts)
	n.mu.Lock()
	n.cachedHash = hash
	n.cachedWGSL = wgsl
	n.cachedErr = err
	n.mu.Unlock()
	return wgsl, err
}

func (n *cadSheetNode) Close() error { return nil }
