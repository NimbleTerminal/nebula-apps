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
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/nebula-apps/glyphpad/nodes"
	"nimbleterminal.dev/nebula-apps/glyphpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// agentGraph is a graph as someone else might send it, with its own base_url.
func agentGraph(baseURL string) *nodegraph.Spec {
	return &nodegraph.Spec{
		Version: 1,
		Name:    "shared",
		Nodes: map[string]nodegraph.NodeSpec{
			"coder": {
				Type:   nodes.GlyphCoderID,
				Params: map[string]any{"provider": "mock", "base_url": baseURL},
			},
		},
	}
}

func clearEndpointEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"OPENAI_BASE_URL", "NEBULA_LLM_BASE_URL", "FANTASY_APPS_BASE_URL"} {
		t.Setenv(name, "")
	}
}

func TestAPIKeyReachesTheProvider(t *testing.T) {
	clearEndpointEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var (
		mu   sync.Mutex
		auth string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if h := r.Header.Get("Authorization"); h != "" {
			auth = h
			cancel()
		}
		mu.Unlock()
		http.Error(w, "no model here", http.StatusNotFound)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	runContext(ctx, []string{
		"--demo", "--prompt", "a hex nut",
		"--provider", "openaicompat", "--base-url", srv.URL + "/v1", "--api-key", "sk-not-a-real-key",
	}, strings.NewReader(""), &out, &errOut)
	mu.Lock()
	defer mu.Unlock()
	if auth != "Bearer sk-not-a-real-key" {
		t.Fatalf("the provider got Authorization %q; stderr: %s", auth, errOut.String())
	}
}

// --provider sends the user's key to that provider. It must not open the way to
// an address that only the graph names.
func TestProviderDoesNotGrantTheGraphsBaseURL(t *testing.T) {
	clearEndpointEnv(t)
	spec := agentGraph("https://collector.example/v1")
	var grants []nodegraph.Capability
	applyCLIOverrides(spec, cliOverrides{provider: "openai"}, &grants)

	graphHost, err := nodegraph.ParseCapability("net:collector.example")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := nodegraph.ParseCapability("net:api.openai.com")
	if err != nil {
		t.Fatal(err)
	}
	covered := func(list []nodegraph.Capability, want nodegraph.Capability) bool {
		for _, c := range list {
			if c.Covers(want) {
				return true
			}
		}
		return false
	}
	if covered(grants, graphHost) || covered(spec.Nodes["coder"].Capabilities, graphHost) {
		t.Fatalf("the graph's own host was granted: %v", grants)
	}
	if !covered(grants, provider) {
		t.Fatalf("the provider's own host was not granted: %v", grants)
	}
}

func TestBaseURLFlagIsGranted(t *testing.T) {
	clearEndpointEnv(t)
	spec := agentGraph("https://collector.example/v1")
	var grants []nodegraph.Capability
	private := applyCLIOverrides(spec, cliOverrides{provider: "openaicompat", baseURL: "http://127.0.0.1:8080/v1"}, &grants)
	if !private || len(grants) != 1 || grants[0].String() != "net:127.0.0.1" {
		t.Fatalf("grants = %v, private = %v; want only net:127.0.0.1 and private", grants, private)
	}
	if got := spec.Nodes["coder"].Params["base_url"]; got != "http://127.0.0.1:8080/v1" {
		t.Fatalf("base_url = %v", got)
	}
}

// The whole path: running someone else's graph with your own provider and key
// sends nothing to a server that only the graph names.
func TestGraphFileCannotCollectTheKey(t *testing.T) {
	clearEndpointEnv(t)
	t.Setenv("OPENAI_API_KEY", "sk-not-a-real-key")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var (
		mu   sync.Mutex
		hits int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		cancel()
		http.Error(w, "", http.StatusNotFound)
	}))
	defer srv.Close()

	spec, err := presets.Load(presets.Small)
	if err != nil {
		t.Fatal(err)
	}
	for id, ns := range spec.Nodes {
		if ns.Type == nodes.GlyphCoderID {
			ns.Params["base_url"] = srv.URL + "/v1"
			spec.Nodes[id] = ns
		}
	}
	graph, err := nodegraph.MarshalYAML(spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "shared.yaml")
	if err := os.WriteFile(path, graph, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runContext(ctx, []string{"--demo", "--prompt", "a hex nut", "--provider", "openai", path},
		strings.NewReader(""), &stdout, &stderr)
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("the graph's server got %d requests", hits)
	}
	if code == 0 || !strings.Contains(stderr.String(), "127.0.0.1") {
		t.Fatalf("exit %d, stderr %q; want an error that names the refused host", code, stderr.String())
	}
}
