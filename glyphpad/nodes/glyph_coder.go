// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"charm.land/fantasy"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/glyphpad/glyphdoc"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/llm"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// GlyphCoderID identifies the Unicode/Braille glyph art authoring LLM node.
var GlyphCoderID = nodegraph.MustParseTypeID("agent/glyph-coder@1")

var smallGlyphModelTokens = []string{
	"0.5b", "0.6b", "1b", "1.5b", "1.7b", "2b", "3b", "4b", "7b", "8b", "mini", "nano",
}

// GlyphCoderDescriptor returns the NodeDescriptor for agent/glyph-coder@1.
func GlyphCoderDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          GlyphCoderID,
			Description: "Generates and refines multi-color Unicode & Braille glyph art via charm.land/fantasy (supporting live incremental JSON streaming for small local models and glyph_* tools for tool-capable models).",
			Inlets: []nodegraph.PortDef{
				{Name: "prompt", Type: nodegraph.TypeString, Description: "Natural-language prompt starting a new glyph artwork or edit turn (hot)."},
				{Name: "repair", Type: nodegraph.TypeString, Description: "Line-mapped glyph compiler/bounds diagnostic triggering a repair turn (hot)."},
				{Name: "critique", Type: nodegraph.TypeString, Description: "Spatial vision critic feedback triggering a refinement turn (hot)."},
				{Name: "spec", Type: nodegraph.TypeString, Description: "Latest validated .glyph.json preset state for stateful edits (cold)."},
				{Name: "system", Type: nodegraph.TypeString, Description: "Optional system prompt override (cold)."},
				{Name: "temperature", Type: nodegraph.TypeNumber, Description: "Optional sampling temperature override 0..2 (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "glyph", Type: nodegraph.TypeString, Description: "Candidate .glyph.json or .glyph script emitted incrementally as strokes stream and on turn completion."},
				{Name: "stream", Type: nodegraph.TypeString, Description: "Live <think> reasoning, text deltas, and glyph_* tool-call progress."},
				{Name: "usage", Type: nodegraph.TypeJSON, Description: "Token usage, provider/model, mode, and finish reason telemetry."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "provider",
					Type:        nodegraph.ParamString,
					Default:     "mock",
					Description: "LLM provider (mock, openaicompat, kronk, ollama, llamacpp, lmstudio, vllm, openai, anthropic, google, openrouter, ds4go).",
				},
				{
					Name:        "base_url",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional HTTP API base URL.",
				},
				{
					Name:        "api_key",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional explicit API key (prefer environment variables).",
				},
				{
					Name:        "model",
					Type:        nodegraph.ParamString,
					Default:     "mock-glyph-v1",
					Description: "Model identifier.",
				},
				{
					Name:        "mode",
					Type:        nodegraph.ParamString,
					Default:     "auto",
					Enum:        []string{"auto", "raw", "tools"},
					Description: "Authoring mode: raw (JSON {\"canvas\":...,\"description\":...} for small models), tools (live glyph_* tools), or auto.",
				},
				{
					Name:        "width",
					Type:        nodegraph.ParamInt,
					Default:     glyphdoc.DefaultWidth,
					Min:         nodegraph.FloatBound(16),
					Max:         nodegraph.FloatBound(float64(glyphdoc.MaxWidth)),
					Description: "Target glyph canvas width in terminal columns.",
				},
				{
					Name:        "height",
					Type:        nodegraph.ParamInt,
					Default:     glyphdoc.DefaultHeight,
					Min:         nodegraph.FloatBound(6),
					Max:         nodegraph.FloatBound(float64(glyphdoc.MaxHeight)),
					Description: "Target glyph canvas height in terminal rows.",
				},
				{
					Name:        "system",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional custom system prompt.",
				},
				{
					Name:        "temperature",
					Type:        nodegraph.ParamNumber,
					Default:     0.35,
					Min:         nodegraph.FloatBound(0.0),
					Max:         nodegraph.FloatBound(2.0),
					Description: "Sampling temperature.",
				},
				{
					Name:        "max_tokens",
					Type:        nodegraph.ParamInt,
					Default:     4096,
					Min:         nodegraph.FloatBound(64),
					Max:         nodegraph.FloatBound(65536),
					Description: "Maximum output token budget per turn.",
				},
				{
					Name:        "max_rounds",
					Type:        nodegraph.ParamInt,
					Default:     10,
					Min:         nodegraph.FloatBound(1),
					Max:         nodegraph.FloatBound(32),
					Description: "Maximum tool-calling rounds per turn in tools mode.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"prompt":      true,
			"repair":      true,
			"critique":    true,
			"spec":        false,
			"system":      false,
			"temperature": false,
		},
		Factory: newGlyphCoderNode,
	}
}

