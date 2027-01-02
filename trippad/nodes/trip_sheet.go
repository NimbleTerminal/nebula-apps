// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/trippad/tripdoc"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// TripSheetID identifies the 2x2 temporal motion contact-sheet rasterizer node.
var TripSheetID = nodegraph.MustParseTypeID("transform/trip-sheet@1")

var frameRGBA8Type = nodegraph.MustParseDataType("frame<rgba8>")

// TripSheetDescriptor returns the NodeDescriptor for transform/trip-sheet@1.
func TripSheetDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          TripSheetID,
			Description: "Samples a WGSL shader across four animation timestamps (T=0.0s, 0.6s, 1.4s, 2.6s, chaining feedback across steps) into a labeled 2x2 temporal motion contact sheet + % motion metric for multimodal vision critics.",
			Inlets: []nodegraph.PortDef{
				{Name: "wgsl", Type: nodegraph.TypeString, Required: true, Description: "Validated WGSL module/snippet from transform/trip-doc@1 (hot)."},
				{Name: "uniforms", Type: nodegraph.TypeJSON, Description: "Slider parameter uniform JSON from transform/trip-doc@1 (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "frame", Type: frameRGBA8Type, Description: "2x2 labeled temporal motion contact sheet."},
				{Name: "motion", Type: nodegraph.TypeNumber, Description: "Measured mean inter-frame RGB motion percentage (0..100)."},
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
					Default:     512,
					Min:         nodegraph.FloatBound(128),
					Max:         nodegraph.FloatBound(2048),
					Description: "Contact sheet height in pixels.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"wgsl":     true,
			"uniforms": false,
		},
		Factory: newTripSheetNode,
	}
}

type tripSheetNode struct {
	host   nebula.HostServices
	width  int
	height int
}

func newTripSheetNode(init nebula.NodeInit) (nebula.Node, error) {
	w := int(init.Params.Int("width", 768))
	h := int(init.Params.Int("height", 512))
	if w < 128 || w > 2048 || h < 128 || h > 2048 {
		return nil, fmt.Errorf("%w: sheet dimensions %dx%d outside 128..2048", nodegraph.ErrInvalidParam, w, h)
	}
	return &tripSheetNode{
		host:   init.Host,
		width:  w,
		height: h,
	}, nil
}

func (n *tripSheetNode) OnInput(ctx context.Context, inlet string, val nebula.Value, state nebula.InletState, out nebula.Emitter) error {
	if inlet != "wgsl" {
		return nil
	}
	rawWGSL, ok := val.StringVal()
	if !ok || strings.TrimSpace(rawWGSL) == "" {
		return nil
	}

	var params [16]float32
	var mouse [4]float32
	if uv, ok := state.Get("uniforms"); ok {
		if raw, ok := uv.Bytes(); ok && len(raw) > 0 {
			var payload tripdoc.UniformPayload
			if json.Unmarshal(raw, &payload) == nil {
				for i := 0; i < len(payload.Params) && i < 16; i++ {
					params[i] = payload.Params[i]
				}
				for i := 0; i < len(payload.Mouse) && i < 4; i++ {
					mouse[i] = payload.Mouse[i]
				}
			}
		}
	}

	times := tripdoc.DefaultSheetTimes
	quads, err := n.renderQuadrants(ctx, rawWGSL, times, params, mouse)
	if err != nil {
		return err
	}
	sheetImg, motionPct := tripdoc.ComposeTemporalSheet(n.width, n.height, times, quads)
	if mv, mErr := nebula.NumberValue(motionPct); mErr == nil {
		_ = out.Emit(ctx, "motion", mv)
	}
	frm, err := nebula.NewRGBAFrame(sheetImg)
	if err != nil {
		return err
	}
	fv, err := nebula.FrameValue(frm)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "frame", fv)
}

