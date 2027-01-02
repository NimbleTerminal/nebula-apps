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
	"nimbleterminal.dev/nebula-apps/cadpad/caddoc"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/llm"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// CADCoderID identifies the multi-provider Fantasy / ds4go Lua CAD coder node.
var CADCoderID = nodegraph.MustParseTypeID("agent/cad-coder@1")

// CADCoderDescriptor returns the NodeDescriptor for agent/cad-coder@1.
func CADCoderDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          CADCoderID,
			Description: "Streams parametric 3D Lua SDF scripts via charm.land/fantasy (local Ollama/Kronk/llama-server, hosted OpenAI/Anthropic/Gemini/OpenRouter, ds4go, or offline mock) in either tool-free raw mode or live lua_* tool-streaming mode.",
			Inlets: []nodegraph.PortDef{
				{Name: "prompt", Type: nodegraph.TypeString, Description: "User prompt triggering a fresh 3D CAD generation (hot; preempts superseded in-flight prompts)."},
				{Name: "repair", Type: nodegraph.TypeString, Description: "Lua/SDF error diagnostic from transform/cad-doc@1 triggering a repair pass (hot)."},
				{Name: "critique", Type: nodegraph.TypeString, Description: "Geometric revision instructions from agent/vision@1 triggering a refinement pass (hot)."},
				{Name: "lua", Type: nodegraph.TypeString, Description: "Latest validated Lua script feedback from transform/cad-doc@1 (cold; cycle-breaking)."},
				{Name: "system", Type: nodegraph.TypeString, Description: "Live system prompt override (cold)."},
				{Name: "temperature", Type: nodegraph.TypeNumber, Description: "Live sampling temperature override 0..2 (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "lua", Type: nodegraph.TypeString, Description: "Candidate Lua CAD script (streams live on valid lua_* tool mutations and on turn completion)."},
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
					Description: "Authoring mode: raw (single-shot Lua script for small 0.6B-8B models), tools (incremental lua_* tool streaming), or auto.",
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
					Name:        "library_dir",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional *os.Root-confined directory of reusable parametric `.lua` CAD modules accessible via require(...) and lib_* tools.",
				},
				{
					Name:        "library_writable",
					Type:        nodegraph.ParamBool,
					Default:     true,
					Description: "Allow lib_write and lib_edit to save reusable parametric `.lua` modules into library_dir.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"prompt":      true,
			"repair":      true,
			"critique":    true,
			"lua":         false,
			"system":      false,
			"temperature": false,
		},
		Factory: newCADCoderNode,
	}
}

type cadTriggerKind string

const (
	cadTriggerPrompt   cadTriggerKind = "prompt"
	cadTriggerRepair   cadTriggerKind = "repair"
	cadTriggerCritique cadTriggerKind = "critique"
)

type cadCoderJob struct {
	kind        cadTriggerKind
	prompt      string
	feedback    string
	baseLua     string
	system      string
	temperature float64
}

type cadCoderNode struct {
	host          nebula.HostServices
	baseCfg       llm.Config
	lib           *caddoc.Library
	mode          string
	defaultSystem string
	defaultTemp   float64

	mu            sync.Mutex
	activeCancel  context.CancelFunc
	lastPrompt    string
	lastCandidate string
	repairCount   int
	jobsCh        chan cadCoderJob
}

