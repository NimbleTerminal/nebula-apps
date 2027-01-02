// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/llm"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// SVGCoderID identifies the multi-provider Fantasy / ds4go SVG coder node.
var SVGCoderID = nodegraph.MustParseTypeID("agent/svg-coder@1")

// SVGCoderDescriptor returns the NodeDescriptor for agent/svg-coder@1.
func SVGCoderDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          SVGCoderID,
			Description: "Streams SVG vector art via charm.land/fantasy (local Ollama/Kronk/llama-server, hosted OpenAI/Anthropic/Gemini/OpenRouter, ds4go, or offline mock) in either tool-free raw mode or live tool-streaming mode.",
			Inlets: []nodegraph.PortDef{
				{Name: "prompt", Type: nodegraph.TypeString, Description: "User prompt triggering a fresh SVG generation (hot; preempts superseded in-flight prompts)."},
				{Name: "repair", Type: nodegraph.TypeString, Description: "Line-numbered validation diagnostic from transform/svg-doc@1 triggering a repair pass (hot)."},
				{Name: "critique", Type: nodegraph.TypeString, Description: "Visual revision instructions from agent/vision@1 triggering a refinement pass (hot)."},
				{Name: "svg", Type: nodegraph.TypeString, Description: "Latest validated SVG state feedback from transform/svg-doc@1 (cold; cycle-breaking)."},
				{Name: "system", Type: nodegraph.TypeString, Description: "Live system prompt override (cold)."},
				{Name: "temperature", Type: nodegraph.TypeNumber, Description: "Live sampling temperature override 0..2 (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "svg", Type: nodegraph.TypeString, Description: "Candidate SVG XML (streams live on valid tool mutations and on turn completion)."},
				{Name: "stream", Type: nodegraph.TypeString, Description: "Live token, reasoning, and tool-call telemetry stream."},
				{Name: "usage", Type: nodegraph.TypeJSON, Description: "Token accounting and finish reason for each completed turn."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "provider",
					Type:        nodegraph.ParamString,
					Default:     "mock",
					Description: "LLM provider id (mock, ollama, kronk, llamacpp, lmstudio, vllm, openaicompat, openai, openrouter, anthropic, google, ds4go).",
				},
				{
					Name:        "base_url",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional HTTP API base URL override.",
				},
				{
					Name:        "api_key",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional API key override (prefer environment variables for secrets).",
				},
				{
					Name:        "model",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Model identifier (defaults per provider when empty).",
				},
				{
					Name:        "mode",
					Type:        nodegraph.ParamString,
					Default:     "auto",
					Enum:        []string{"auto", "raw", "tools"},
					Description: "Authoring mode: raw (single-shot XML for small 0.6B-8B models), tools (incremental svg_* tool streaming), or auto.",
				},
				{
					Name:        "system",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional custom system prompt override.",
				},
				{
					Name:        "temperature",
					Type:        nodegraph.ParamNumber,
					Default:     0.2,
					Min:         nodegraph.FloatBound(0),
					Max:         nodegraph.FloatBound(2),
					Description: "Sampling temperature (0..2).",
				},
				{
					Name:        "max_tokens",
					Type:        nodegraph.ParamInt,
					Default:     4096,
					Min:         nodegraph.FloatBound(64),
					Max:         nodegraph.FloatBound(65536),
					Description: "Maximum output tokens per model step.",
				},
				{
					Name:        "max_rounds",
					Type:        nodegraph.ParamInt,
					Default:     12,
					Min:         nodegraph.FloatBound(1),
					Max:         nodegraph.FloatBound(32),
					Description: "Maximum tool-calling rounds per turn in tools mode.",
				},
				{
					Name:        "enable_preview",
					Type:        nodegraph.ParamBool,
					Default:     false,
					Description: "Expose svg_preview PNG raster tool to multimodal coder models in tools mode.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"prompt":      true,
			"repair":      true,
			"critique":    true,
			"svg":         false,
			"system":      false,
			"temperature": false,
		},
		Factory: newSVGCoderNode,
	}
}

type coderTriggerKind string

const (
	triggerPrompt   coderTriggerKind = "prompt"
	triggerRepair   coderTriggerKind = "repair"
	triggerCritique coderTriggerKind = "critique"
)

type coderJob struct {
	kind        coderTriggerKind
	prompt      string
	feedback    string
	baseSVG     string
	system      string
	temperature float64
}

type svgCoderNode struct {
	host          nebula.HostServices
	baseCfg       llm.Config
	mode          string
	defaultSystem string
	defaultTemp   float64
	enablePreview bool

	mu            sync.Mutex
	lastPrompt    string
	lastCandidate string
	activeCancel  context.CancelFunc
	jobsCh        chan coderJob
}

