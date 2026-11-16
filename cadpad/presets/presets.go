// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package presets embeds the built-in declarative Nebula YAML patches for cadpad.
package presets

import (
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// FS holds the embedded *.yaml preset graph specifications.
//
//go:embed *.yaml
var FS embed.FS

// Built-in preset identifiers.
const (
	Small      = "cadpad-small"
	VisionLoop = "cadpad-vision-loop"
	Showdown   = "cadpad-showdown"
	ShaderFX   = "cadpad-shader-fx"
	Default    = Small
)

// Names returns all embedded preset names (without ".yaml") in sorted order.
func Names() []string {
	entries, err := fs.ReadDir(FS, ".")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), ".yaml"))
	}
	slices.Sort(names)
	return names
}

// Read returns the raw YAML bytes for preset name (with or without ".yaml").
func Read(name string) ([]byte, error) {
	clean := strings.TrimSpace(name)
	if clean == "" {
		clean = Default
	}
	if !strings.HasSuffix(clean, ".yaml") {
		clean += ".yaml"
	}
	data, err := FS.ReadFile(clean)
	if err != nil {
		return nil, fmt.Errorf("presets: unknown preset %q (available: %s)", name, strings.Join(Names(), ", "))
	}
	return data, nil
}

// Load parses and returns a fresh *nodegraph.Spec for preset name.
func Load(name string) (*nodegraph.Spec, error) {
	raw, err := Read(name)
	if err != nil {
		return nil, err
	}
	spec, err := nodegraph.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("presets: parse %q: %w", name, err)
	}
	return spec, nil
}
