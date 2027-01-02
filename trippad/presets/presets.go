// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package presets embeds trippad's curated Nebula YAML node-graph patches.
package presets

import (
	"embed"
	"fmt"
	"strings"

	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// Preset identifiers.
const (
	Small      = "trippad-small"
	VisionLoop = "trippad-vision-loop"
	Multipass  = "trippad-multipass"
	Stage3D    = "trippad-3d-stage"
)

//go:embed *.yaml
var presetFS embed.FS

// Names returns all embedded trippad preset names in display order.
func Names() []string {
	return []string{Small, VisionLoop, Multipass, Stage3D}
}

// Raw returns the embedded YAML bytes for preset name.
func Raw(name string) ([]byte, error) {
	clean := strings.TrimSuffix(strings.TrimSpace(name), ".yaml")
	raw, err := presetFS.ReadFile(clean + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("unknown trippad preset %q (available: %s)", name, strings.Join(Names(), ", "))
	}
	return raw, nil
}

// Load parses and returns a fresh *nodegraph.Spec for preset name.
func Load(name string) (*nodegraph.Spec, error) {
	raw, err := Raw(name)
	if err != nil {
		return nil, err
	}
	return nodegraph.ParseYAML(raw)
}
