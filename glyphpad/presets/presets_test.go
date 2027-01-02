// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package presets_test

import (
	"testing"

	"nimbleterminal.dev/nebula-apps/glyphpad/nodes"
	"nimbleterminal.dev/nebula-apps/glyphpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestPresetsValidateAgainstCatalog(t *testing.T) {
	cat := nodes.Catalog()
	reg := cat.Registry()
	backend := cat.BackendProfile()

	for _, name := range presets.Names() {
		t.Run(name, func(t *testing.T) {
			sp, err := presets.Load(name)
			if err != nil {
				t.Fatalf("Load(%q): %v", name, err)
			}
			if _, err := nodegraph.Validate(sp, reg, nodegraph.ValidateOptions{Backend: backend}); err != nil {
				t.Fatalf("Validate(%q): %v", name, err)
			}
		})
	}
}
