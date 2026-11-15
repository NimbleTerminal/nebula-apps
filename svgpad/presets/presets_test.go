// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package presets

import (
	"strings"
	"testing"
)

func TestEmbeddedPresetsLoadDeterministically(t *testing.T) {
	names := Names()
	want := []string{Showdown, Small, VisionLoop}
	if len(names) != len(want) {
		t.Fatalf("Names() = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("Names()[%d] = %q, want %q", i, names[i], want[i])
		}
		raw, err := Read(want[i])
		if err != nil {
			t.Fatalf("Read(%q): %v", want[i], err)
		}
		if !strings.Contains(string(raw), "version: 1") || !strings.Contains(string(raw), "agent/svg-coder@1") {
			t.Fatalf("preset %q missing expected header or node type", want[i])
		}
		spec, err := Load(want[i])
		if err != nil {
			t.Fatalf("Load(%q): %v", want[i], err)
		}
		if spec.Name != want[i] {
			t.Fatalf("spec.Name = %q, want %q", spec.Name, want[i])
		}
	}
}