type glyphTriggerKind string

const (
	glyphTriggerPrompt   glyphTriggerKind = "prompt"
	glyphTriggerRepair   glyphTriggerKind = "repair"
	glyphTriggerCritique glyphTriggerKind = "critique"
)

type glyphCoderJob struct {
	kind        glyphTriggerKind
	prompt      string
	feedback    string
	baseSpec    string
	system      string
	temperature float64
}

type glyphCoderNode struct {
	host          nebula.HostServices
	baseCfg       llm.Config
	mode          string
	width         int
	height        int
	defaultSystem string
	defaultTemp   float64

	mu            sync.Mutex
	activeCancel  context.CancelFunc
	lastPrompt    string
	lastCandidate string
	jobsCh        chan glyphCoderJob
}

func newGlyphCoderNode(init nebula.NodeInit) (nebula.Node, error) {
	mode := strings.ToLower(strings.TrimSpace(init.Params.String("mode", "auto")))
	switch mode {
	case "", "auto", "raw", "tools":
		if mode == "" {
			mode = "auto"
		}
	default:
		return nil, fmt.Errorf("%w: unsupported glyph-coder mode %q", nodegraph.ErrInvalidParam, mode)
	}

	w := int(init.Params.Int("width", int64(glyphdoc.DefaultWidth)))
	h := int(init.Params.Int("height", int64(glyphdoc.DefaultHeight)))
	temp := init.Params.Float("temperature", 0.35)
	cfg := llm.Config{
		Provider:        init.Params.String("provider", "mock"),
		BaseURL:         init.Params.String("base_url", ""),
		APIKey:          init.Params.String("api_key", ""),
		Model:           init.Params.String("model", ""),
		MaxOutputTokens: int(init.Params.Int("max_tokens", 4096)),
		MaxRounds:       int(init.Params.Int("max_rounds", 10)),
		Temperature:     temp,
		MaxRetries:      0,
		HTTPClient:      init.Host.HTTPClient(),
		MockResponder:   makeGlyphMockResponder(w, h),
	}

	return &glyphCoderNode{
		host:          init.Host,
		baseCfg:       cfg,
		mode:          mode,
		width:         w,
		height:        h,
		defaultSystem: init.Params.String("system", ""),
		defaultTemp:   temp,
		jobsCh:        make(chan glyphCoderJob, 8),
	}, nil
}

func (n *glyphCoderNode) OnInput(_ context.Context, inlet string, val nebula.Value, state nebula.InletState, _ nebula.Emitter) error {
	text, ok := val.StringVal()
	if !ok || strings.TrimSpace(text) == "" {
		return nil
	}

	sysOverride := n.defaultSystem
	if sv, ok := state.Get("system"); ok {
		if s, ok := sv.StringVal(); ok && strings.TrimSpace(s) != "" {
			sysOverride = s
		}
	}
	temp := n.defaultTemp
	if tv, ok := state.Get("temperature"); ok {
		if f, ok := tv.Number(); ok && f >= 0 && f <= 2 {
			temp = f
		}
	}
	coldSpec := ""
	if sv, ok := state.Get("spec"); ok {
		if s, ok := sv.StringVal(); ok {
			coldSpec = s
		}
	}

	n.mu.Lock()
	var job glyphCoderJob
	switch inlet {
	case "prompt":
		n.lastPrompt = text
		n.lastCandidate = ""
		if n.activeCancel != nil {
			n.activeCancel()
		}
		drainGlyphJobs(n.jobsCh)
		job = glyphCoderJob{
			kind:        glyphTriggerPrompt,
			prompt:      text,
			baseSpec:    coldSpec,
			system:      sysOverride,
			temperature: temp,
		}
	case "repair":
		base := n.lastCandidate
		if base == "" {
			base = coldSpec
		}
		job = glyphCoderJob{
			kind:        glyphTriggerRepair,
			prompt:      n.lastPrompt,
			feedback:    text,
			baseSpec:    base,
			system:      sysOverride,
			temperature: temp,
		}
	case "critique":
		base := coldSpec
		if base == "" {
			base = n.lastCandidate
		}
		job = glyphCoderJob{
			kind:        glyphTriggerCritique,
			prompt:      n.lastPrompt,
			feedback:    text,
			baseSpec:    base,
			system:      sysOverride,
			temperature: temp,
		}
	default:
		n.mu.Unlock()
		return nil
	}
	n.mu.Unlock()

	select {
	case n.jobsCh <- job:
	default:
		select {
		case <-n.jobsCh:
		default:
		}
		select {
		case n.jobsCh <- job:
		default:
		}
	}
	return nil
}

