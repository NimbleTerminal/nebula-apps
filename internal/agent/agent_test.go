// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package agent_test

import (
	"strings"
	"testing"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

const key = "sk-not-a-real-key"

type idleNode struct{}

func (idleNode) Close() error { return nil }

// A graph is saved, shown in Studio and served over MCP. The key has to reach the
// node without being in it.
func TestAPIKeyReachesTheNodeAndStaysOutOfTheGraph(t *testing.T) {
	id := nodegraph.MustParseTypeID("agent/test@1")
	got := map[string]string{}
	cat := nebulanodes.DefaultCatalog()
	cat.MustRegister(nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID: id,
			Params: []nodegraph.ParamDef{
				{Name: "api_key", Type: nodegraph.ParamString, Default: ""},
				{Name: "model", Type: nodegraph.ParamString, Default: "small"},
			},
		},
		Factory: func(init nebula.NodeInit) (nebula.Node, error) {
			got[init.ID] = init.Params.String("api_key", "none") + " " + init.Params.String("model", "none")
			return idleNode{}, nil
		},
	})
	spec := &nodegraph.Spec{Version: 1, Name: "keys", Nodes: map[string]nodegraph.NodeSpec{
		"plain": {Type: id},
		"own":   {Type: id, Params: map[string]any{"api_key": "from-the-graph", "model": "large"}},
	}}

	keyed, err := agent.CatalogWithAPIKey(cat, key)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := nebula.NewEngine(spec, keyed, nebula.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if got["plain"] != key+" small" || got["own"] != key+" large" {
		t.Fatalf("the nodes were created with %q", got)
	}
	for name, encode := range map[string]func(*nodegraph.Spec) ([]byte, error){"YAML": nodegraph.MarshalYAML, "JSON": nodegraph.MarshalJSON} {
		out, err := encode(spec)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), key) {
			t.Fatalf("the graph's %s contains the key:\n%s", name, out)
		}
	}

	if same, err := agent.CatalogWithAPIKey(cat, ""); err != nil || same != cat {
		t.Fatalf("without a key the catalog changed (err %v)", err)
	}
	if a, b := len(cat.Descriptors()), len(keyed.Descriptors()); a != b {
		t.Fatalf("the keyed catalog has %d node types, want %d", b, a)
	}
}