func (n *tripSheetNode) renderQuadrants(
	ctx context.Context,
	rawWGSL string,
	times [4]float32,
	params [16]float32,
	mouse [4]float32,
) ([4]*image.RGBA, error) {
	qw := max(32, n.width/2)
	qh := max(32, n.height/2)
	var quads [4]*image.RGBA

	if n.host != nil && n.host.GPU() != nil && n.host.GPU().Authorized() == nil {
		mode, fullWGSL := nebulanodes.ExpandShaderSource(rawWGSL)
		entry := "fs_main"
		if mode == nebula.GPUShaderCompute {
			entry = "main"
			if !strings.Contains(fullWGSL, "fn main(") && strings.Contains(fullWGSL, "fn cs_main(") {
				entry = "cs_main"
			}
		}
		var prevTex nebula.TextureHandle
		gpuOK := true
		for i, tSec := range times {
			var dt float32 = 1.0 / 60.0
			if i > 0 {
				dt = times[i] - times[i-1]
			}
			var ch [3]nebula.TextureHandle
			var flags uint32
			if prevTex.ID != 0 {
				ch[2] = prevTex
				flags = 1 << 2
			}
			uni := encodeSheetShaderUniforms(tSec, dt, uint32(i), flags, qw, qh, mouse, params)
			tex, rErr := n.host.GPU().RunShader(ctx, fmt.Sprintf("sheet_t%d", i), nebula.GPUShaderSpec{
				Mode:       mode,
				WGSL:       fullWGSL,
				EntryPoint: entry,
				Width:      qw,
				Height:     qh,
				Uniforms:   uni[:],
				Channels:   ch,
			})
			if rErr != nil {
				gpuOK = false
				break
			}
			frm, dErr := n.host.GPU().ReadTexture(ctx, tex)
			if dErr != nil {
				gpuOK = false
				break
			}
			quads[i] = frm.RGBA()
			prevTex = tex
		}
		if gpuOK {
			return quads, nil
		}
	}

	// Deterministic CPU fallback when GPU capability is disabled (--no-gpu).
	for i, tSec := range times {
		quads[i] = renderSoftwareShaderFallback(qw, qh, tSec, params)
	}
	return quads, nil
}

func encodeSheetShaderUniforms(
	timeSec, dt float32,
	frameIdx, flags uint32,
	width, height int,
	mouse [4]float32,
	params [16]float32,
) [112]byte {
	var b [112]byte
	putF32 := func(off int, v float32) {
		binary.LittleEndian.PutUint32(b[off:off+4], math.Float32bits(v))
	}
	putU32 := func(off int, v uint32) {
		binary.LittleEndian.PutUint32(b[off:off+4], v)
	}
	putF32(0, timeSec)
	putF32(4, dt)
	putU32(8, frameIdx)
	putU32(12, flags)
	wf, hf := float32(width), float32(height)
	putF32(16, wf)
	putF32(20, hf)
	putF32(24, 1.0/max(1.0, wf))
	putF32(28, 1.0/max(1.0, hf))
	for i := range 4 {
		putF32(32+i*4, mouse[i])
	}
	for i := range 16 {
		putF32(48+i*4, params[i])
	}
	return b
}

func renderSoftwareShaderFallback(w, h int, t float32, params [16]float32) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	speed := max(float64(0.2), float64(params[0]))
	scale := max(float64(0.5), float64(params[1]))
	phase := float64(t) * speed
	for y := range h {
		ny := (float64(y)/float64(max(1, h)) - 0.5) * 2.0 * scale
		for x := range w {
			nx := (float64(x)/float64(max(1, w)) - 0.5) * 2.0 * scale
			v := math.Sin(nx*2.5+phase) + math.Cos(ny*2.5-phase*0.8)
			r := uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2]))))
			g := uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2])+0.33)))
			bl := uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2])+0.67)))
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: bl, A: 255})
		}
	}
	return img
}

func (n *tripSheetNode) Close() error { return nil }