func drainGlyphJobs(ch chan glyphCoderJob) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (n *glyphCoderNode) Run(ctx context.Context, out nebula.Emitter) error {
	turns := agent.FollowTurns(ctx, func() bool { return len(n.jobsCh) > 0 })
	for {
		select {
		case <-ctx.Done():
			return nil
		case job := <-n.jobsCh:
			turns.Begin()
			err := n.executeJob(ctx, job, out)
			turns.End(err)
			if err != nil {
				if isPolicyViolation(err) {
					return err
				}
				if ctx.Err() != nil {
					return nil
				}
				n.host.Logf("glyph-coder turn error: %v", err)
				_ = emitStringBestEffort(ctx, out, "stream", fmt.Sprintf("[error] %v", err))
			}
		}
	}
}

func (n *glyphCoderNode) executeJob(parentCtx context.Context, job glyphCoderJob, out nebula.Emitter) error {
	turnCtx, turnCancel := context.WithCancel(parentCtx)
	n.mu.Lock()
	n.activeCancel = turnCancel
	n.mu.Unlock()
	defer func() {
		turnCancel()
		n.mu.Lock()
		n.activeCancel = nil
		n.mu.Unlock()
	}()

	resolvedCfg := llm.ResolveConfig(n.baseCfg, nil)
	useTools := resolveGlyphToolsMode(n.mode, resolvedCfg.Model)

	var (
		draft            *glyphdoc.Draft
		tools            []llm.Tool
		lastStreamedHash string
		streamedText     strings.Builder
		streamParser     = glyphdoc.NewStreamParser()
		totalUsage       llm.Usage
		lastFinish       llm.FinishReason
	)

	if useTools {
		initPreset := glyphdoc.Starters()[0]
		initPreset.Width = n.width
		initPreset.Height = n.height
		if strings.TrimSpace(job.baseSpec) != "" {
			if parsed, err := glyphdoc.ParseCandidate(job.baseSpec, "draft"); err == nil {
				parsed.Width = n.width
				parsed.Height = n.height
				if _, cErr := glyphdoc.CompilePreset(parsed); cErr == nil {
					initPreset = parsed
				}
			}
		}
		var err error
		draft, err = glyphdoc.NewDraft(initPreset, func(doc *glyphdoc.Document) {
			if turnCtx.Err() != nil || doc == nil || doc.Hash == lastStreamedHash {
				return
			}
			lastStreamedHash = doc.Hash
			raw, mErr := marshalJSONNoEscape(doc.Preset)
			if mErr == nil {
				_ = emitStringBestEffort(turnCtx, out, "glyph", string(raw))
			}
		})
		if err != nil {
			return err
		}
		lastStreamedHash = draft.Current().Hash
		tools = glyphdoc.BuildTools(draft)
	}

	runCfg := n.baseCfg
	runCfg.Temperature = job.temperature
	client, err := llm.New(turnCtx, runCfg, tools...)
	if err != nil {
		return err
	}

	sysPrompt := strings.TrimSpace(job.system)
	if sysPrompt == "" {
		if useTools {
			sysPrompt = glyphdoc.ToolModeSystemPrompt(n.width, n.height)
		} else {
			sysPrompt = glyphdoc.RawModeSystemPrompt(n.width, n.height)
		}
	}

	userMsg := buildGlyphTurnPrompt(job, useTools, n.width, n.height)
	req := llm.Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: sysPrompt},
			{Role: llm.RoleUser, Content: userMsg},
		},
		MaxTokens:   n.baseCfg.MaxOutputTokens,
		Temperature: job.temperature,
	}

	err = client.Stream(turnCtx, req, llm.Handlers{
		OnReasoning: func(text string) {
			_ = emitStringBestEffort(turnCtx, out, "stream", text)
		},
		OnText: func(text string) {
			streamedText.WriteString(text)
			_ = emitStringBestEffort(turnCtx, out, "stream", text)
			if !useTools && strings.Contains(text, "\n") {
				streamParser.Feed(text)
				if partialCanvas, partialDesc, _ := streamParser.Snapshot(); strings.TrimSpace(partialCanvas) != "" {
					cand := glyphdoc.Preset{
						Width:       n.width,
						Height:      n.height,
						Canvas:      partialCanvas,
						Description: partialDesc,
					}
					if doc, cErr := glyphdoc.CompilePreset(cand); cErr == nil && doc.Hash != lastStreamedHash {
						lastStreamedHash = doc.Hash
						if raw, mErr := marshalJSONNoEscape(doc.Preset); mErr == nil {
							_ = emitStringBestEffort(turnCtx, out, "glyph", string(raw))
						}
					}
				}
			} else if !useTools {
				streamParser.Feed(text)
			}
		},
		OnToolCall: func(name, _ string) {
			_ = emitStringBestEffort(turnCtx, out, "stream", "[tool:"+name+"]\n")
		},
		OnFinish: func(u llm.Usage, f llm.FinishReason) {
			totalUsage.InputTokens += u.InputTokens
			totalUsage.OutputTokens += u.OutputTokens
			totalUsage.ReasoningTokens += u.ReasoningTokens
			lastFinish = f
		},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) && parentCtx.Err() == nil {
			return nil
		}
		return err
	}
	if turnCtx.Err() != nil {
		return nil
	}

	usageBytes, uErr := marshalJSONNoEscape(struct {
		Provider string           `json:"provider"`
		Model    string           `json:"model"`
		Mode     string           `json:"mode"`
		Trigger  glyphTriggerKind `json:"trigger"`
		Usage    llm.Usage        `json:"usage"`
		Finish   llm.FinishReason `json:"finish"`
	}{
		Provider: client.Provider(),
		Model:    client.Model(),
		Mode:     map[bool]string{true: "tools", false: "raw"}[useTools],
		Trigger:  job.kind,
		Usage:    totalUsage,
		Finish:   lastFinish,
	})
	if uErr == nil {
		if jv, jErr := nebula.JSONValue(usageBytes); jErr == nil {
			_ = out.Emit(turnCtx, "usage", jv)
		}
	}

	var candidate string
	if useTools && draft != nil {
		cur := draft.Current()
		if cur != nil {
			raw, mErr := marshalJSONNoEscape(cur.Preset)
			if mErr == nil {
				candidate = string(raw)
			}
			if cur.Hash == lastStreamedHash {
				n.mu.Lock()
				n.lastCandidate = candidate
				n.mu.Unlock()
				return nil
			}
		}
	}
	if candidate == "" {
		candidate = strings.TrimSpace(streamedText.String())
		if parsed, pErr := glyphdoc.ParseCandidate(candidate, ""); pErr == nil {
			parsed.Width = n.width
			parsed.Height = n.height
			if doc, cErr := glyphdoc.CompilePreset(parsed); cErr == nil && doc.Hash == lastStreamedHash {
				n.mu.Lock()
				n.lastCandidate = candidate
				n.mu.Unlock()
				return nil
			}
		}
	}
	if candidate == "" {
		return nil
	}

	n.mu.Lock()
	n.lastCandidate = candidate
	n.mu.Unlock()

	sv, sErr := nebula.StringValue(candidate)
	if sErr != nil {
		return sErr
	}
	return out.Emit(turnCtx, "glyph", sv)
}

