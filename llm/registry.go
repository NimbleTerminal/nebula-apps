// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"github.com/charmbracelet/openai-go/option"
)

// ProviderFactory constructs a fantasy.Provider from a resolved llm.Config.
// Optional engines (such as nimbleterminal.dev/nebula-apps/drivers/ds4go or
// native cloud/Bedrock/Vertex SDKs) plug in by calling RegisterProvider without
// adding heavy CGO, gRPC, or cloud-IAM dependencies to core or js/wasm builds.
type ProviderFactory func(cfg Config) (fantasy.Provider, error)

var (
	registryMu sync.RWMutex
	providers  = map[string]ProviderFactory{
		"openaicompat": buildOpenAICompatProvider("openaicompat", false),
		"kronk":        buildOpenAICompatProvider("kronk", false),
		"ollama":       buildOpenAICompatProvider("ollama", false),
		"llamacpp":     buildOpenAICompatProvider("llamacpp", false),
		"lmstudio":     buildOpenAICompatProvider("lmstudio", false),
		"vllm":         buildOpenAICompatProvider("vllm", false),
		"openai":       buildOpenAIProvider,
		"openrouter":   buildOpenAICompatProvider("openrouter", true),
		"anthropic":    buildOpenAICompatProvider("anthropic", true),
		"google":       buildOpenAICompatProvider("google", true),
		"mock":         buildMockProvider,
	}
)

// RegisterProvider registers or replaces a named ProviderFactory. Names are
// normalized to lowercase. Panics if name is empty or factory is nil.
func RegisterProvider(name string, factory ProviderFactory) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		panic("llm: RegisterProvider called with empty name")
	}
	if factory == nil {
		panic("llm: RegisterProvider called with nil factory")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	providers[key] = factory
}

// Providers returns all registered provider names in deterministic sorted order.
func Providers() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return slices.Sorted(maps.Keys(providers))
}

func lookupProvider(name string) (ProviderFactory, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	f, ok := providers[strings.ToLower(strings.TrimSpace(name))]
	return f, ok
}

func buildOpenAICompatProvider(defaultName string, requireKey bool) ProviderFactory {
	return func(cfg Config) (fantasy.Provider, error) {
		if requireKey && cfg.APIKey == "" {
			return nil, fmt.Errorf("llm: provider %q requires an API key", defaultName)
		}
		retries := max(cfg.MaxRetries, 0)
		opts := []openaicompat.Option{
			openaicompat.WithName(defaultName),
			openaicompat.WithBaseURL(cfg.BaseURL),
			openaicompat.WithAPIKey(cfg.APIKey),
			openaicompat.WithSDKOptions(option.WithMaxRetries(retries)),
		}
		if len(cfg.Headers) > 0 {
			opts = append(opts, openaicompat.WithHeaders(cfg.Headers))
		}
		if cfg.HTTPClient != nil {
			opts = append(opts, openaicompat.WithHTTPClient(cfg.HTTPClient))
		}
		return openaicompat.New(opts...)
	}
}

func buildOpenAIProvider(cfg Config) (fantasy.Provider, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("llm: provider \"openai\" requires an API key ($OPENAI_API_KEY or api_key)")
	}
	retries := max(cfg.MaxRetries, 0)
	opts := []openai.Option{
		openai.WithBaseURL(cfg.BaseURL),
		openai.WithAPIKey(cfg.APIKey),
		openai.WithSDKOptions(option.WithMaxRetries(retries)),
	}
	if len(cfg.Headers) > 0 {
		opts = append(opts, openai.WithHeaders(cfg.Headers))
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, openai.WithHTTPClient(cfg.HTTPClient))
	}
	return openai.New(opts...)
}
