// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package version

import (
	"runtime/debug"
	"testing"
)

func TestOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"a release", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}, "v0.1.0"},
		{"go run", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "dev"},
		{"no version", &debug.BuildInfo{}, "dev"},
		{"no build information", nil, "dev"},
	} {
		if got := of(tc.info); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
