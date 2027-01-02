// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/nebula-apps/internal/agenttest"
)

// demoWith runs --demo against a model server, and fails the test if the demo
// has not ended by itself after 20 seconds.
func demoWith(t *testing.T, baseURL string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	clearEndpointEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	code = runContext(ctx, append([]string{
		"--demo", "--prompt", "a red square", "--provider", "openaicompat", "--base-url", baseURL, "--model", "test",
	}, args...), strings.NewReader(""), &out, &errOut)
	if ctx.Err() != nil {
		t.Fatalf("the demo did not end; stderr: %s", errOut.String())
	}
	return code, out.String(), errOut.String()
}

func TestDemoFailsWhenTheModelCannotBeReached(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no model here", http.StatusNotFound)
	}))
	defer srv.Close()
	code, stdout, stderr := demoWith(t, srv.URL+"/v1")
	if code != 1 || !strings.Contains(stderr, "no model here") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and the server's message", code, stdout, stderr)
	}
}

func TestDemoFailsWhenTheModelDrawsNothing(t *testing.T) {
	url := agenttest.Server(t, 0, agenttest.Reply{Text: "I can't draw that."})
	code, stdout, stderr := demoWith(t, url, "--coder-mode", "raw")
	if code != 1 || stderr == "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and a reason", code, stdout, stderr)
	}
}

// With tools, a model draws in steps, and each valid step is shown.
func TestDemoSavesTheFinishedDrawing(t *testing.T) {
	url := agenttest.Server(t, 300*time.Millisecond,
		agenttest.Reply{Tool: "svg_append", Args: map[string]any{
			"chunk": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 90 90"><rect width="90" height="90" fill="#ffffff"/></svg>`,
		}},
		agenttest.Reply{Tool: "svg_replace", Args: map[string]any{"target": "#ffffff", "replacement": "#ff0000"}},
		agenttest.Reply{Text: "Done."},
	)
	path := filepath.Join(t.TempDir(), "out.svg")
	code, stdout, stderr := demoWith(t, url, "--coder-mode", "tools", "--save-svg", path)
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	got, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(got), "#ff0000") {
		t.Fatalf("saved drawing %q, %v; want the model's last step", got, err)
	}
}

func TestDemoWaitsForARepair(t *testing.T) {
	url := agenttest.Server(t, 200*time.Millisecond,
		agenttest.Reply{Text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 90 90"><rect width="90"</svg>`},
		agenttest.Reply{Text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 90 90"><rect width="90" height="90" fill="#ff0000"/></svg>`},
	)
	path := filepath.Join(t.TempDir(), "out.svg")
	code, stdout, stderr := demoWith(t, url, "--coder-mode", "raw", "--save-svg", path)
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), "#ff0000") {
		t.Fatalf("saved drawing %q, %v; want the repaired one", got, err)
	}
}
