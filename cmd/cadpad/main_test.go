package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCADPadCLIDemoAndExports(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runContext(context.Background(), []string{"--list-presets"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--list-presets exited %d: %s", code, stderr.String())
	}
	for _, want := range []string{"cadpad-small", "cadpad-vision-loop", "cadpad-showdown", "cadpad-shader-fx"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("--list-presets missing %q in:\n%s", want, stdout.String())
		}
	}

	tmpDir := t.TempDir()
	luaOut := filepath.Join(tmpDir, "out.lua")
	stlOut := filepath.Join(tmpDir, "out.stl")
	pngOut := filepath.Join(tmpDir, "out.png")
	sheetOut := filepath.Join(tmpDir, "sheet.png")

	stdout.Reset()
	stderr.Reset()
	code = runContext(context.Background(), []string{
		"--demo",
		"--no-engine",
		"--preset", "cadpad-vision-loop",
		"--save-lua", luaOut,
		"--save-stl", stlOut,
		"--save-png", pngOut,
		"--save-sheet", sheetOut,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--demo exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "cadpad demo ok:") {
		t.Fatalf("unexpected --demo stdout: %s", stdout.String())
	}
	for _, p := range []string{luaOut, stlOut, pngOut, sheetOut} {
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			t.Fatalf("expected non-empty %q (err=%v)", p, err)
		}
	}
}
