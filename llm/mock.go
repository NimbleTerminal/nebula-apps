// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"strings"

	"charm.land/fantasy"
	"nimbleterminal.dev/ntsvg/stage"
)

// MockTurn describes a single deterministic response step returned by a
// MockResponderFunc (either plain text/reasoning or tool invocations).
type MockTurn struct {
	Reasoning string
	Text      string
	ToolCalls []MockToolCall
}

// MockToolCall triggers a tool invocation during a scripted mock turn.
type MockToolCall struct {
	ID    string
	Name  string
	Input string
}

// MockResponderFunc computes a deterministic MockTurn for a fantasy.Call.
type MockResponderFunc func(ctx context.Context, modelID string, call fantasy.Call) (MockTurn, error)

type mockProvider struct {
	responder MockResponderFunc
}

// NewMockProvider constructs an offline fantasy.Provider backed by responder
// (or the built-in procedural SVG responder when responder is nil).
func NewMockProvider(responder MockResponderFunc) fantasy.Provider {
	return &mockProvider{responder: responder}
}

func buildMockProvider(cfg Config) (fantasy.Provider, error) {
	return NewMockProvider(cfg.MockResponder), nil
}

func (p *mockProvider) Name() string { return "mock" }

func (p *mockProvider) LanguageModel(_ context.Context, modelID string) (fantasy.LanguageModel, error) {
	if strings.TrimSpace(modelID) == "" {
		modelID = DefaultMockModel
	}
	resp := p.responder
	if resp == nil {
		resp = defaultMockResponder
	}
	return &mockLanguageModel{
		modelID:   modelID,
		responder: resp,
	}, nil
}

type mockLanguageModel struct {
	modelID   string
	responder MockResponderFunc
}

func (m *mockLanguageModel) Provider() string { return "mock" }
func (m *mockLanguageModel) Model() string    { return m.modelID }

func (m *mockLanguageModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	turn, err := m.responder(ctx, m.modelID, call)
	if err != nil {
		return nil, err
	}
	return turnToResponse(call, turn), nil
}

func (m *mockLanguageModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	turn, err := m.responder(ctx, m.modelID, call)
	if err != nil {
		return nil, err
	}
	resp := turnToResponse(call, turn)

	return func(yield func(fantasy.StreamPart) bool) {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeWarnings}) {
			return
		}
		if turn.Reasoning != "" {
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningStart, ID: "mock-reason-1"}) {
				return
			}
			for _, chunk := range splitChunks(turn.Reasoning, 48) {
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningDelta, ID: "mock-reason-1", Delta: chunk}) {
					return
				}
			}
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeReasoningEnd, ID: "mock-reason-1"}) {
				return
			}
		}
		for idx, tc := range turn.ToolCalls {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("mock-call-%d", idx+1)
			}
			if !yield(fantasy.StreamPart{
				Type:          fantasy.StreamPartTypeToolCall,
				ID:            id,
				ToolCallName:  tc.Name,
				ToolCallInput: tc.Input,
			}) {
				return
			}
		}
		if turn.Text != "" {
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "mock-text-1"}) {
				return
			}
			for _, chunk := range splitChunks(turn.Text, 64) {
				if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "mock-text-1", Delta: chunk}) {
					return
				}
			}
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "mock-text-1"}) {
				return
			}
		}
		yield(fantasy.StreamPart{
			Type:         fantasy.StreamPartTypeFinish,
			Usage:        resp.Usage,
			FinishReason: resp.FinishReason,
		})
	}, nil
}

func (m *mockLanguageModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, errors.New("llm/mock: GenerateObject not implemented")
}

func (m *mockLanguageModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, errors.New("llm/mock: StreamObject not implemented")
}

