// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTripPadCLIDemoExportsAndLoadTrip(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runContext(context.Background(), []string{"--list-presets"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--list-presets exited %d: %s", code, stderr.String())
	}
	for _, want := range []string{"trippad-small", "trippad-vision-loop", "trippad-multipass", "trippad-3d-stage"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("--list-presets missing %q in:\n%s", want, stdout.String())
		}
	}

	tmpDir := t.TempDir()
	tripOut := filepath.Join(tmpDir, "out.trip.json")
	wgslOut := filepath.Join(tmpDir, "out.wgsl")
	pngOut := filepath.Join(tmpDir, "out.png")
	sheetOut := filepath.Join(tmpDir, "sheet.png")

	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--no-engine",
		"--preset", "trippad-vision-loop",
		"--save-trip", tripOut,
		"--save-wgsl", wgslOut,
		"--save-png", pngOut,
		"--save-sheet", sheetOut,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "trippad demo ok:") {
		t.Fatalf("unexpected --demo stdout: %s", stdout.String())
	}
	for _, p := range []string{tripOut, wgslOut, pngOut, sheetOut} {
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			t.Fatalf("expected non-empty %q (err=%v)", p, err)
		}
	}

	// Verify --load-trip round-trips the saved .trip.json cleanly!
	reloadedPNG := filepath.Join(tmpDir, "reloaded.png")
	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--no-engine",
		"--preset", "trippad-small",
		"--load-trip", tripOut,
		"--save-png", reloadedPNG,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo --load-trip exited %d: %s", code, stderr.String())
	}
	if st, err := os.Stat(reloadedPNG); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty reloaded PNG (err=%v)", err)
	}
}

func TestUnknownFlagIsNamed(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runContext(t.Context(), []string{"--no-such-flag"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "--no-such-flag") {
		t.Fatalf("exit %d, stderr %q; want exit 2 and the flag's name", code, errOut.String())
	}
}
