// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package presets_test

import (
	"testing"

	"nimbleterminal.dev/nebula-apps/cadpad/nodes"
	"nimbleterminal.dev/nebula-apps/cadpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestAllEmbeddedCADPadPresetsValidate(t *testing.T) {
	cat := nodes.Catalog()
	names := presets.Names()
	if len(names) < 4 {
		t.Fatalf("expected >=4 presets, got %v", names)
	}
	for _, name := range names {
		spec, err := presets.Load(name)
		if err != nil {
			t.Fatalf("Load(%q): %v", name, err)
		}
		if _, err := nodegraph.Validate(spec, cat.Registry(), nodegraph.ValidateOptions{
			Backend: cat.BackendProfile(),
		}); err != nil {
			t.Fatalf("Validate(%q): %v", name, err)
		}
	}
}
