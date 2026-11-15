// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package llm provides a multi-provider LLM client built on charm.land/fantasy
// with a pluggable provider registry (for non-HTTP engines such as drivers/ds4go),
// capability-scoped *http.Client injection for Nebula HostServices, and a
// deterministic offline "mock" provider for --no-engine runs and tests.
package llm

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"

	"charm.land/fantasy"
)

// Default endpoints and placeholders across supported local and hosted providers.
const (
	DefaultProvider          = "openaicompat"
	DefaultKronkBaseURL      = "http://localhost:11435/v1"
	DefaultOllamaBaseURL     = "http://localhost:11434/v1"
	DefaultLlamaCppBaseURL   = "http://localhost:8080/v1"
	DefaultLMStudioBaseURL   = "http://localhost:1234/v1"
	DefaultVLLMBaseURL       = "http://localhost:8000/v1"
	DefaultOpenAIBaseURL     = "https://api.openai.com/v1"
	DefaultAnthropicBaseURL  = "https://api.anthropic.com/v1"
	DefaultGoogleBaseURL     = "https://generativelanguage.googleapis.com/v1beta/openai"
	DefaultOpenRouterBaseURL = "https://openrouter.ai/api/v1"

	DefaultLocalAPIKey     = "nebula-apps-local"
	DefaultLocalModel      = "qwen2.5-coder:7b"
	DefaultOpenAIModel     = "gpt-4.1-mini"
	DefaultAnthropicModel  = "claude-sonnet-4-5"
	DefaultGoogleModel     = "gemini-2.5-flash"
	DefaultOpenRouterModel = "qwen/qwen3-coder"
	DefaultMockModel       = "mock-svg-v1"
)

// Role identifies a chat message author.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one plain-text chat turn.
type Message struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
}

// Image is an inline multimodal attachment sent alongside a user turn or
// returned from a preview tool.
type Image struct {
	Data      []byte
	MediaType string
}

// Usage reports token accounting for a completed turn.
type Usage struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ReasoningTokens int `json:"reasoning_tokens"`
}

func usageFromFantasy(u fantasy.Usage) Usage {
	return Usage{
		InputTokens:     int(u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens),
		OutputTokens:    int(u.OutputTokens),
		ReasoningTokens: int(u.ReasoningTokens),
	}
}

// FinishReason mirrors the provider's completion reason.
type FinishReason string

const (
	FinishStop      FinishReason = "stop"
	FinishLength    FinishReason = "length"
	FinishToolCalls FinishReason = "tool-calls"
	FinishError     FinishReason = "error"
)

// Config configures an LLM Client for a single Nebula node or CLI session.
//
// When HTTPClient is non-nil (for example from Nebula's capability-scoped
// HostServices.HTTPClient()), all outbound HTTP requests—including streaming
// generations, ListModels, and Ping—use HTTPClient exclusively and never fall
// back to http.DefaultClient.
type Config struct {
	Provider        string
	BaseURL         string
	APIKey          string
	Model           string
	MaxOutputTokens int
	Temperature     float64
	MaxRounds       int
	MaxRetries      int // SDK transport retries per HTTP call (default 0 so Nebula graphs fail fast and control retries explicitly)
	Headers         map[string]string
	HTTPClient      *http.Client

	// MockResponder optionally overrides the built-in procedural responder when
	// Provider is "mock". Intended for deterministic unit and integration tests.
	MockResponder MockResponderFunc
}

// Request describes a single streamed or one-shot generation turn.
type Request struct {
	Messages    []Message
	Images      []Image
	MaxTokens   int
	Temperature float64
	Think       bool
}

// Result is a non-streaming generation outcome.
type Result struct {
	Text      string
	Reasoning string
	Usage     Usage
	Finish    FinishReason
}

// Handlers receives streaming callbacks during Client.Stream. Any field may be nil.
type Handlers struct {
	OnText       func(text string)
	OnReasoning  func(text string)
	OnToolCall   func(name, input string)
	OnToolResult func(name, result string)
	OnFinish     func(Usage, FinishReason)
}

// ToolResult is returned by Tool.RunResult when a tool wants to attach a binary
// media payload (such as a rasterized PNG preview) alongside its text status.
type ToolResult struct {
	Text      string
	Data      []byte
	MediaType string
}

// Tool is a provider-agnostic tool definition adaptable to fantasy.AgentTool.
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Required    []string
	Run         func(ctx context.Context, input string) (string, error)
	RunResult   func(ctx context.Context, input string) (ToolResult, error)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// ResolveConfig applies explicit Config -> environment -> per-provider defaults.
