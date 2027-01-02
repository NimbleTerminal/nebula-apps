// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"fmt"
	"image"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/cadpad/caddoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// SDFRaymarchID identifies cadpad's WebGPU sphere-tracing + orthographic slice node.
var SDFRaymarchID = nodegraph.MustParseTypeID("gpu/sdf-raymarch@1")

var textureRGBA8Type = nodegraph.MustParseDataType("texture<rgba8>")

// SDFRaymarchDescriptor returns the NodeDescriptor for gpu/sdf-raymarch@1.
func SDFRaymarchDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          SDFRaymarchID,
			Description: "Renders analytical scene<sdf> geometry on WebGPU via dynamic GLSL->WGSL sphere-tracing shaders (1x1 interactive orbit + 3x3 SSAA settle quality), 2D XY/XZ/YZ SDF cross-sections, or deterministic CPU mesh fallback.",
			Inlets: []nodegraph.PortDef{
				{Name: "scene", Type: sceneSDFType, Required: true, Description: "Evaluated scene<sdf> assembly from transform/cad-doc@1 (hot)."},
				{Name: "camera", Type: nodegraph.TypeJSON, Description: "Interactive Camera3DPose JSON (yaw, pitch, zoom, pan_x, pan_y, projection, object, settled) (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "texture", Type: textureRGBA8Type, Description: "Rendered GPU-resident RGBA8 viewport texture."},
				{Name: "mode", Type: nodegraph.TypeString, Description: "Active render mode badge (\"3D·GPU\", \"3D·GPU·HQ\", \"3D·CPU\", or \"SLICE·XY/XZ/YZ\")."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "width",
					Type:        nodegraph.ParamInt,
					Default:     640,
					Min:         nodegraph.FloatBound(32),
					Max:         nodegraph.FloatBound(2048),
					Description: "Viewport render width in pixels.",
				},
				{
					Name:        "height",
					Type:        nodegraph.ParamInt,
					Default:     420,
					Min:         nodegraph.FloatBound(32),
					Max:         nodegraph.FloatBound(2048),
					Description: "Viewport render height in pixels.",
				},
				{
					Name:        "yaw",
					Type:        nodegraph.ParamNumber,
					Default:     35.0,
					Min:         nodegraph.FloatBound(-360.0),
					Max:         nodegraph.FloatBound(360.0),
					Description: "Default orbit azimuth in degrees.",
				},
				{
					Name:        "pitch",
					Type:        nodegraph.ParamNumber,
					Default:     26.0,
					Min:         nodegraph.FloatBound(-87.0),
					Max:         nodegraph.FloatBound(87.0),
					Description: "Default orbit elevation in degrees.",
				},
				{
					Name:        "zoom",
					Type:        nodegraph.ParamNumber,
					Default:     1.0,
					Min:         nodegraph.FloatBound(0.1),
					Max:         nodegraph.FloatBound(10.0),
					Description: "Default camera distance multiplier (smaller = closer).",
				},
				{
					Name:        "projection",
					Type:        nodegraph.ParamString,
					Default:     "perspective",
					Enum:        []string{"perspective", "xy", "xz", "yz"},
					Description: "Initial projection mode (3D perspective or orthographic midplane slice).",
				},
				{
					Name:        "grid",
					Type:        nodegraph.ParamBool,
					Default:     true,
					Description: "Draw the CAD floor grid and ambient contact shadow in 3D GPU mode.",
				},
			},
			Capabilities: []nodegraph.CapabilityRule{
				{
					Kind:        "gpu",
					Description: "Dynamic WGSL SDF sphere-tracing compute shader execution.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"scene":  true,
			"camera": true,
		},
		FrameBound: true,
		Factory:    newSDFRaymarchNode,
	}
}

type sdfRaymarchNode struct {
	host        nebula.HostServices
	width       int
	height      int
	defaultCam  caddoc.CameraParams
	defaultProj string
	showGrid    bool

	mu          sync.Mutex
	cachedKey   string
	cachedWGSL  string
	cachedTrans error
}

func newSDFRaymarchNode(init nebula.NodeInit) (nebula.Node, error) {
	if err := init.Host.GPU().Authorized(); err != nil {
		return nil, err
	}
	w := int(init.Params.Int("width", 640))
	h := int(init.Params.Int("height", 420))
	if w < 32 || w > 2048 || h < 32 || h > 2048 {
		return nil, fmt.Errorf("%w: dimensions %dx%d outside 32..2048", nodegraph.ErrInvalidParam, w, h)
	}
	proj := strings.ToLower(init.Params.String("projection", "perspective"))
	switch proj {
	case "perspective", "xy", "xz", "yz":
	default:
		return nil, fmt.Errorf("%w: unsupported projection %q", nodegraph.ErrInvalidParam, proj)
	}
	return &sdfRaymarchNode{
		host:   init.Host,
		width:  w,
		height: h,
		defaultCam: caddoc.CameraParams{
			AzimuthDeg:   init.Params.Float("yaw", 35.0),
			ElevationDeg: init.Params.Float("pitch", 26.0),
			Zoom:         init.Params.Float("zoom", 1.0),
			FOVDeg:       45.0,
		},
		defaultProj: proj,
		showGrid:    init.Params.Bool("grid", true),
	}, nil
}

