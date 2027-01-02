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

func TestGlyphPadCLIDemoExportsAndLoadGlyph(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runContext(context.Background(), []string{"--list-presets"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--list-presets exited %d: %s", code, stderr.String())
	}
	for _, want := range []string{"glyphpad-small", "glyphpad-vision-loop", "glyphpad-tuiffects", "glyphpad-showdown"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("--list-presets missing %q in:\n%s", want, stdout.String())
		}
	}

	tmpDir := t.TempDir()
	glyphOut := filepath.Join(tmpDir, "out.glyph.json")
	ansOut := filepath.Join(tmpDir, "out.ans")
	pngOut := filepath.Join(tmpDir, "out.png")

	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--no-engine",
		"--preset", "glyphpad-vision-loop",
		"--save-glyph", glyphOut,
		"--save-ans", ansOut,
		"--save-png", pngOut,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "glyphpad demo ok:") {
		t.Fatalf("unexpected --demo stdout: %s", stdout.String())
	}
	for _, p := range []string{glyphOut, ansOut, pngOut} {
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			t.Fatalf("expected non-empty %q (err=%v)", p, err)
		}
	}

	// Verify --load-glyph round-trips cleanly!
	reloadedPNG := filepath.Join(tmpDir, "reloaded.png")
	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--no-engine",
		"--preset", "glyphpad-tuiffects",
		"--fx", "matrix-rain",
		"--load-glyph", glyphOut,
		"--save-png", reloadedPNG,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo --load-glyph exited %d: %s", code, stderr.String())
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