// Passing nil for lookupEnv uses os.LookupEnv.
func ResolveConfig(cfg Config, lookupEnv func(string) (string, bool)) Config {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	envOr := func(key string) string {
		v, _ := lookupEnv(key)
		return strings.TrimSpace(v)
	}

	out := cfg
	out.Provider = strings.ToLower(firstNonEmpty(
		cfg.Provider,
		envOr("NEBULA_LLM_PROVIDER"),
		envOr("FANTASY_APPS_PROVIDER"),
		DefaultProvider,
	))

	switch out.Provider {
	case "mock", "none", "offline":
		out.Provider = "mock"
		out.BaseURL = ""
		out.Model = firstNonEmpty(cfg.Model, DefaultMockModel)

	case "kronk":
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("NEBULA_LLM_BASE_URL"), envOr("FANTASY_APPS_BASE_URL"), DefaultKronkBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"), envOr("FANTASY_APPS_API_KEY"), DefaultLocalAPIKey)
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), envOr("FANTASY_APPS_MODEL"), DefaultLocalModel)

	case "ollama":
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("OLLAMA_HOST"), envOr("NEBULA_LLM_BASE_URL"), DefaultOllamaBaseURL)
		if out.BaseURL != "" && !strings.HasSuffix(strings.TrimRight(out.BaseURL, "/"), "/v1") && !strings.Contains(out.BaseURL, "/v1/") {
			if strings.HasPrefix(out.BaseURL, "http://") || strings.HasPrefix(out.BaseURL, "https://") {
				out.BaseURL = strings.TrimRight(out.BaseURL, "/") + "/v1"
			} else {
				out.BaseURL = "http://" + strings.TrimRight(out.BaseURL, "/") + "/v1"
			}
		}
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"), DefaultLocalAPIKey)
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), envOr("FANTASY_APPS_MODEL"), DefaultLocalModel)

	case "llamacpp", "llama-server", "llama.cpp":
		out.Provider = "llamacpp"
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("NEBULA_LLM_BASE_URL"), DefaultLlamaCppBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"), DefaultLocalAPIKey)
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultLocalModel)

	case "lmstudio":
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("NEBULA_LLM_BASE_URL"), DefaultLMStudioBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"), DefaultLocalAPIKey)
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultLocalModel)

	case "vllm":
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("NEBULA_LLM_BASE_URL"), DefaultVLLMBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"), DefaultLocalAPIKey)
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultLocalModel)

	case "openaicompat", "openai-compat":
		out.Provider = "openaicompat"
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("NEBULA_LLM_BASE_URL"), envOr("FANTASY_APPS_BASE_URL"), DefaultKronkBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"), envOr("FANTASY_APPS_API_KEY"), DefaultLocalAPIKey)
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), envOr("FANTASY_APPS_MODEL"), DefaultLocalModel)

	case "openai":
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("OPENAI_BASE_URL"), envOr("NEBULA_LLM_BASE_URL"), DefaultOpenAIBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("OPENAI_API_KEY"), envOr("NEBULA_LLM_API_KEY"))
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultOpenAIModel)

	case "anthropic", "claude":
		out.Provider = "anthropic"
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("ANTHROPIC_BASE_URL"), envOr("NEBULA_LLM_BASE_URL"), DefaultAnthropicBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("ANTHROPIC_API_KEY"), envOr("NEBULA_LLM_API_KEY"))
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultAnthropicModel)

	case "google", "gemini":
		out.Provider = "google"
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("GOOGLE_GEMINI_BASE_URL"), envOr("NEBULA_LLM_BASE_URL"), DefaultGoogleBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("GEMINI_API_KEY"), envOr("GOOGLE_API_KEY"), envOr("NEBULA_LLM_API_KEY"))
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultGoogleModel)

	case "openrouter":
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("OPENROUTER_BASE_URL"), envOr("NEBULA_LLM_BASE_URL"), DefaultOpenRouterBaseURL)
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("OPENROUTER_API_KEY"), envOr("NEBULA_LLM_API_KEY"))
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultOpenRouterModel)

	default:
		// Custom registered providers (such as "ds4go") keep BaseURL empty unless explicitly set.
		out.BaseURL = firstNonEmpty(cfg.BaseURL, envOr("NEBULA_LLM_BASE_URL"))
		out.APIKey = firstNonEmpty(cfg.APIKey, envOr("NEBULA_LLM_API_KEY"))
		out.Model = firstNonEmpty(cfg.Model, envOr("NEBULA_LLM_MODEL"), DefaultLocalModel)
	}

	return out
}

// TargetHost extracts the lowercase hostname required for a Nebula "net:<host>"
// capability grant, or "" when the provider does not perform HTTP I/O (such as
// "mock" or in-process "ds4go").
func TargetHost(cfg Config) string {
	resolved := ResolveConfig(cfg, nil)
	if resolved.BaseURL == "" {
		return ""
	}
	u, err := url.Parse(resolved.BaseURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}