func turnToResponse(call fantasy.Call, turn MockTurn) *fantasy.Response {
	var content fantasy.ResponseContent
	if turn.Reasoning != "" {
		content = append(content, fantasy.ReasoningContent{Text: turn.Reasoning})
	}
	for idx, tc := range turn.ToolCalls {
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("mock-call-%d", idx+1)
		}
		content = append(content, fantasy.ToolCallContent{
			ToolCallID: id,
			ToolName:   tc.Name,
			Input:      tc.Input,
		})
	}
	if turn.Text != "" {
		content = append(content, fantasy.TextContent{Text: turn.Text})
	}

	finish := fantasy.FinishReasonStop
	if len(turn.ToolCalls) > 0 {
		finish = fantasy.FinishReasonToolCalls
	}

	inChars := 0
	for _, msg := range call.Prompt {
		for _, p := range msg.Content {
			if tp, ok := p.(fantasy.TextPart); ok {
				inChars += len(tp.Text)
			}
		}
	}
	outChars := len(turn.Text) + len(turn.Reasoning)
	for _, tc := range turn.ToolCalls {
		outChars += len(tc.Input)
	}
	inTok := int64(max(1, inChars/4))
	outTok := int64(max(1, outChars/4))

	return &fantasy.Response{
		Content:      content,
		FinishReason: finish,
		Usage: fantasy.Usage{
			InputTokens:     inTok,
			OutputTokens:    outTok,
			TotalTokens:     inTok + outTok,
			ReasoningTokens: int64(len(turn.Reasoning) / 4),
		},
	}
}

