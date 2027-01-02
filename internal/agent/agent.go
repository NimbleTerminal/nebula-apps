// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package agent connects a graph's agent nodes to the LLM provider that the
// user chose on the command line.
package agent

import (
	"net/netip"
	"slices"
	"strings"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/llm"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

const apiKeyParam = "api_key"

// Endpoint is the provider and address given on the command line. Either may be
// empty. An API key is not part of it: see CatalogWithAPIKey.
type Endpoint struct {
	Provider string
	BaseURL  string
}

// Apply points the agent node ns at e. It grants ns, and the whole graph through
// grants, network access to the host that e names, and reports whether that host
// is on this machine or a private network.
//
// The host comes from e, the user's environment or the provider's default, never
// from a base_url that ns already had. That one was chosen by whoever wrote the
// graph, and the node sends the user's API key to it. Such a node keeps its
// base_url, and can reach it only if the user grants the host.
func (e Endpoint) Apply(ns *nodegraph.NodeSpec, grants *[]nodegraph.Capability) (private bool) {
	if e.Provider == "" && e.BaseURL == "" {
		return false
	}
	if ns.Params == nil {
		ns.Params = make(map[string]any)
	}
	if e.Provider != "" {
		ns.Params["provider"] = e.Provider
	}
	if e.BaseURL != "" {
		ns.Params["base_url"] = e.BaseURL
	}
	provider, _ := ns.Params["provider"].(string)
	host := llm.TargetHost(llm.Config{Provider: provider, BaseURL: e.BaseURL})
	if host == "" {
		return false
	}
	access, err := nodegraph.ParseCapability("net:" + host)
	if err != nil {
		return false
	}
	Grant(&ns.Capabilities, access)
	Grant(grants, access)
	return isPrivateHost(host)
}

// Grant adds c to list unless list covers it already.
func Grant(list *[]nodegraph.Capability, c nodegraph.Capability) {
	if !slices.ContainsFunc(*list, func(have nodegraph.Capability) bool { return have.Covers(c) }) {
		*list = append(*list, c)
	}
}

func isPrivateHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && (addr.IsLoopback() || addr.IsPrivate())
}

// CatalogWithAPIKey returns an app's catalog cat with key given to each agent node
// it creates, in place of an api_key from the graph. The key reaches the node and
// nothing else: a graph is saved, shown in Studio and served over MCP, so a key
// must not be in it. With no key it returns cat.
func CatalogWithAPIKey(cat *nebula.Catalog, key string) (*nebula.Catalog, error) {
	if key == "" {
		return cat, nil
	}
	keyed := nebulanodes.DefaultCatalog()
	for _, desc := range cat.Descriptors() {
		if _, builtin := keyed.Lookup(desc.TypeDef.ID); builtin {
			continue
		}
		if err := keyed.Register(withAPIKey(desc, key)); err != nil {
			return nil, err
		}
	}
	return keyed, nil
}

func withAPIKey(desc nebula.NodeDescriptor, key string) nebula.NodeDescriptor {
	if !slices.ContainsFunc(desc.TypeDef.Params, func(p nodegraph.ParamDef) bool { return p.Name == apiKeyParam }) {
		return desc
	}
	create := desc.Factory
	desc.Factory = func(init nebula.NodeInit) (nebula.Node, error) {
		params := make(map[string]any, len(desc.TypeDef.Params))
		for _, p := range desc.TypeDef.Params {
			if v, ok := init.Params.Raw(p.Name); ok {
				params[p.Name] = v
			}
		}
		params[apiKeyParam] = key
		init.Params = nebula.NewParams(params)
		return create(init)
	}
	return desc
}
