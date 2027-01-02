// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package nodes registers the Max/MSP-style Nebula node palette for cadpad:
// Fantasy/ds4go Lua CAD coders, sandboxed gsdf/forge evaluators with undo/redo
// emitting first-class scene<sdf> values, GPU WGSL sphere-tracing raymarchers,
// and 2x2 multi-view contact-sheet rasterizers for multimodal vision critics.
package nodes

import (
	"nimbleterminal.dev/nebula"
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
)

// RegisterCADOnly inserts cadpad's CAD-specific node descriptors into cat
// (without re-registering shared source/prompt@1, transform/gate@1, or agent/vision@1).
func RegisterCADOnly(cat *nebula.Catalog) error {
	for _, desc := range []nebula.NodeDescriptor{
		CADCoderDescriptor(),
		CADDocDescriptor(),
		SDFRaymarchDescriptor(),
		CADSheetDescriptor(),
	} {
		if err := cat.Register(desc); err != nil {
			return err
		}
	}
	return nil
}

// Register inserts cadpad's complete node palette (shared prompt/gate/vision
// nodes plus CAD-specific nodes) into cat.
func Register(cat *nebula.Catalog) error {
	for _, desc := range []nebula.NodeDescriptor{
		svgnodes.PromptSourceDescriptor(),
		svgnodes.GateDescriptor(),
		svgnodes.VisionCriticDescriptor(),
	} {
		if _, exists := cat.Lookup(desc.TypeDef.ID); !exists {
			if err := cat.Register(desc); err != nil {
				return err
			}
		}
	}
	return RegisterCADOnly(cat)
}

// Catalog constructs Nebula's default built-in Catalog (including gpu/shader@1,
// gpu/filter@1, gpu/scene3d@1, surface/nt3d@1, surface/image@1, timers, LFOs,
// and stdlib subgraphs) extended with cadpad's nodes.
func Catalog() *nebula.Catalog {
	cat := nebulanodes.DefaultCatalog()
	if err := Register(cat); err != nil {
		panic(err)
	}
	return cat
}
