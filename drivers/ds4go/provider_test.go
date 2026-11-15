// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package ds4go_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"nimbleterminal.dev/nebula-apps/drivers/ds4go"
	"nimbleterminal.dev/nebula-apps/llm"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
)

type fakeDS4Engine struct {
	mu            sync.Mutex
	calls         int
	steeringScale float64
}

func (e *fakeDS4Engine) Stream(_ context.Context, req ds4go.InferenceRequest, emit func(ds4go.StreamEvent) error) (ds4go.InferenceResult, error) {
	e.mu.Lock()
	e.calls++
	step := e.calls
	if req.SteeringScale != nil {
		e.steeringScale = *req.SteeringScale
	}
	e.mu.Unlock()

	switch step {
	case 1:
		if err := emit(ds4go.StreamEvent{Kind: ds4go.EventReasoningDelta, Delta: "Planning DS4 local SVG draft..."}); err != nil {
			return ds4go.InferenceResult{}, err
		}
		if err := emit(ds4go.StreamEvent{
			Kind:      ds4go.EventToolCall,
			ToolID:    "call-1",
			ToolName:  "svg_append",
			ToolInput: `{"chunk":"<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 120 80\">\n  <circle cx=\"60\" cy=\"40\" r=\"28\" fill=\"#38bdf8\"/>\n</svg>"}`,
		}); err != nil {
			return ds4go.InferenceResult{}, err
		}
		return ds4go.InferenceResult{InputTokens: 42, OutputTokens: 30, ReasoningTokens: 8}, nil

	case 2:
		if err := emit(ds4go.StreamEvent{
			Kind:      ds4go.EventToolCall,
			ToolID:    "call-2",
			ToolName:  "svg_validate",
			ToolInput: `{}`,
		}); err != nil {
			return ds4go.InferenceResult{}, err
		}
		return ds4go.InferenceResult{InputTokens: 64, OutputTokens: 12}, nil

	default:
		if err := emit(ds4go.StreamEvent{Kind: ds4go.EventTextDelta, Delta: "Completed local DS4 SVG render."}); err != nil {
			return ds4go.InferenceResult{}, err
		}
		return ds4go.InferenceResult{InputTokens: 80, OutputTokens: 10}, nil
	}
}

func TestDS4GoProviderPlugsIntoLLMAndRunsSVGTools(t *testing.T) {
	eng := &fakeDS4Engine{}
	ds4go.Register(ds4go.StaticOpener(eng))

	if host := llm.TargetHost(llm.Config{Provider: "ds4go", Model: "deepseek-r1-q4"}); host != "" {
		t.Fatalf("TargetHost(ds4go) = %q, want empty (in-process engine needs zero net capability)", host)
	}

	draft := svgdoc.NewDraft()
	tools := svgdoc.BuildTools(draft, svgdoc.ToolOptions{})

	ctx := context.Background()
	client, err := llm.New(ctx, llm.Config{
		Provider: "ds4go",
		Model:    "ds4-svg-local-q4",
		Headers: map[string]string{
			"x-ds4-steering-scale": "0.75",
		},
	}, tools...)
	if err != nil {
		t.Fatalf("llm.New(ds4go): %v", err)
	}

	var reasoning, text strings.Builder
	var toolOrder []string
	err = client.Stream(ctx, llm.Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: svgdoc.ToolModeSystemPrompt},
			{Role: llm.RoleUser, Content: "draw a cyan circle"},
		},
	}, llm.Handlers{
		OnReasoning: func(s string) { reasoning.WriteString(s) },
		OnText:      func(s string) { text.WriteString(s) },
		OnToolCall:  func(name, _ string) { toolOrder = append(toolOrder, name) },
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	if !svgdoc.Validate(draft.Bytes()).Valid {
		t.Fatalf("expected valid SVG in draft, got: %s", draft.Snapshot())
	}
	if len(toolOrder) != 2 || toolOrder[0] != "svg_append" || toolOrder[1] != "svg_validate" {
		t.Fatalf("toolOrder = %v, want [svg_append svg_validate]", toolOrder)
	}
	if !strings.Contains(reasoning.String(), "Planning DS4") || !strings.Contains(text.String(), "Completed local DS4") {
		t.Fatalf("unexpected stream output: reasoning=%q text=%q", reasoning.String(), text.String())
	}
	if eng.steeringScale != 0.75 {
		t.Fatalf("steeringScale = %v, want 0.75", eng.steeringScale)
	}
}