func newSVGCoderNode(init nebula.NodeInit) (nebula.Node, error) {
	temp := init.Params.Float("temperature", 0.2)
	maxTokens := int(init.Params.Int("max_tokens", 4096))
	maxRounds := int(init.Params.Int("max_rounds", 12))

	var httpClient = init.Host.HTTPClient()
	cfg := llm.Config{
		Provider:        init.Params.String("provider", "mock"),
		BaseURL:         init.Params.String("base_url", ""),
		APIKey:          init.Params.String("api_key", ""),
		Model:           init.Params.String("model", ""),
		MaxOutputTokens: maxTokens,
		Temperature:     temp,
		MaxRounds:       maxRounds,
		MaxRetries:      0,
		HTTPClient:      httpClient,
	}

	return &svgCoderNode{
		host:          init.Host,
		baseCfg:       cfg,
		mode:          init.Params.String("mode", "auto"),
		defaultSystem: init.Params.String("system", ""),
		defaultTemp:   temp,
		enablePreview: init.Params.Bool("enable_preview", false),
		jobsCh:        make(chan coderJob, 16),
	}, nil
}

func (n *svgCoderNode) OnInput(_ context.Context, inlet string, val nebula.Value, state nebula.InletState, _ nebula.Emitter) error {
	text, ok := val.StringVal()
	if !ok || strings.TrimSpace(text) == "" {
		return nil
	}
	text = strings.TrimSpace(text)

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
	coldSVG := ""
	if sv, ok := state.Get("svg"); ok {
		if s, ok := sv.StringVal(); ok {
			coldSVG = s
		}
	}

	n.mu.Lock()
	var job coderJob
	switch inlet {
	case "prompt":
		n.lastPrompt = text
		n.lastCandidate = ""
		if n.activeCancel != nil {
			n.activeCancel()
		}
		drainCoderJobs(n.jobsCh)
		job = coderJob{
			kind:        triggerPrompt,
			prompt:      text,
			system:      sysOverride,
			temperature: temp,
		}

	case "repair":
		baseSVG := n.lastCandidate
		if baseSVG == "" {
			baseSVG = coldSVG
		}
		job = coderJob{
			kind:        triggerRepair,
			prompt:      n.lastPrompt,
			feedback:    text,
			baseSVG:     baseSVG,
			system:      sysOverride,
			temperature: temp,
		}

	case "critique":
		baseSVG := coldSVG
		if baseSVG == "" {
			baseSVG = n.lastCandidate
		}
		job = coderJob{
			kind:        triggerCritique,
			prompt:      n.lastPrompt,
			feedback:    text,
			baseSVG:     baseSVG,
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
		// Drop oldest queued job if backpressured so coordinator never blocks.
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

func drainCoderJobs(ch chan coderJob) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (n *svgCoderNode) Run(ctx context.Context, out nebula.Emitter) error {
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
				n.host.Logf("svg-coder turn error: %v", err)
				_ = emitStringBestEffort(ctx, out, "stream", fmt.Sprintf("[error] %v", err))
			}
		}
	}
}