func splitChunks(s string, size int) []string {
	if s == "" || size <= 0 {
		return nil
	}
	var out []string
	for len(s) > size {
		cut := size
		// Avoid splitting mid-UTF-8 sequence.
		for cut > 0 && (s[cut]&0xC0) == 0x80 {
			cut--
		}
		if cut == 0 {
			cut = size
		}
		out = append(out, s[:cut])
		s = s[cut:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

// defaultMockResponder powers deterministic --no-engine / "provider: mock"
// sessions:
//   - When image attachments are present without SVG tools, it behaves like a
//     multimodal vision critic and returns a structured critique verdict.
//   - When svg_append / svg_validate tools are bound, it drives the real tool
//     loop step-by-step (append -> validate -> finish).
//   - Otherwise, it emits standalone SVG XML directly for tool-free pipelines.
func defaultMockResponder(_ context.Context, modelID string, call fantasy.Call) (MockTurn, error) {
	promptText, hasImage, lastToolName, lastToolOut := inspectCallPrompt(call.Prompt)

	hasAppend := hasToolNamed(call.Tools, "svg_append") && (call.ToolChoice == nil || *call.ToolChoice != fantasy.ToolChoiceNone)
	hasValidate := hasToolNamed(call.Tools, "svg_validate") && (call.ToolChoice == nil || *call.ToolChoice != fantasy.ToolChoiceNone)

	if hasImage && !hasAppend {
		return MockTurn{
			Reasoning: "Inspecting rasterized frame contrast, viewBox framing, and stroke balance.",
			Text:      `{"approved": true, "critique": "APPROVED: Clean composition, balanced contrast, and crisp geometry within the viewBox."}`,
		}, nil
	}

	svgMarkup := synthesizeMockSVG(promptText, modelID)

	if hasAppend {
		switch lastToolName {
		case "":
			var argBuf bytes.Buffer
			enc := json.NewEncoder(&argBuf)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(struct {
				Chunk string `json:"chunk"`
			}{Chunk: svgMarkup})
			return MockTurn{
				Reasoning: "Drafting procedural vector geometry with ntsvg/stage.",
				ToolCalls: []MockToolCall{{
					ID:    "mock-append-1",
					Name:  "svg_append",
					Input: strings.TrimSpace(argBuf.String()),
				}},
			}, nil
		case "svg_append":
			if hasValidate {
				return MockTurn{
					Reasoning: "Validating XML structure and oksvg rasterization.",
					ToolCalls: []MockToolCall{{
						ID:    "mock-validate-1",
						Name:  "svg_validate",
						Input: `{}`,
					}},
				}, nil
			}
			return MockTurn{Text: "Drafted SVG successfully."}, nil
		default:
			if strings.HasPrefix(lastToolOut, "Valid:") || !strings.HasPrefix(lastToolOut, "Invalid:") {
				return MockTurn{Text: "Validated and finalized SVG composition."}, nil
			}
		}
	}

	return MockTurn{
		Reasoning: "Synthesizing standalone SVG document for tool-free node pipeline.",
		Text:      svgMarkup,
	}, nil
}

func inspectCallPrompt(prompt fantasy.Prompt) (lastUserText string, hasImage bool, lastToolName, lastToolOut string) {
	for _, msg := range prompt {
		switch msg.Role {
		case fantasy.MessageRoleUser:
			for _, part := range msg.Content {
				switch p := part.(type) {
				case fantasy.TextPart:
					if strings.TrimSpace(p.Text) != "" {
						lastUserText = p.Text
					}
				case fantasy.FilePart:
					if strings.HasPrefix(p.MediaType, "image/") {
						hasImage = true
					}
				}
			}
		case fantasy.MessageRoleTool:
			for _, part := range msg.Content {
				if tr, ok := part.(fantasy.ToolResultPart); ok {
					lastToolName = resolveToolName(prompt, tr.ToolCallID)
					if txt, ok := tr.Output.(fantasy.ToolResultOutputContentText); ok {
						lastToolOut = txt.Text
					}
				}
			}
		}
	}
	return lastUserText, hasImage, lastToolName, lastToolOut
}

func resolveToolName(prompt fantasy.Prompt, callID string) string {
	for _, msg := range prompt {
		if msg.Role != fantasy.MessageRoleAssistant {
			continue
		}
		for _, part := range msg.Content {
			if tc, ok := part.(fantasy.ToolCallPart); ok && tc.ToolCallID == callID {
				return tc.ToolName
			}
		}
	}
	return "tool"
}

func hasToolNamed(tools []fantasy.Tool, target string) bool {
	for _, t := range tools {
		if ft, ok := t.(fantasy.FunctionTool); ok && ft.Name == target {
			return true
		}
	}
	return false
}

func synthesizeMockSVG(prompt, modelID string) string {
	lower := strings.ToLower(prompt + " " + modelID)
	if strings.Contains(lower, "chart") || strings.Contains(lower, "bar") || strings.Contains(lower, "revenue") {
		return stage.NewChart(480, 320).
			SetTitle("Nebula SVGPad — Mock Telemetry").
			SetBackground("#0f172a").
			SetLabels("T1", "T2", "T3", "T4").
			AddSeries("Local", "#38bdf8", 18, 29, 24, 37).
			AddSeries("Hosted", "#f472b6", 14, 22, 31, 34).
			BarStage().
			ToSVG()
	}

	h := fnv.New32a()
	_, _ = h.Write([]byte(prompt + "|" + modelID))
	seed := h.Sum32()

	palettes := [][4]string{
		{"#0b1021", "#38bdf8", "#f472b6", "#facc15"},
		{"#111827", "#34d399", "#60a5fa", "#fbbf24"},
		{"#1e1b4b", "#a78bfa", "#fb7185", "#2dd4bf"},
	}
	pal := palettes[int(seed)%len(palettes)]
	petals := 6 + int(seed%7)

	st := stage.New(480, 320).
		Background(pal[0]).
		SetTitle("Nebula SVGPad Mock Composition")

	cx, cy := 240.0, 152.0
	st.Circle(cx, cy, 112, stage.Stroke(pal[1], 1.5).WithOpacity(0.35))
	st.Circle(cx, cy, 78, stage.Stroke(pal[2], 1.5).WithDash("6 4").WithOpacity(0.55))

	for i := 0; i < petals; i++ {
		angle := (2 * math.Pi * float64(i)) / float64(petals)
		px := cx + 64*math.Cos(angle)
		py := cy + 64*math.Sin(angle)
		color := pal[1+(i%2)]
		st.Circle(px, py, 34, stage.Fill(color).WithOpacity(0.28).WithStroke(color, 2))
		st.Line(cx, cy, px, py, stage.Stroke(pal[3], 1.5).WithOpacity(0.65))
	}
	st.Circle(cx, cy, 16, stage.Fill(pal[3]))

	label := strings.TrimSpace(prompt)
	if label == "" {
		label = "nebula svgpad"
	}
	if len(label) > 42 {
		label = label[:39] + "..."
	}
	st.Text(cx, 298, label, stage.Fill("#e2e8f0").WithFont("sans-serif", 14).WithAnchor("middle"))
	return st.ToSVG()
}