func newCADCoderNode(init nebula.NodeInit) (nebula.Node, error) {
	mode := strings.ToLower(strings.TrimSpace(init.Params.String("mode", "auto")))
	switch mode {
	case "", "auto", "raw", "tools":
		if mode == "" {
			mode = "auto"
		}
	default:
		return nil, fmt.Errorf("%w: unsupported cad-coder mode %q", nodegraph.ErrInvalidParam, mode)
	}

	temp := init.Params.Float("temperature", 0.2)
	maxTokens := int(init.Params.Int("max_tokens", 4096))
	maxRounds := int(init.Params.Int("max_rounds", 12))
	provider := init.Params.String("provider", "mock")

	cfg := llm.Config{
		Provider:        provider,
		BaseURL:         init.Params.String("base_url", ""),
		APIKey:          init.Params.String("api_key", ""),
		Model:           init.Params.String("model", ""),
		MaxOutputTokens: maxTokens,
		MaxRounds:       maxRounds,
		Temperature:     temp,
		MaxRetries:      0,
		HTTPClient:      init.Host.HTTPClient(),
		MockResponder:   cadMockResponder,
	}

	libDir := strings.TrimSpace(init.Params.String("library_dir", ""))
	libWritable := init.Params.Bool("library_writable", true)
	var cadLib *caddoc.Library
	if libDir != "" {
		var err error
		cadLib, err = caddoc.NewLibrary(caddoc.LibraryConfig{
			Root:       libDir,
			AllowWrite: libWritable,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", nodegraph.ErrInvalidParam, err)
		}
	} else {
		cadLib = caddoc.DefaultReadOnlyLibrary()
	}

	return &cadCoderNode{
		host:          init.Host,
		baseCfg:       cfg,
		lib:           cadLib,
		mode:          mode,
		defaultSystem: init.Params.String("system", ""),
		defaultTemp:   temp,
		jobsCh:        make(chan cadCoderJob, 8),
	}, nil
}

func (n *cadCoderNode) OnInput(_ context.Context, inlet string, val nebula.Value, state nebula.InletState, _ nebula.Emitter) error {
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
	coldLua := ""
	if lv, ok := state.Get("lua"); ok {
		if s, ok := lv.StringVal(); ok {
			coldLua = s
		}
	}

	n.mu.Lock()
	var job cadCoderJob
	switch inlet {
	case "prompt":
		n.lastPrompt = text
		n.lastCandidate = ""
		n.repairCount = 0
		if n.activeCancel != nil {
			n.activeCancel()
		}
		drainCADJobs(n.jobsCh)
		job = cadCoderJob{
			kind:        cadTriggerPrompt,
			prompt:      text,
			baseLua:     coldLua,
			system:      sysOverride,
			temperature: temp,
		}
	case "repair":
		n.repairCount++
		baseLua := n.lastCandidate
		if baseLua == "" {
			baseLua = coldLua
		}
		repairTemp := min(0.65, temp+0.15*float64(n.repairCount))
		llm.Logf("[cad-coder.repair] attempt=%d temp=%.2f feedback=%s", n.repairCount, repairTemp, text)
		job = cadCoderJob{
			kind:        cadTriggerRepair,
			prompt:      n.lastPrompt,
			feedback:    text,
			baseLua:     baseLua,
			system:      sysOverride,
			temperature: repairTemp,
		}
	case "critique":
		baseLua := coldLua
		if baseLua == "" {
			baseLua = n.lastCandidate
		}
		job = cadCoderJob{
			kind:        cadTriggerCritique,
			prompt:      n.lastPrompt,
			feedback:    text,
			baseLua:     baseLua,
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

func drainCADJobs(ch chan cadCoderJob) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (n *cadCoderNode) Run(ctx context.Context, out nebula.Emitter) error {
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
				n.host.Logf("cad-coder turn error: %v", err)
				_ = emitStringBestEffort(ctx, out, "stream", fmt.Sprintf("[error] %v", err))
			}
		}
	}
}

func (n *cadCoderNode) executeJob(parentCtx context.Context, job cadCoderJob, out nebula.Emitter) error {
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
	useTools := resolveCADToolsMode(n.mode, resolvedCfg.Model)

	var (
		draft             *caddoc.Draft
		tools             []llm.Tool
		lastStreamedValid string
		streamedText      strings.Builder
		totalUsage        llm.Usage
		lastFinish        llm.FinishReason
	)

	if useTools {
		draft = caddoc.NewDraftWithLibrary(job.baseLua, n.lib, func(doc *caddoc.Document) {
			if turnCtx.Err() != nil || doc == nil || doc.Lua == lastStreamedValid {
				return
			}
			lastStreamedValid = doc.Lua
			_ = emitStringBestEffort(turnCtx, out, "lua", doc.Lua)
		})
		tools = caddoc.BuildToolsWithLibrary(draft, n.lib)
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
			sysPrompt = caddoc.BuildSystemPrompt(caddoc.ToolModeSystemPrompt, n.lib)
		} else {
			sysPrompt = caddoc.BuildSystemPrompt(caddoc.RawModeSystemPrompt, n.lib)
		}
	}

	userMsg := buildCADUserPrompt(job, useTools)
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
			return nil
		}
		return err
	}

	if usageBytes, mErr := marshalJSONNoEscape(struct {
		Provider string           `json:"provider"`
		Model    string           `json:"model"`
		Mode     string           `json:"mode"`
		Trigger  cadTriggerKind   `json:"trigger"`
		Usage    llm.Usage        `json:"usage"`
		Finish   llm.FinishReason `json:"finish"`
	}{
		Provider: client.Provider(),
		Model:    client.Model(),
		Mode:     cadModeLabel(useTools),
		Trigger:  job.kind,
		Usage:    totalUsage,
		Finish:   lastFinish,
	}); mErr == nil {
		if jv, jErr := nebula.JSONValue(usageBytes); jErr == nil {
			_ = out.Emit(turnCtx, "usage", jv)
		}
	}

	finalLua := resolveFinalCADCandidate(useTools, draft, streamedText.String())
	if finalLua == "" {
		return nil
	}

	n.mu.Lock()
	n.lastCandidate = finalLua
	n.mu.Unlock()

	if finalLua == strings.TrimSpace(lastStreamedValid) {
		return nil
	}
	lv, err := nebula.StringValue(finalLua)
	if err != nil {
		return err
	}
	return out.Emit(turnCtx, "lua", lv)
}

