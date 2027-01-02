// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package nodes implements trippad's Nebula node types: multi-provider
// Fantasy/ds4go WGSL shader coders, stateful parameter/shader controllers with
// naga diagnostics and undo/redo, and 2x2 temporal motion contact-sheet rasterizers.
package nodes

import (
	"nimbleterminal.dev/nebula"
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
)

// Register installs trippad's WGSL shader authoring nodes alongside shared
// prompt/gate/vision nodes on cat.
func Register(cat *nebula.Catalog) error {
	if err := svgnodes.Register(cat); err != nil {
		return err
	}
	for _, desc := range []nebula.NodeDescriptor{
		TripCoderDescriptor(),
		TripDocDescriptor(),
		TripSheetDescriptor(),
	} {
		if err := cat.Register(desc); err != nil {
			return err
		}
	}
	return nil
}

// Catalog returns a fresh Nebula Catalog pre-populated with Nebula core nodes
// (including gpu/shader@1, gpu/filter@1, gpu/scene3d@1, surface/nt3d@1,
// source/timer@1) plus trippad's shader authoring nodes.
func Catalog() *nebula.Catalog {
	cat := nebulanodes.DefaultCatalog()
	if err := Register(cat); err != nil {
		panic(err)
	}
	return cat
}
