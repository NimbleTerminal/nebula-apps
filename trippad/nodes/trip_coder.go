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
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/llm"
	"nimbleterminal.dev/nebula-apps/trippad/tripdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// TripCoderID identifies the WGSL shader authoring LLM node.
var TripCoderID = nodegraph.MustParseTypeID("agent/trip-coder@1")

var smallShaderModelPrefixes = []string{
	"0.5b", "0.6b", "1b", "1.5b", "1.7b", "2b", "3b", "4b", "7b", "8b", "mini", "nano",
}

// TripCoderDescriptor returns the NodeDescriptor for agent/trip-coder@1.
func TripCoderDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          TripCoderID,
			Description: "Generates and refines animated WGSL shaders + 16-slider parameter controls via charm.land/fantasy (supporting raw WGSL for small local models and live trip_* tools for tool-capable models).",
			Inlets: []nodegraph.PortDef{
				{Name: "prompt", Type: nodegraph.TypeString, Description: "Natural-language shader prompt starting a new design or edit turn (hot)."},
				{Name: "repair", Type: nodegraph.TypeString, Description: "Line-mapped gogpu/naga WGSL compiler error triggering a surgical repair turn (hot)."},
				{Name: "critique", Type: nodegraph.TypeString, Description: "Temporal 4-frame vision critic feedback triggering a refinement turn (hot)."},
				{Name: "spec", Type: nodegraph.TypeString, Description: "Latest validated .trip.json preset state for stateful edits (cold)."},
				{Name: "system", Type: nodegraph.TypeString, Description: "Optional system prompt override (cold)."},
				{Name: "temperature", Type: nodegraph.TypeNumber, Description: "Optional sampling temperature override 0..2 (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "shader", Type: nodegraph.TypeString, Description: "Validated .trip.json preset or raw WGSL + @param candidate emitted live and on turn completion."},
				{Name: "stream", Type: nodegraph.TypeString, Description: "Live reasoning, text deltas, and trip_* tool-call progress."},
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
					Default:     "mock-wgsl-v1",
					Description: "Model identifier.",
				},
				{
					Name:        "mode",
					Type:        nodegraph.ParamString,
					Default:     "auto",
					Enum:        []string{"auto", "raw", "tools"},
					Description: "Authoring mode: raw (direct WGSL + // @param headers for small models), tools (live trip_* tools), or auto.",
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
					Default:     0.25,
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
		Factory: newTripCoderNode,
	}
}

type tripTriggerKind string

const (
	tripTriggerPrompt   tripTriggerKind = "prompt"
	tripTriggerRepair   tripTriggerKind = "repair"
	tripTriggerCritique tripTriggerKind = "critique"
)

type tripCoderJob struct {
	kind        tripTriggerKind
	prompt      string
	feedback    string
	baseSpec    string
	system      string
	temperature float64
}

type tripCoderNode struct {
	host          nebula.HostServices
	baseCfg       llm.Config
	mode          string
	defaultSystem string
	defaultTemp   float64

	mu            sync.Mutex
	activeCancel  context.CancelFunc
	lastPrompt    string
	lastCandidate string
	jobsCh        chan tripCoderJob
}

func newTripCoderNode(init nebula.NodeInit) (nebula.Node, error) {
	mode := strings.ToLower(strings.TrimSpace(init.Params.String("mode", "auto")))
	switch mode {
	case "", "auto", "raw", "tools":
		if mode == "" {
			mode = "auto"
		}
	default:
		return nil, fmt.Errorf("%w: unsupported trip-coder mode %q", nodegraph.ErrInvalidParam, mode)
	}

	temp := init.Params.Float("temperature", 0.25)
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
		MockResponder:   tripMockResponder,
	}

	return &tripCoderNode{
		host:          init.Host,
		baseCfg:       cfg,
		mode:          mode,
		defaultSystem: init.Params.String("system", ""),
		defaultTemp:   temp,
		jobsCh:        make(chan tripCoderJob, 8),
	}, nil
}

