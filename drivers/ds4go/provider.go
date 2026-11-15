// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package ds4go adapts local in-process DS4 / GGUF inference engines to
// charm.land/fantasy's Provider and LanguageModel interfaces and registers the
// "ds4go" provider in nimbleterminal.dev/nebula-apps/llm.
//
// Living in a standalone Go submodule keeps heavy C++/CGO/Metal/CUDA weights
// and bindings out of default pure-Go and GOOS=js GOARCH=wasm builds while
// giving ds4go engines full parity with Fantasy's streaming agent and tool
// runner.
package ds4go

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"charm.land/fantasy"
	"nimbleterminal.dev/nebula-apps/llm"
)

// ProviderName is the identifier registered with llm.RegisterProvider.
const ProviderName = "ds4go"

// EventKind tags incremental events emitted by an Engine during Stream.
type EventKind string

const (
	EventReasoningDelta EventKind = "reasoning_delta"
	EventTextDelta      EventKind = "text_delta"
	EventToolCall       EventKind = "tool_call"
)

// StreamEvent represents one incremental token delta or tool call emitted by a
// local ds4go Engine.
type StreamEvent struct {
	Kind      EventKind
	Delta     string
	ToolID    string
	ToolName  string
	ToolInput string
}

// TurnMessage represents a normalized conversation message passed to Engine.
type TurnMessage struct {
	Role       string
	Content    string
	Images     []ImageAttachment
	ToolCalls  []ToolInvocation
	ToolResult *ToolOutput
}

// ImageAttachment carries raw image bytes (e.g. PNG viewport captures) for
// multimodal local vision models.
type ImageAttachment struct {
	Data      []byte
	MediaType string
}

// ToolInvocation records an assistant tool call in conversation history.
type ToolInvocation struct {
	ID    string
	Name  string
	Input string
}

// ToolOutput records a tool execution result fed back into the next turn.
type ToolOutput struct {
	CallID  string
	Name    string
	Content string
	IsError bool
}

// ToolSpec exposes a JSON-Schema function definition to grammar-constrained or
// native tool-calling local models.
type ToolSpec struct {
	Name        string
	Description string
	Parameters  map[string]any
	Required    []string
}

// InferenceRequest contains the full prompt, sampling parameters, optional
// activation-steering scale, and tool schemas for a single Engine generation.
type InferenceRequest struct {
	Model           string
	Messages        []TurnMessage
	Tools           []ToolSpec
	DisableTools    bool
	MaxOutputTokens int
	Temperature     *float64
	TopP            *float64
	TopK            *int64
	SteeringScale   *float64
	Metadata        map[string]string
}

// InferenceResult reports token accounting and stop reason once Engine.Stream completes.
type InferenceResult struct {
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	HitTokenLimit   bool
}

// Engine is the minimal local-inference contract that any ds4go model runner
// implements to plug into Fantasy and Nebula agent nodes.
type Engine interface {
	Stream(ctx context.Context, req InferenceRequest, emit func(StreamEvent) error) (InferenceResult, error)
}

// Opener resolves or opens an Engine for modelID and llm.Config.
type Opener func(ctx context.Context, modelID string, cfg llm.Config) (Engine, error)

// StaticOpener wraps an already-loaded Engine (for example a shared 128 GB
// quantized model resident in unified memory) into an Opener.
func StaticOpener(eng Engine) Opener {
	return func(_ context.Context, _ string, _ llm.Config) (Engine, error) {
		if eng == nil {
			return nil, errors.New("ds4go: nil Engine passed to StaticOpener")
		}
		return eng, nil
	}
}

// Register installs "ds4go" into llm's global provider registry backed by opener.
func Register(opener Opener) {
	if opener == nil {
		panic("ds4go: Register called with nil Opener")
	}
	llm.RegisterProvider(ProviderName, func(cfg llm.Config) (fantasy.Provider, error) {
		return NewProvider(opener, cfg), nil
	})
}

// Provider implements fantasy.Provider on top of a ds4go Opener.
type Provider struct {
	opener Opener
	cfg    llm.Config
}

// NewProvider creates a fantasy.Provider backed by opener and cfg.
func NewProvider(opener Opener, cfg llm.Config) *Provider {
	return &Provider{opener: opener, cfg: cfg}
}

// Name implements fantasy.Provider.
func (p *Provider) Name() string { return ProviderName }

// LanguageModel implements fantasy.Provider.
func (p *Provider) LanguageModel(ctx context.Context, modelID string) (fantasy.LanguageModel, error) {
	if p.opener == nil {
		return nil, errors.New("ds4go: provider initialized without Opener")
	}
	eng, err := p.opener(ctx, modelID, p.cfg)
	if err != nil {
		return nil, fmt.Errorf("ds4go: open model %q: %w", modelID, err)
	}
	if eng == nil {
		return nil, fmt.Errorf("ds4go: opener returned nil Engine for %q", modelID)
	}
	return &languageModel{
		modelID: modelID,
		eng:     eng,
		cfg:     p.cfg,
	}, nil
}

