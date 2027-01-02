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
	"time"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/svgpad/presets"
	"nimbleterminal.dev/nebula/studio"
	nodegraph "nimbleterminal.dev/ntnodegraph"
	"nimbleterminal.dev/ntnodegraph/editor"
)

func TestCLIListPresetsAndDemoExports(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var listOut, listErr bytes.Buffer
	if code := runContext(ctx, []string{"--list-presets"}, strings.NewReader(""), &listOut, &listErr); code != 0 {
		t.Fatalf("--list-presets exited %d: %s", code, listErr.String())
	}
	for _, name := range presets.Names() {
		if !strings.Contains(listOut.String(), name) {
			t.Fatalf("--list-presets output missing %q: %s", name, listOut.String())
		}
	}

	tmpDir := t.TempDir()
	svgPath := filepath.Join(tmpDir, "out.svg")
	pngPath := filepath.Join(tmpDir, "out.png")

	var demoOut, demoErr bytes.Buffer
	code := runContext(ctx, []string{
		"--demo",
		"--no-engine",
		"--preset", presets.Showdown,
		"--prompt", "Orbital telemetry rosette",
		"--save-svg", svgPath,
		"--save-png", pngPath,
	}, strings.NewReader(""), &demoOut, &demoErr)
	if code != 0 {
		t.Fatalf("--demo exited %d: %s", code, demoErr.String())
	}
	if !strings.Contains(demoOut.String(), "svgpad demo ok: patch=svgpad-showdown") {
		t.Fatalf("unexpected demo summary: %s", demoOut.String())
	}

	svgBytes, err := os.ReadFile(svgPath)
	if err != nil || !strings.Contains(string(svgBytes), "<svg") {
		t.Fatalf("expected valid saved SVG at %s, err=%v", svgPath, err)
	}
	pngBytes, err := os.ReadFile(pngPath)
	if err != nil || len(pngBytes) < 64 {
		t.Fatalf("expected non-empty saved PNG at %s, len=%d err=%v", pngPath, len(pngBytes), err)
	}
}

func TestConfigureStudioStartupUXAndSVGTap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	spec, err := presets.Load(presets.Small)
	if err != nil {
		t.Fatalf("load preset: %v", err)
	}
	var grants []nodegraph.Capability
	applyCLIOverrides(spec, cliOverrides{noEngine: true}, &grants)

	cat := nodes.Catalog()

	st, err := studio.New(ctx, studio.Config{
		InitialSpec:         spec,
		Catalog:             cat,
		Policy:              nebula.Policy{Grants: grants},
		Mode:                editor.RenderGrid,
		Layout:              studio.LayoutSplit,
		AutoTriggerOnReload: true,
	})
	if err != nil {
		t.Fatalf("studio.New: %v", err)
	}
	defer func() { _ = st.Shutdown() }()

	configureStudioStartupUX(st)

	if got := st.PinnedParamNode(); got != "prompt" {
		t.Fatalf("expected pinned param node %q, got %q", "prompt", got)
	}
	if got := st.Editor().Selection().PrimaryNode(); got != "prompt" {
		t.Fatalf("expected selected node %q, got %q", "prompt", got)
	}
	if !st.Editor().IsNodeParamsExpanded("prompt") {
		t.Fatalf("expected prompt inline parameter drawer expanded")
	}
	if !st.Editor().IsNodeParamsExpanded("repair_gate") {
		t.Fatalf("expected repair_gate inline parameter drawer expanded")
	}

	st.TriggerSources()
	_ = st.Editor().ToggleViewerNode("doc")

	deadline := time.Now().Add(30 * time.Second)
	var svgSource string
	for time.Now().Before(deadline) {
		_ = st.DrainEngineEvents()
		if ev, ok := st.LastTappedEvent("doc"); ok && ev.Outlet == "svg" && strings.Contains(ev.TTY, "<svg") {
			svgSource = ev.TTY
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if svgSource == "" {
		t.Fatalf("expected tapping doc to replay <svg> source into Viewer")
	}
	if got := st.PinnedParamNode(); got != "prompt" {
		t.Fatalf("expected prompt to stay pinned while tapping doc, got %q", got)
	}
}

func TestUnknownFlagIsNamed(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runContext(t.Context(), []string{"--no-such-flag"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "--no-such-flag") {
		t.Fatalf("exit %d, stderr %q; want exit 2 and the flag's name", code, errOut.String())
	}
}
