// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package nodes implements glyphpad's Nebula node types: multi-provider
// Fantasy/ds4go Unicode & Braille glyph coders, stateful canvas validators with
// stroke-by-stroke step debugging and undo/redo, live tuiffects/CRT/matrix cell
// post-FX shaders, and JetBrains Mono RGBA8 rasterizers with coordinate rulers.
package nodes

import (
	"nimbleterminal.dev/nebula"
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
)

// Register installs glyphpad's glyph authoring, cell FX, and rasterizer nodes
// alongside shared prompt/gate/vision nodes on cat.
func Register(cat *nebula.Catalog) error {
	if err := svgnodes.Register(cat); err != nil {
		return err
	}
	for _, desc := range []nebula.NodeDescriptor{
		GlyphCoderDescriptor(),
		GlyphDocDescriptor(),
		GlyphFXDescriptor(),
		GlyphRasterDescriptor(),
	} {
		if err := cat.Register(desc); err != nil {
			return err
		}
	}
	return nil
}

// Catalog returns a fresh Nebula Catalog pre-populated with Nebula core nodes
// plus glyphpad's glyph authoring and terminal cell post-FX nodes.
func Catalog() *nebula.Catalog {
	cat := nebulanodes.DefaultCatalog()
	if err := Register(cat); err != nil {
		panic(err)
	}
	return cat
}