type languageModel struct {
	modelID string
	eng     Engine
	cfg     llm.Config
}

func (m *languageModel) Provider() string { return ProviderName }
func (m *languageModel) Model() string    { return m.modelID }

func (m *languageModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	req := m.translateCall(call)

	var textBuf, reasonBuf strings.Builder
	var toolCalls []fantasy.ToolCallContent
	callSeq := 0

	res, err := m.eng.Stream(ctx, req, func(ev StreamEvent) error {
		switch ev.Kind {
		case EventReasoningDelta:
			reasonBuf.WriteString(ev.Delta)
		case EventTextDelta:
			textBuf.WriteString(ev.Delta)
		case EventToolCall:
			callSeq++
			id := ev.ToolID
			if id == "" {
				id = fmt.Sprintf("ds4-call-%d", callSeq)
			}
			input := ev.ToolInput
			if strings.TrimSpace(input) == "" {
				input = "{}"
			}
			toolCalls = append(toolCalls, fantasy.ToolCallContent{
				ToolCallID: id,
				ToolName:   ev.ToolName,
				Input:      input,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	var content fantasy.ResponseContent
	if reasonBuf.Len() > 0 {
		content = append(content, fantasy.ReasoningContent{Text: reasonBuf.String()})
	}
	for _, tc := range toolCalls {
		content = append(content, tc)
	}
	if textBuf.Len() > 0 {
		content = append(content, fantasy.TextContent{Text: textBuf.String()})
	}

	finish := fantasy.FinishReasonStop
	switch {
	case len(toolCalls) > 0:
		finish = fantasy.FinishReasonToolCalls
	case res.HitTokenLimit:
		finish = fantasy.FinishReasonLength
	}

	return &fantasy.Response{
		Content:      content,
		FinishReason: finish,
		Usage: fantasy.Usage{
			InputTokens:     res.InputTokens,
			OutputTokens:    res.OutputTokens,
			TotalTokens:     res.InputTokens + res.OutputTokens,
			ReasoningTokens: res.ReasoningTokens,
		},
	}, nil
}

func (m *languageModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req := m.translateCall(call)

	return func(yield func(fantasy.StreamPart) bool) {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeWarnings}) {
			return
		}

		subCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		errStopped := errors.New("stream consumer stopped")
		reasonOpen := false
		textOpen := false
		toolCount := 0

		closeBlocks := func() bool {
			if reasonOpen {
				reasonOpen = false
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningEnd, ID: "ds4-reason"}) {
					return false
				}
			}
			if textOpen {
				textOpen = false
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "ds4-text"}) {
					return false
				}
			}
			return true
		}

		res, err := m.eng.Stream(subCtx, req, func(ev StreamEvent) error {
			switch ev.Kind {
			case EventReasoningDelta:
				if ev.Delta == "" {
					return nil
				}
				if !reasonOpen {
					reasonOpen = true
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: "ds4-reason"}) {
						cancel()
						return errStopped
					}
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: "ds4-reason", Delta: ev.Delta}) {
					cancel()
					return errStopped
				}

			case EventTextDelta:
				if ev.Delta == "" {
					return nil
				}
				if reasonOpen {
					reasonOpen = false
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningEnd, ID: "ds4-reason"}) {
						cancel()
						return errStopped
					}
				}
				if !textOpen {
					textOpen = true
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "ds4-text"}) {
						cancel()
						return errStopped
					}
				}
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "ds4-text", Delta: ev.Delta}) {
					cancel()
					return errStopped
				}

			case EventToolCall:
				if !closeBlocks() {
					cancel()
					return errStopped
				}
				toolCount++
				id := ev.ToolID
				if id == "" {
					id = fmt.Sprintf("ds4-call-%d", toolCount)
				}
				input := ev.ToolInput
				if strings.TrimSpace(input) == "" {
					input = "{}"
				}
				if !yield(fantasy.StreamPart{
					Type:          fantasy.StreamPartTypeToolCall,
					ID:            id,
					ToolCallName:  ev.ToolName,
					ToolCallInput: input,
				}) {
					cancel()
					return errStopped
				}
			}
			return nil
		})

		if errors.Is(err, errStopped) {
			return
		}
		if err != nil {
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: err})
			return
		}
		if !closeBlocks() {
			return
		}

		finish := fantasy.FinishReasonStop
		switch {
		case toolCount > 0:
			finish = fantasy.FinishReasonToolCalls
		case res.HitTokenLimit:
			finish = fantasy.FinishReasonLength
		}

		yield(fantasy.StreamPart{
			Type:         fantasy.StreamPartTypeFinish,
			FinishReason: finish,
			Usage: fantasy.Usage{
				InputTokens:     res.InputTokens,
				OutputTokens:    res.OutputTokens,
				TotalTokens:     res.InputTokens + res.OutputTokens,
				ReasoningTokens: res.ReasoningTokens,
			},
		})
	}, nil
}

