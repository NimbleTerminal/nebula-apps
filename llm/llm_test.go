// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestOpenAICompatToolSchemaWireFormatAndLogging(t *testing.T) {
	ctx := context.Background()

	var logBuf bytes.Buffer
	SetLogWriter(&logBuf)
	defer SetLogWriter(nil)

	var capturedBody []byte
	httpClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var err error
			capturedBody, err = io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			sse := "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}, nil
		}),
	}

	// Include both a flat property map AND a legacy wrapped {"type":"object","properties":...}
	// to verify normalizeToolParameters prevents double-wrapping on Kronk / OpenAI endpoints.
	client, err := New(ctx, Config{
		Provider:   "kronk",
		BaseURL:    "http://localhost:11435/v1",
		Model:      "qwen3-coder",
		HTTPClient: httpClient,
	},
		Tool{
			Name:        "flat_tool",
			Description: "flat properties map",
			Parameters: map[string]any{
				"commands": map[string]any{"type": "string"},
			},
			Required: []string{"commands"},
			Run:      func(context.Context, string) (string, error) { return "ok", nil },
		},
		Tool{
			Name:        "wrapped_tool",
			Description: "wrapped JSON schema",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"count": map[string]any{"type": "integer"},
				},
				"required": []string{"count"},
			},
			Run: func(context.Context, string) (string, error) { return "ok", nil },
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := client.Stream(ctx, Request{
		Messages: []Message{{Role: RoleUser, Content: "draw"}},
	}, Handlers{}); err != nil {
		t.Fatalf("Stream: %v", err)
	}

	// Strict Kronk-style Go struct unmarshal check: every entry in parameters.properties
	// MUST unmarshal into a JSON object struct (never a bare string like `"type": "object"`).
	var wireReq struct {
		Tools []struct {
			Type     string `json:"type"`
			Function struct {
				Name       string `json:"name"`
				Parameters struct {
					Type       string `json:"type"`
					Properties map[string]struct {
						Type string `json:"type"`
					} `json:"properties"`
					Required []string `json:"required"`
				} `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(capturedBody, &wireReq); err != nil {
		t.Fatalf("wire tool schema failed strict Go struct unmarshaling: %v\nbody=%s", err, string(capturedBody))
	}
	if len(wireReq.Tools) != 2 {
		t.Fatalf("expected 2 tools on wire, got %d", len(wireReq.Tools))
	}
	if wireReq.Tools[0].Function.Parameters.Properties["commands"].Type != "string" {
		t.Fatalf("unexpected flat_tool schema: %+v", wireReq.Tools[0])
	}
	if wireReq.Tools[1].Function.Parameters.Properties["count"].Type != "integer" {
		t.Fatalf("unexpected wrapped_tool schema: %+v", wireReq.Tools[1])
	}
	if !strings.Contains(logBuf.String(), "[llm.stream]") || !strings.Contains(logBuf.String(), "[llm.finish]") {
		t.Fatalf("expected structured log entries, got:\n%s", logBuf.String())
	}
}

func TestLeakedQwenFunctionXMLToolRecovery(t *testing.T) {
	ctx := context.Background()

	var (
		turn      int
		listed    int
		savedName string
		savedBody string
	)
	client, err := New(ctx, Config{
		Provider:  "mock",
		Model:     "qwen3-coder:30b",
		MaxRounds: 6,
		MockResponder: func(_ context.Context, _ string, _ fantasy.Call) (MockTurn, error) {
			turn++
			switch turn {
			case 1:
				// Exact failure mode observed from qwen3-coder:30b on Ollama:
				// bare <function=...> emitted without outer <tool_call>...</tool_call>.
				return MockTurn{
					Text: "I'll save those parametric CAD modules to the library for future use.\n\n<function=lib_list>\n</function>",
				}, nil
			case 2:
				return MockTurn{
					Text: "<function=lib_write>\n<parameter=module>\ngears.ratio_3_1\n</parameter>\n<parameter=content>\nlocal M = {}\nreturn M\n</parameter>\n</function>",
				}, nil
			default:
				return MockTurn{
					Text: "Saved gears.ratio_3_1 to the parametric library.",
				}, nil
			}
		},
	},
		Tool{
			Name:        "lib_list",
			Description: "list modules",
			Parameters:  map[string]any{},
			Run: func(context.Context, string) (string, error) {
				listed++
				return "std.gears, std.fasteners", nil
			},
		},
		Tool{
			Name:        "lib_write",
			Description: "save module",
			Parameters: map[string]any{
				"module":  map[string]any{"type": "string"},
				"content": map[string]any{"type": "string"},
			},
			Required: []string{"module", "content"},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					Module  string `json:"module"`
					Content string `json:"content"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				savedName = p.Module
				savedBody = p.Content
				return "Saved " + p.Module, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var toolCalls []string
	if err := client.Stream(ctx, Request{
		Messages: []Message{{Role: RoleUser, Content: "save those modules"}},
	}, Handlers{
		OnToolCall: func(name, _ string) {
			toolCalls = append(toolCalls, name)
		},
	}); err != nil {
		t.Fatalf("Stream: %v", err)
	}

	if listed != 1 || savedName != "gears.ratio_3_1" || !strings.Contains(savedBody, "return M") {
		t.Fatalf("expected leaked XML tool calls to execute (listed=%d savedName=%q savedBody=%q)", listed, savedName, savedBody)
	}
	if len(toolCalls) != 2 || toolCalls[0] != "lib_list" || toolCalls[1] != "lib_write" {
		t.Fatalf("unexpected OnToolCall sequence: %v", toolCalls)
	}
}