func (n *svgCoderNode) executeJob(parentCtx context.Context, job coderJob, out nebula.Emitter) error {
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
	useTools := resolveCoderToolsMode(n.mode, resolvedCfg.Model)

	var (
		draft                *svgdoc.Draft
		tools                []llm.Tool
		lastStreamedValidSVG string
		streamedText         strings.Builder
		totalUsage           llm.Usage
		lastFinish           llm.FinishReason
	)

	if useTools {
		draft = svgdoc.NewDraft(
			svgdoc.WithInitialSVG(job.baseSVG),
			svgdoc.WithOnMutate(func(snapshot string, _ uint64) {
				if turnCtx.Err() != nil || strings.TrimSpace(snapshot) == "" {
					return
				}
				if svgdoc.Validate([]byte(snapshot)).Valid && snapshot != lastStreamedValidSVG {
					lastStreamedValidSVG = snapshot
					_ = emitStringBestEffort(turnCtx, out, "svg", snapshot)
				}
			}),
		)
		tools = svgdoc.BuildTools(draft, svgdoc.ToolOptions{
			EnablePreview: n.enablePreview,
		})
	}

	client, err := llm.New(turnCtx, n.baseCfg, tools...)
	if err != nil {
		return err
	}

	sysPrompt := strings.TrimSpace(job.system)
	if sysPrompt == "" {
		if useTools {
			sysPrompt = svgdoc.ToolModeSystemPrompt
		} else {
			sysPrompt = svgdoc.RawModeSystemPrompt
		}
	}

	userMsg := buildCoderUserPrompt(job, useTools)
	req := llm.Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: sysPrompt},
			{Role: llm.RoleUser, Content: userMsg},
		},
		MaxTokens:   n.baseCfg.MaxOutputTokens,
		Temperature: job.temperature,
	}

	err = client.Stream(turnCtx, req, llm.Handlers{
		OnText: func(delta string) {
			streamedText.WriteString(delta)
			_ = emitStringBestEffort(turnCtx, out, "stream", delta)
		},
		OnReasoning: func(delta string) {
			_ = emitStringBestEffort(turnCtx, out, "stream", delta)
		},
		OnToolCall: func(name, _ string) {
			_ = emitStringBestEffort(turnCtx, out, "stream", "[tool:"+name+"]\n")
		},
		OnFinish: func(u llm.Usage, fr llm.FinishReason) {
			totalUsage.InputTokens += u.InputTokens
			totalUsage.OutputTokens += u.OutputTokens
			totalUsage.ReasoningTokens += u.ReasoningTokens
			lastFinish = fr
		},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) && parentCtx.Err() == nil {
			// Superseded by a newer prompt; discard silently.
			return nil
		}
		return err
	}

	if usageBytes, mErr := marshalNoEscape(struct {
		Provider string           `json:"provider"`
		Model    string           `json:"model"`
		Mode     string           `json:"mode"`
		Trigger  coderTriggerKind `json:"trigger"`
		Usage    llm.Usage        `json:"usage"`
		Finish   llm.FinishReason `json:"finish"`
	}{
		Provider: client.Provider(),
		Model:    client.Model(),
		Mode:     modeLabel(useTools),
		Trigger:  job.kind,
		Usage:    totalUsage,
		Finish:   lastFinish,
	}); mErr == nil {
		if jv, jErr := nebula.JSONValue(usageBytes); jErr == nil {
			_ = out.Emit(turnCtx, "usage", jv)
		}
	}

	finalSVG := resolveFinalCandidate(useTools, draft, streamedText.String())
	if finalSVG == "" {
		return nil
	}

	n.mu.Lock()
	n.lastCandidate = finalSVG
	n.mu.Unlock()

	if finalSVG == strings.TrimSpace(lastStreamedValidSVG) {
		return nil
	}
	sv, err := nebula.StringValue(finalSVG)
	if err != nil {
		return err
	}
	return out.Emit(turnCtx, "svg", sv)
}

func resolveCoderToolsMode(mode, modelID string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "raw":
		return false
	case "tools":
		return true
	default:
		lower := strings.ToLower(modelID)
		for _, tinyTag := range []string{"0.5b", "0.6b", "1b", "1.5b", "1.7b", "2b", "3b", ":mini", "-mini", "nano"} {
			if strings.Contains(lower, tinyTag) && !strings.Contains(lower, "gpt-4") && !strings.Contains(lower, "gpt-5") {
				return false
			}
		}
		return true
	}
}

func modeLabel(useTools bool) string {
	if useTools {
		return "tools"
	}
	return "raw"
}

func buildCoderUserPrompt(job coderJob, useTools bool) string {
	var b strings.Builder
	switch job.kind {
	case triggerRepair:
		if job.prompt != "" {
			b.WriteString("Original request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if !useTools && strings.TrimSpace(job.baseSVG) != "" {
			b.WriteString("Previous broken SVG:\n")
			b.WriteString(job.baseSVG)
			b.WriteString("\n\n")
		}
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nThe draft is already loaded. Inspect or fix the reported lines with svg_replace_lines / svg_replace and verify with svg_validate.")
		} else {
			b.WriteString("\n\nReturn ONLY the complete corrected <svg>...</svg> document.")
		}

	case triggerCritique:
		if job.prompt != "" {
			b.WriteString("Original request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if !useTools && strings.TrimSpace(job.baseSVG) != "" {
			b.WriteString("Current SVG:\n")
			b.WriteString(job.baseSVG)
			b.WriteString("\n\n")
		}
		b.WriteString("Visual art-director critique of the rendered frame:\n")
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nThe current SVG is loaded in your draft. Apply targeted improvements with svg_read / svg_replace / svg_replace_lines and verify with svg_validate.")
		} else {
			b.WriteString("\n\nReturn ONLY the complete revised <svg>...</svg> document addressing this critique.")
		}

	default:
		b.WriteString(job.prompt)
	}
	return b.String()
}

func resolveFinalCandidate(useTools bool, draft *svgdoc.Draft, assistantText string) string {
	if useTools && draft != nil && !draft.IsEmpty() {
		return strings.TrimSpace(draft.Snapshot())
	}
	if extracted, ok := svgdoc.ExtractSVG(assistantText, true); ok {
		return extracted
	}
	if useTools {
		return ""
	}
	return strings.TrimSpace(assistantText)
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

func (n *svgCoderNode) Close() error {
	n.mu.Lock()
	if n.activeCancel != nil {
		n.activeCancel()
	}
	n.mu.Unlock()
	return nil
}