func (n *glyphCoderNode) Close() error {
	n.mu.Lock()
	if n.activeCancel != nil {
		n.activeCancel()
	}
	n.mu.Unlock()
	return nil
}

func resolveGlyphToolsMode(mode, modelID string) bool {
	switch mode {
	case "tools":
		return true
	case "raw":
		return false
	default:
		lower := strings.ToLower(modelID)
		for _, tok := range smallGlyphModelTokens {
			if strings.Contains(lower, tok) {
				return false
			}
		}
		return true
	}
}

func buildGlyphTurnPrompt(job glyphCoderJob, useTools bool, width, height int) string {
	var b strings.Builder
	switch job.kind {
	case glyphTriggerRepair:
		if job.prompt != "" {
			b.WriteString("Original glyph request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if strings.TrimSpace(job.baseSpec) != "" {
			b.WriteString("Previous candidate:\n```\n")
			b.WriteString(job.baseSpec)
			b.WriteString("\n```\n\n")
		}
		fmt.Fprintf(&b, "Glyph canvas (%dx%d) validation diagnostic:\n%s", width, height, job.feedback)
		if useTools {
			b.WriteString("\n\nFix the commands using glyph_clear / glyph_draw.")
		} else {
			b.WriteString("\n\nReturn ONLY the corrected JSON {\"canvas\":\"...\",\"description\":\"...\"}.")
		}

	case glyphTriggerCritique:
		if job.prompt != "" {
			b.WriteString("Original glyph request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if !useTools && strings.TrimSpace(job.baseSpec) != "" {
			b.WriteString("Current glyph spec:\n```\n")
			b.WriteString(job.baseSpec)
			b.WriteString("\n```\n\n")
		}
		b.WriteString("Visual spatial alignment critique (coordinates refer to X=0..W-1, Y=0..H-1 rulers):\n")
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nRefine the artwork using glyph_draw and glyph_set_description.")
		} else {
			b.WriteString("\n\nReturn ONLY the revised JSON {\"canvas\":\"...\",\"description\":\"...\"}.")
		}

	default:
		b.WriteString(job.prompt)
	}
	return b.String()
}

func makeGlyphMockResponder(width, height int) llm.MockResponderFunc {
	return func(_ context.Context, modelID string, call fantasy.Call) (llm.MockTurn, error) {
		var (
			promptText string
			sawToolRes bool
		)
		for _, msg := range call.Prompt {
			switch msg.Role {
			case fantasy.MessageRoleUser:
				for _, part := range msg.Content {
					if tp, ok := part.(fantasy.TextPart); ok && strings.TrimSpace(tp.Text) != "" {
						promptText = tp.Text
					}
				}
			case fantasy.MessageRoleTool:
				sawToolRes = true
			}
		}

		hasGlyphDraw := false
		if call.ToolChoice == nil || *call.ToolChoice != fantasy.ToolChoiceNone {
			for _, t := range call.Tools {
				if ft, ok := t.(fantasy.FunctionTool); ok && ft.Name == "glyph_draw" {
					hasGlyphDraw = true
					break
				}
			}
		}

		if hasGlyphDraw {
			if !sawToolRes {
				p := glyphdoc.ProceduralPreset(promptText+" "+modelID, width, height)
				drawArgs, _ := marshalJSONNoEscape(struct {
					Commands string `json:"commands"`
					Replace  bool   `json:"replace"`
				}{
					Commands: p.Canvas,
					Replace:  true,
				})
				descArgs, _ := marshalJSONNoEscape(struct {
					Description string `json:"description"`
				}{
					Description: p.Description,
				})
				return llm.MockTurn{
					Reasoning: "Composing layered Unicode & Braille cell geometry.",
					ToolCalls: []llm.MockToolCall{
						{
							ID:    "mock-glyph-draw-1",
							Name:  "glyph_draw",
							Input: string(drawArgs),
						},
						{
							ID:    "mock-glyph-desc-1",
							Name:  "glyph_set_description",
							Input: string(descArgs),
						},
					},
				}, nil
			}
			return llm.MockTurn{
				Text: "Completed layered glyph composition.",
			}, nil
		}

		return llm.MockTurn{
			Reasoning: "Synthesizing JSON glyph canvas commands.",
			Text:      glyphdoc.ProceduralJSON(promptText+" "+modelID, width, height),
		}, nil
	}
}

func emitStringBestEffort(ctx context.Context, out nebula.Emitter, outlet, s string) error {
	if s == "" || ctx.Err() != nil {
		return nil
	}
	sv, err := nebula.StringValue(s)
	if err != nil {
		return err
	}
	return out.Emit(ctx, outlet, sv)
}

func isPolicyViolation(err error) bool {
	return errors.Is(err, nebula.ErrCapabilityDenied) ||
		errors.Is(err, nebula.ErrNetworkBlocked) ||
		errors.Is(err, nebula.ErrPathBlocked)
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}
