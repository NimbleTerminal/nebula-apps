// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/glyphpad/glyphdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// GlyphFXID identifies the live terminal cell shader / tuiffects post-FX node.
var GlyphFXID = nodegraph.MustParseTypeID("transform/glyph-fx@1")

var frameRGBA8Type = nodegraph.MustParseDataType("frame<rgba8>")

// GlyphFXControl is accepted on transform/glyph-fx@1.controls to switch FX modes live.
type GlyphFXControl struct {
	Mode   string `json:"mode,omitempty"`
	Replay bool   `json:"replay,omitempty"`
}

// GlyphFXDescriptor returns the NodeDescriptor for transform/glyph-fx@1.
func GlyphFXDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          GlyphFXID,
			Description: "Applies live terminal cell post-FX shaders (tuiffects decrypt/scattered/waves/pour preserving original pen colors, neon-pulse, matrix-rain, crt-amber, glitch) and emits both ANSI tty and RGBA8 frame.",
			Inlets: []nodegraph.PortDef{
				{Name: "tty", Type: nodegraph.TypeString, Required: true, Description: "Source truecolor ANSI cell grid from transform/glyph-doc@1 (hot)."},
				{Name: "trigger", Type: nodegraph.TypeEvent, Description: "Animation clock tick advancing entrance and continuous cell shaders (hot)."},
				{Name: "controls", Type: nodegraph.TypeJSON, Description: "Live FX mode switch or entrance replay command (hot)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "tty", Type: nodegraph.TypeString, Description: "Post-FX truecolor ANSI terminal frame."},
				{Name: "frame", Type: frameRGBA8Type, Description: "Post-FX JetBrains Mono RGBA8 bitmap frame."},
				{Name: "mode", Type: nodegraph.TypeString, Description: "Active FX mode badge."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "mode",
					Type:        nodegraph.ParamString,
					Default:     "neon-pulse",
					Enum:        append([]string(nil), glyphdoc.FXModes...),
					Description: "Cell shader preset: none, decrypt, scattered, waves, pour, neon-pulse, matrix-rain, crt-amber, or glitch.",
				},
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
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"tty":      true,
			"trigger":  true,
			"controls": true,
		},
		Factory: newGlyphFXNode,
	}
}

type glyphFXNode struct {
	width     int
	height    int
	startTime time.Time

	mu     sync.Mutex
	mode   string
	base   *glyphdoc.CellGrid
	anim   *glyphdoc.TuiffectsAnimator
	serial uint64
}

func newGlyphFXNode(init nebula.NodeInit) (nebula.Node, error) {
	mode := strings.ToLower(strings.TrimSpace(init.Params.String("mode", "neon-pulse")))
	if !slices.Contains(glyphdoc.FXModes, mode) {
		return nil, fmt.Errorf("%w: unsupported glyph-fx mode %q", nodegraph.ErrInvalidParam, mode)
	}
	return &glyphFXNode{
		width:     int(init.Params.Int("width", int64(glyphdoc.DefaultWidth))),
		height:    int(init.Params.Int("height", int64(glyphdoc.DefaultHeight))),
		startTime: time.Now(),
		mode:      mode,
	}, nil
}

func (n *glyphFXNode) OnInput(ctx context.Context, inlet string, val nebula.Value, _ nebula.InletState, out nebula.Emitter) error {
	switch inlet {
	case "tty":
		s, ok := val.StringVal()
		if !ok || strings.TrimSpace(s) == "" {
			return nil
		}
		parsed := glyphdoc.ParseANSIToGrid(s, n.width, n.height)
		n.mu.Lock()
		n.base = parsed
		n.serial++
		n.anim = glyphdoc.NewTuiffectsAnimator(parsed, n.mode, n.serial)
		n.mu.Unlock()
		return n.emitCurrentFrame(ctx, out)

	case "controls":
		raw, ok := val.Bytes()
		if !ok || len(raw) == 0 {
			return nil
		}
		var cmd GlyphFXControl
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return fmt.Errorf("%w: invalid glyph-fx controls JSON: %v", nebula.ErrInvalidValue, err)
		}
		n.mu.Lock()
		if cmd.Mode != "" && slices.Contains(glyphdoc.FXModes, cmd.Mode) {
			n.mode = cmd.Mode
		}
		if (cmd.Mode != "" || cmd.Replay) && n.base != nil {
			n.serial++
			n.anim = glyphdoc.NewTuiffectsAnimator(n.base, n.mode, n.serial)
		}
		hasBase := n.base != nil
		n.mu.Unlock()
		if !hasBase {
			return nil
		}
		return n.emitCurrentFrame(ctx, out)

	case "trigger":
		n.mu.Lock()
		hasBase := n.base != nil
		n.mu.Unlock()
		if !hasBase {
			return nil
		}
		return n.emitCurrentFrame(ctx, out)
	}
	return nil
}

func (n *glyphFXNode) emitCurrentFrame(ctx context.Context, out nebula.Emitter) error {
	tSec := time.Since(n.startTime).Seconds()

	n.mu.Lock()
	mode := n.mode
	var rendered *glyphdoc.CellGrid
	if n.anim != nil {
		rendered = n.anim.Step(tSec)
	} else if n.base != nil {
		rendered = glyphdoc.ApplyCellFX(n.base, mode, tSec)
	}
	n.mu.Unlock()

	if rendered == nil {
		return nil
	}
	if mv, err := nebula.StringValue(mode); err == nil {
		_ = out.Emit(ctx, "mode", mv)
	}
	ansiStr := rendered.RenderANSI()
	tv, err := nebula.StringValue(ansiStr)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "tty", tv); err != nil {
		return err
	}
	rgba := glyphdoc.RenderGridRGBA(rendered, glyphdoc.RasterOptions{})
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

func (n *glyphFXNode) Close() error { return nil }
