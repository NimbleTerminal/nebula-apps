// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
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
