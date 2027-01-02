// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package nodes registers the Max/MSP-style Nebula node palette for svgpad:
// prompt sources, Fantasy/ds4go SVG coders, stateful SVG DOM validators with
// undo/redo, pure-Go oksvg rasterizers, traffic gates, and multimodal vision
// critics.
package nodes

import (
	"nimbleterminal.dev/nebula"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
)

// Register inserts svgpad's native node descriptors into cat.
func Register(cat *nebula.Catalog) error {
	for _, desc := range []nebula.NodeDescriptor{
		PromptSourceDescriptor(),
		SVGCoderDescriptor(),
		SVGDocDescriptor(),
		SVGRasterDescriptor(),
		GateDescriptor(),
		VisionCriticDescriptor(),
	} {
		if err := cat.Register(desc); err != nil {
			return err
		}
	}
	return nil
}

// Catalog constructs Nebula's default built-in Catalog (including surface/image@1,
// timers, LFOs, GPU filters, and stdlib subgraphs) extended with svgpad's nodes.
func Catalog() *nebula.Catalog {
	cat := nebulanodes.DefaultCatalog()
	if err := Register(cat); err != nil {
		panic(err)
	}
	return cat
}
