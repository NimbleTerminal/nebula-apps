// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package version tells an app which release it was built from.
package version

import "runtime/debug"

// String returns the version that Go recorded in the program, such as "v0.1.0",
// or "dev" if there is none, as with go run.
func String() string {
	info, _ := debug.ReadBuildInfo()
	return of(info)
}

func of(info *debug.BuildInfo) string {
	if info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	return info.Main.Version
}