func (m *languageModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, errors.New("ds4go: GenerateObject not implemented")
}

func (m *languageModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, errors.New("ds4go: StreamObject not implemented")
}

func (m *languageModel) translateCall(call fantasy.Call) InferenceRequest {
	req := InferenceRequest{
		Model:        m.modelID,
		Temperature:  call.Temperature,
		TopP:         call.TopP,
		TopK:         call.TopK,
		DisableTools: call.ToolChoice != nil && *call.ToolChoice == fantasy.ToolChoiceNone,
	}
	if call.MaxOutputTokens != nil && *call.MaxOutputTokens > 0 {
		req.MaxOutputTokens = int(*call.MaxOutputTokens)
	}

	if len(m.cfg.Headers) > 0 || len(call.Headers) > 0 {
		req.Metadata = make(map[string]string, len(m.cfg.Headers)+len(call.Headers))
		for k, v := range m.cfg.Headers {
			req.Metadata[k] = v
		}
		for k, v := range call.Headers {
			req.Metadata[k] = v
		}
		if rawScale, ok := req.Metadata["x-ds4-steering-scale"]; ok {
			if sc, err := strconv.ParseFloat(strings.TrimSpace(rawScale), 64); err == nil {
				req.SteeringScale = &sc
			}
		}
	}

	if !req.DisableTools {
		for _, t := range call.Tools {
			ft, ok := t.(fantasy.FunctionTool)
			if !ok {
				continue
			}
			var schema struct {
				Properties map[string]any `json:"properties"`
				Required   []string       `json:"required"`
			}
			if len(ft.InputSchema) > 0 {
				if rawBytes, err := json.Marshal(ft.InputSchema); err == nil {
					_ = json.Unmarshal(rawBytes, &schema)
				}
			}
			req.Tools = append(req.Tools, ToolSpec{
				Name:        ft.Name,
				Description: ft.Description,
				Parameters:  schema.Properties,
				Required:    schema.Required,
			})
		}
	}

	toolNames := make(map[string]string)
	for _, msg := range call.Prompt {
		switch msg.Role {
		case fantasy.MessageRoleSystem:
			var sb strings.Builder
			for _, part := range msg.Content {
				if tp, ok := part.(fantasy.TextPart); ok {
					sb.WriteString(tp.Text)
				}
			}
			req.Messages = append(req.Messages, TurnMessage{Role: "system", Content: sb.String()})

		case fantasy.MessageRoleUser:
			tm := TurnMessage{Role: "user"}
			var sb strings.Builder
			for _, part := range msg.Content {
				switch p := part.(type) {
				case fantasy.TextPart:
					sb.WriteString(p.Text)
				case fantasy.FilePart:
					tm.Images = append(tm.Images, ImageAttachment{
						Data:      p.Data,
						MediaType: p.MediaType,
					})
				}
			}
			tm.Content = sb.String()
			req.Messages = append(req.Messages, tm)

		case fantasy.MessageRoleAssistant:
			tm := TurnMessage{Role: "assistant"}
			var sb strings.Builder
			for _, part := range msg.Content {
				switch p := part.(type) {
				case fantasy.TextPart:
					sb.WriteString(p.Text)
				case fantasy.ToolCallPart:
					toolNames[p.ToolCallID] = p.ToolName
					tm.ToolCalls = append(tm.ToolCalls, ToolInvocation{
						ID:    p.ToolCallID,
						Name:  p.ToolName,
						Input: p.Input,
					})
				}
			}
			tm.Content = sb.String()
			req.Messages = append(req.Messages, tm)

		case fantasy.MessageRoleTool:
			for _, part := range msg.Content {
				tr, ok := part.(fantasy.ToolResultPart)
				if !ok {
					continue
				}
				outText := ""
				isErr := false
				switch out := tr.Output.(type) {
				case fantasy.ToolResultOutputContentText:
					outText = out.Text
				case fantasy.ToolResultOutputContentError:
					isErr = true
					if out.Error != nil {
						outText = out.Error.Error()
					}
				}
				req.Messages = append(req.Messages, TurnMessage{
					Role: "tool",
					ToolResult: &ToolOutput{
						CallID:  tr.ToolCallID,
						Name:    toolNames[tr.ToolCallID],
						Content: outText,
						IsError: isErr,
					},
				})
			}
		}
	}

	return req
}