func (n *tripCoderNode) OnInput(_ context.Context, inlet string, val nebula.Value, state nebula.InletState, _ nebula.Emitter) error {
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
	var job tripCoderJob
	switch inlet {
	case "prompt":
		n.lastPrompt = text
		n.lastCandidate = ""
		if n.activeCancel != nil {
			n.activeCancel()
		}
		drainTripJobs(n.jobsCh)
		job = tripCoderJob{
			kind:        tripTriggerPrompt,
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
		job = tripCoderJob{
			kind:        tripTriggerRepair,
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
		job = tripCoderJob{
			kind:        tripTriggerCritique,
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

func drainTripJobs(ch chan tripCoderJob) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (n *tripCoderNode) Run(ctx context.Context, out nebula.Emitter) error {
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
				n.host.Logf("trip-coder turn error: %v", err)
				_ = emitStringBestEffort(ctx, out, "stream", fmt.Sprintf("[error] %v", err))
			}
		}
	}
}

func (n *tripCoderNode) executeJob(parentCtx context.Context, job tripCoderJob, out nebula.Emitter) error {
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
	useTools := resolveTripToolsMode(n.mode, resolvedCfg.Model)

	var (
		draft            *tripdoc.Draft
		tools            []llm.Tool
		lastStreamedHash string
		streamedText     strings.Builder
		totalUsage       llm.Usage
		lastFinish       llm.FinishReason
	)

	if useTools {
		var initPreset *tripdoc.Preset
		if strings.TrimSpace(job.baseSpec) != "" {
			if parsed, err := tripdoc.ParseCandidate(job.baseSpec, ""); err == nil {
				if _, cErr := tripdoc.CompilePreset(parsed); cErr == nil {
					initPreset = &parsed
				}
			}
		}
		var err error
		draft, err = tripdoc.NewDraft(initPreset, func(doc *tripdoc.Document) {
			if turnCtx.Err() != nil || doc == nil || doc.Hash == lastStreamedHash {
				return
			}
			lastStreamedHash = doc.Hash
			raw, mErr := marshalJSONNoEscape(doc.Preset)
			if mErr == nil {
				_ = emitStringBestEffort(turnCtx, out, "shader", string(raw))
			}
		})
		if err != nil {
			return err
		}
		if initPreset != nil {
			lastStreamedHash = draft.Current().Hash
		}
		tools = tripdoc.BuildTools(draft)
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
			sysPrompt = tripdoc.ToolModeSystemPrompt
		} else {
			sysPrompt = tripdoc.RawModeSystemPrompt
		}
	}

	userMsg := buildTripTurnPrompt(job, useTools)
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
		Trigger  tripTriggerKind  `json:"trigger"`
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
	return out.Emit(turnCtx, "shader", sv)
}

func (n *tripCoderNode) Close() error {
	n.mu.Lock()
	if n.activeCancel != nil {
		n.activeCancel()
	}
	n.mu.Unlock()
	return nil
}

func resolveTripToolsMode(mode, modelID string) bool {
	switch mode {
	case "tools":
		return true
	case "raw":
		return false
	default:
		lower := strings.ToLower(modelID)
		for _, tok := range smallShaderModelPrefixes {
			if strings.Contains(lower, tok) {
				return false
			}
		}
		return true
	}
}

func buildTripTurnPrompt(job tripCoderJob, useTools bool) string {
	var b strings.Builder
	switch job.kind {
	case tripTriggerRepair:
		if job.prompt != "" {
			b.WriteString("Original shader request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if strings.TrimSpace(job.baseSpec) != "" {
			b.WriteString("Previous candidate:\n```\n")
			b.WriteString(job.baseSpec)
			b.WriteString("\n```\n\n")
		}
		b.WriteString("gogpu/naga WGSL compiler diagnostic:\n")
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nFix the WGSL error and validate/install via trip_validate_shader + trip_set_shader.")
		} else {
			b.WriteString("\n\nReturn ONLY the corrected WGSL shade_body (with // @name and // @param headers).")
		}

	case tripTriggerCritique:
		if job.prompt != "" {
			b.WriteString("Original shader request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if !useTools && strings.TrimSpace(job.baseSpec) != "" {
			b.WriteString("Current shader:\n```\n")
			b.WriteString(job.baseSpec)
			b.WriteString("\n```\n\n")
		}
		b.WriteString("Temporal 4-frame vision critic feedback:\n")
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nRefine the shader and slider controls via trip_set_shader.")
		} else {
			b.WriteString("\n\nReturn ONLY the revised WGSL shade_body (with // @name and // @param headers).")
		}

	default:
		b.WriteString(job.prompt)
	}
	return b.String()
}

func tripMockResponder(_ context.Context, modelID string, call fantasy.Call) (llm.MockTurn, error) {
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

	hasSetShader := false
	if call.ToolChoice == nil || *call.ToolChoice != fantasy.ToolChoiceNone {
		for _, t := range call.Tools {
			if ft, ok := t.(fantasy.FunctionTool); ok && ft.Name == "trip_set_shader" {
				hasSetShader = true
				break
			}
		}
	}

	if hasSetShader {
		if !sawToolRes {
			p := tripdoc.ProceduralPreset(promptText + " " + modelID)
			raw, _ := marshalJSONNoEscape(struct {
				Name      string          `json:"name"`
				ShadeBody string          `json:"shade_body"`
				Params    []tripdoc.Param `json:"params"`
			}{
				Name:      p.Name,
				ShadeBody: p.Shader,
				Params:    p.Params,
			})
			return llm.MockTurn{
				Reasoning: "Designing procedural WGSL shader and interactive slider bank.",
				ToolCalls: []llm.MockToolCall{{
					ID:    "mock-trip-set-1",
					Name:  "trip_set_shader",
					Input: string(raw),
				}},
			}, nil
		}
		return llm.MockTurn{
			Text: "Installed live WGSL shader and slider controls.",
		}, nil
	}

	return llm.MockTurn{
		Reasoning: "Synthesizing standalone WGSL shade_body + @param headers for tool-free shader pipeline.",
		Text:      tripdoc.ProceduralRawWGSL(promptText + " " + modelID),
	}, nil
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
