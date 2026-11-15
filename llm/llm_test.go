// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy"
)

func TestResolveConfigAndTargetHost(t *testing.T) {
	env := map[string]string{
		"ANTHROPIC_API_KEY": "sk-ant-test",
		"OLLAMA_HOST":       "127.0.0.1:11434",
	}
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}

	ant := ResolveConfig(Config{Provider: "claude"}, lookup)
	if ant.Provider != "anthropic" || ant.APIKey != "sk-ant-test" || ant.Model != DefaultAnthropicModel {
		t.Fatalf("unexpected anthropic config: %+v", ant)
	}
	if got := TargetHost(ant); got != "api.anthropic.com" {
		t.Fatalf("TargetHost(anthropic) = %q, want api.anthropic.com", got)
	}

	ol := ResolveConfig(Config{Provider: "ollama"}, lookup)
	if ol.BaseURL != "http://127.0.0.1:11434/v1" {
		t.Fatalf("ollama BaseURL = %q, want http://127.0.0.1:11434/v1", ol.BaseURL)
	}
	if got := TargetHost(ol); got != "127.0.0.1" {
		t.Fatalf("TargetHost(ollama) = %q, want 127.0.0.1", got)
	}

	mk := ResolveConfig(Config{Provider: "mock"}, lookup)
	if got := TargetHost(mk); got != "" {
		t.Fatalf("TargetHost(mock) = %q, want empty", got)
	}
}

func TestBuildStreamCallAndImageAttachmentIsolation(t *testing.T) {
	origMsgs := []Message{
		{Role: RoleSystem, Content: "you are a vision critic"},
		{Role: RoleUser, Content: "check alignment"},
	}
	req := Request{
		Messages:    origMsgs,
		Images:      []Image{{Data: []byte{0x89, 'P', 'N', 'G'}, MediaType: "image/png"}},
		MaxTokens:   2048,
		Temperature: 0.25,
	}

	var gotText string
	var gotUsage Usage
	var gotFinish FinishReason
	call := buildStreamCall(req, Handlers{
		OnText:   func(s string) { gotText += s },
		OnFinish: func(u Usage, fr FinishReason) { gotUsage = u; gotFinish = fr },
	})

	if len(call.Messages) != 2 || len(call.Messages[1].Content) != 2 {
		t.Fatalf("expected user text + image part, got %+v", call.Messages)
	}
	fp, ok := call.Messages[1].Content[1].(fantasy.FilePart)
	if !ok || fp.MediaType != "image/png" || len(fp.Data) != 4 {
		t.Fatalf("unexpected FilePart: %#v", call.Messages[1].Content[1])
	}
	if origMsgs[1].Content != "check alignment" {
		t.Fatalf("mutated caller message slice: %+v", origMsgs)
	}

	_ = call.OnTextDelta("1", "<svg")
	_ = call.OnTextDelta("1", "/>")
	_ = call.OnStreamFinish(fantasy.Usage{InputTokens: 10, CacheReadTokens: 5, OutputTokens: 12, ReasoningTokens: 3}, fantasy.FinishReasonStop, nil)
	if gotText != "<svg/>" {
		t.Fatalf("gotText = %q, want <svg/>", gotText)
	}
	if gotUsage != (Usage{InputTokens: 15, OutputTokens: 12, ReasoningTokens: 3}) || gotFinish != FinishStop {
		t.Fatalf("gotUsage=%+v gotFinish=%q", gotUsage, gotFinish)
	}
}

func TestMockProviderToolFreeAndToolAssistedLoops(t *testing.T) {
	ctx := context.Background()

	// 1. Tool-free single-shot mode (small-model graph path).
	rawClient, err := New(ctx, Config{Provider: "mock"})
	if err != nil {
		t.Fatalf("New(mock): %v", err)
	}
	var streamed strings.Builder
	err = rawClient.Stream(ctx, Request{
		Messages: []Message{{Role: RoleUser, Content: "draw a geometric synth rosette"}},
	}, Handlers{
		OnText: func(s string) { streamed.WriteString(s) },
	})
	if err != nil {
		t.Fatalf("Stream(raw): %v", err)
	}
	if !strings.Contains(streamed.String(), "<svg") || !strings.Contains(streamed.String(), `xmlns="http://www.w3.org/2000/svg"`) {
		t.Fatalf("expected valid <svg> output, got: %s", streamed.String())
	}

	// 2. Tool-assisted multi-round mode (capable local/hosted model path).
	var appended string
	validated := false
	tools := []Tool{
		{
			Name:       "svg_append",
			Parameters: map[string]any{"chunk": map[string]any{"type": "string"}},
			Required:   []string{"chunk"},
			Run: func(_ context.Context, input string) (string, error) {
				appended = input
				return "Chunk appended successfully.", nil
			},
		},
		{
			Name:       "svg_validate",
			Parameters: map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				validated = true
				return "Valid: well-formed XML", nil
			},
		},
	}

	toolClient, err := New(ctx, Config{Provider: "mock"}, tools...)
	if err != nil {
		t.Fatalf("New(mock+tools): %v", err)
	}
	var toolCalls []string
	err = toolClient.Stream(ctx, Request{
		Messages: []Message{{Role: RoleUser, Content: "draw a revenue bar chart"}},
	}, Handlers{
		OnToolCall: func(name, _ string) { toolCalls = append(toolCalls, name) },
	})
	if err != nil {
		t.Fatalf("Stream(tools): %v", err)
	}
	if !validated || !strings.Contains(appended, "<svg") {
		t.Fatalf("expected append+validate tool execution; validated=%v appended=%q", validated, appended)
	}
	if len(toolCalls) != 2 || toolCalls[0] != "svg_append" || toolCalls[1] != "svg_validate" {
		t.Fatalf("toolCalls = %v, want [svg_append svg_validate]", toolCalls)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInjectedHTTPClientEnforcesCapabilitySeam(t *testing.T) {
	ctx := context.Background()
	errCapDenied := errors.New("nebula: capability denied: net:localhost")

	deniedHTTP := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errCapDenied
		}),
	}

	client, err := New(ctx, Config{
		Provider:   "openaicompat",
		BaseURL:    "http://localhost:11435/v1",
		Model:      "qwen2.5-coder:7b",
		HTTPClient: deniedHTTP,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := client.ListModels(ctx); !errors.Is(err, errCapDenied) {
		t.Fatalf("ListModels err = %v, want %v", err, errCapDenied)
	}
	if err := client.Ping(ctx); !errors.Is(err, errCapDenied) {
		t.Fatalf("Ping err = %v, want %v", err, errCapDenied)
	}
	if _, err := client.Generate(ctx, Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}}); !errors.Is(err, errCapDenied) {
		t.Fatalf("Generate err = %v, want %v", err, errCapDenied)
	}

	// Verify ListModels decodes cleanly when the capability-scoped transport permits the host.
	allowedHTTP := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/v1/models" {
				t.Fatalf("unexpected path: %s", req.URL.Path)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"qwen3-8b"},{"id":"gemma3-4b"}]}`)),
			}, nil
		}),
	}
	okClient, err := New(ctx, Config{
		Provider:   "kronk",
		BaseURL:    "http://localhost:11435/v1",
		HTTPClient: allowedHTTP,
	})
	if err != nil {
		t.Fatalf("New(allowed): %v", err)
	}
	models, err := okClient.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels(allowed): %v", err)
	}
	if len(models) != 2 || models[0] != "gemma3-4b" || models[1] != "qwen3-8b" {
		t.Fatalf("models = %v, want [gemma3-4b qwen3-8b]", models)
	}
}