func (n *cadCoderNode) Close() error {
	n.mu.Lock()
	if n.activeCancel != nil {
		n.activeCancel()
	}
	n.mu.Unlock()
	if n.lib != nil && n.lib != caddoc.DefaultReadOnlyLibrary() {
		_ = n.lib.Close()
	}
	return nil
}

func resolveCADToolsMode(mode, modelID string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "raw":
		return false
	case "tools":
		return true
	default:
		lower := strings.ToLower(modelID)
		for _, tinyTag := range []string{"0.5b", "0.6b", "1b", "1.5b", "1.7b", "2b", "3b", "4b", "7b", "8b", ":mini", "-mini", "nano"} {
			if strings.Contains(lower, tinyTag) && !strings.Contains(lower, "gpt-4") && !strings.Contains(lower, "gpt-5") && !strings.Contains(lower, "30b") && !strings.Contains(lower, "70b") {
				return false
			}
		}
		return true
	}
}

func cadModeLabel(useTools bool) string {
	if useTools {
		return "tools"
	}
	return "raw"
}

func buildCADUserPrompt(job cadCoderJob, useTools bool) string {
	var b strings.Builder
	switch job.kind {
	case cadTriggerRepair:
		if job.prompt != "" {
			b.WriteString("Original CAD request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if strings.TrimSpace(job.baseLua) != "" {
			b.WriteString("Previous broken Lua script:\n```lua\n")
			b.WriteString(job.baseLua)
			b.WriteString("\n```\n\n")
		}
		b.WriteString("Lua 5.1 / SDF evaluation error:\n")
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nFix the issue using lua_replace or lua_write (strict Lua 5.1 syntax) until evaluation reports Valid:.")
		} else {
			b.WriteString("\n\nReturn ONLY the complete corrected Lua 5.1 script.")
		}

	case cadTriggerCritique:
		if job.prompt != "" {
			b.WriteString("Original CAD request: ")
			b.WriteString(job.prompt)
			b.WriteString("\n\n")
		}
		if !useTools && strings.TrimSpace(job.baseLua) != "" {
			b.WriteString("Current Lua script:\n```lua\n")
			b.WriteString(job.baseLua)
			b.WriteString("\n```\n\n")
		}
		b.WriteString("Vision critic feedback from the 4-view CAD contact sheet:\n")
		b.WriteString(job.feedback)
		if useTools {
			b.WriteString("\n\nRefine the geometry using lua_read / lua_replace / lua_write.")
		} else {
			b.WriteString("\n\nReturn ONLY the complete revised Lua script.")
		}

	default:
		b.WriteString(job.prompt)
	}
	return b.String()
}

func resolveFinalCADCandidate(useTools bool, draft *caddoc.Draft, assistantText string) string {
	if useTools {
		if draft != nil && draft.Modified() && strings.TrimSpace(draft.Snapshot()) != "" {
			return strings.TrimSpace(draft.Snapshot())
		}
		if extracted, err := caddoc.ExtractLua(assistantText); err == nil && caddoc.LooksLikeLuaCAD(extracted) {
			return extracted
		}
		return ""
	}
	if extracted, err := caddoc.ExtractLua(assistantText); err == nil && strings.TrimSpace(extracted) != "" {
		return extracted
	}
	return strings.TrimSpace(assistantText)
}

func cadMockResponder(_ context.Context, modelID string, call fantasy.Call) (llm.MockTurn, error) {
	var (
		promptText   string
		lastToolName string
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
			lastToolName = "lua_write"
		}
	}

	hasLuaWrite := false
	if call.ToolChoice == nil || *call.ToolChoice != fantasy.ToolChoiceNone {
		for _, t := range call.Tools {
			if ft, ok := t.(fantasy.FunctionTool); ok && ft.Name == "lua_write" {
				hasLuaWrite = true
				break
			}
		}
	}

	script := caddoc.ProceduralLua(promptText + " " + modelID)
	if hasLuaWrite {
		if lastToolName == "" {
			raw, _ := marshalJSONNoEscape(struct {
				Content string `json:"content"`
			}{Content: script})
			return llm.MockTurn{
				Reasoning: "Synthesizing parametric CSG + smooth-blend SDF script and executing in sandbox.",
				ToolCalls: []llm.MockToolCall{{
					ID:    "mock-lua-write-1",
					Name:  "lua_write",
					Input: string(raw),
				}},
			}, nil
		}
		return llm.MockTurn{
			Text: "Built and validated parametric 3D SDF assembly.",
		}, nil
	}

	return llm.MockTurn{
		Reasoning: "Synthesizing standalone Lua SDF script for tool-free CAD pipeline.",
		Text:      script,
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