func (n *sdfRaymarchNode) OnFrame(
	ctx context.Context,
	_ nebula.FrameTick,
	state nebula.InletState,
	out nebula.Emitter,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sv, ok := state.Get("scene")
	if !ok {
		return nil
	}
	scn, ok := sv.Scene()
	if !ok || scn == nil {
		return nil
	}
	doc, ok := caddoc.DocumentFromScene(scn)
	if !ok || len(doc.Parts) == 0 {
		return nil
	}

	cp := n.defaultCam
	proj := n.defaultProj
	selectedObj := ""
	settled := true // initial scene arrival renders crisp 3x3 SSAA immediately

	if cv, ok := state.Get("camera"); ok {
		if raw, ok := cv.Bytes(); ok && len(raw) > 0 {
			pose, err := nebula.ParseCamera3DPose(raw)
			if err != nil {
				return err
			}
			if pose.Reset == nil || !*pose.Reset {
				if pose.Yaw != nil {
					cp.AzimuthDeg = *pose.Yaw
				}
				if pose.Pitch != nil {
					cp.ElevationDeg = *pose.Pitch
				}
				if pose.Zoom != nil {
					cp.Zoom = *pose.Zoom
				}
				if pose.PanX != nil {
					cp.PanX = *pose.PanX
				}
				if pose.PanY != nil {
					cp.PanY = *pose.PanY
				}
				if pose.FOV != nil {
					cp.FOVDeg = *pose.FOV
				}
				if pose.Projection != "" {
					switch pose.Projection {
					case "xy", "xz", "yz":
						proj = pose.Projection
					default:
						proj = "perspective"
					}
				}
				selectedObj = pose.Object
				if pose.Settled != nil {
					settled = *pose.Settled
				}
			}
		}
	}

	parts := doc.VisibleParts(selectedObj)
	if len(parts) == 0 {
		return nil
	}

	isSlice := proj == "xy" || proj == "xz" || proj == "yz"
	wgsl, transErr := n.wgslForParts(doc.Hash, selectedObj, parts)
	if transErr == nil {
		bb, _ := caddoc.PartsBounds(parts)
		quality := caddoc.InteractiveRaymarchQuality
		if settled && !isSlice {
			quality = caddoc.SettledRaymarchQuality(float32(cp.Zoom))
		}
		uni := caddoc.EncodeRaymarchUniformsForBounds(bb, cp, proj, n.showGrid, n.width, n.height, quality)
		usedSoftFallback := false

		tex, err := n.host.GPU().RunShader(ctx, "texture", nebula.GPUShaderSpec{
			Mode:       nebula.GPUShaderCompute,
			WGSL:       wgsl,
			EntryPoint: "main",
			Width:      n.width,
			Height:     n.height,
			Uniforms:   uni[:],
			SoftwareFallback: func(dst *image.NRGBA, _ [3]*image.NRGBA) error {
				usedSoftFallback = true
				if isSlice {
					return caddoc.RenderSlice(dst, parts, proj)
				}
				return caddoc.RenderPartsMeshInto(dst, parts, cp)
			},
		})
		if err == nil {
			var badge string
			switch {
			case isSlice:
				badge = "SLICE·" + strings.ToUpper(proj)
			case usedSoftFallback:
				badge = "3D·CPU"
			case settled:
				badge = "3D·GPU·HQ"
			default:
				badge = "3D·GPU"
			}
			_ = emitStringBestEffort(ctx, out, "mode", badge)
			tv, tErr := nebula.TextureValue(tex)
			if tErr != nil {
				return tErr
			}
			return out.Emit(ctx, "texture", tv)
		}
	}

	// Non-transpilable SDF fallback: CPU rasterization uploaded via GPUHost.UploadFrame.
	img := image.NewNRGBA(image.Rect(0, 0, n.width, n.height))
	badge := "3D·CPU"
	if isSlice {
		badge = "SLICE·" + strings.ToUpper(proj)
		if err := caddoc.RenderSlice(img, parts, proj); err != nil {
			return err
		}
	} else {
		if err := caddoc.RenderPartsMeshInto(img, parts, cp); err != nil {
			return err
		}
	}
	tex, err := uploadNRGBAToGPUHost(ctx, n.host, img)
	if err != nil {
		return err
	}
	_ = emitStringBestEffort(ctx, out, "mode", badge)
	tv, err := nebula.TextureValue(tex)
	if err != nil {
		return err
	}
	return out.Emit(ctx, "texture", tv)
}

func (n *sdfRaymarchNode) wgslForParts(docHash, selectedObj string, parts []*caddoc.Part) (string, error) {
	key := docHash + "|" + selectedObj
	n.mu.Lock()
	if n.cachedKey == key {
		w, err := n.cachedWGSL, n.cachedTrans
		n.mu.Unlock()
		return w, err
	}
	n.mu.Unlock()

	wgsl, err := caddoc.BuildRaymarchWGSL(parts)
	n.mu.Lock()
	n.cachedKey = key
	n.cachedWGSL = wgsl
	n.cachedTrans = err
	n.mu.Unlock()
	return wgsl, err
}

func uploadNRGBAToGPUHost(ctx context.Context, host nebula.HostServices, src *image.NRGBA) (nebula.TextureHandle, error) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	copy(rgba.Pix, src.Pix)
	frm, err := nebula.NewRGBAFrame(rgba)
	if err != nil {
		return nebula.TextureHandle{}, err
	}
	return host.GPU().UploadFrame(ctx, "texture", frm)
}

func (n *sdfRaymarchNode) Close() error { return nil }
