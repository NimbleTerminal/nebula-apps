// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes

import (
	"context"
	"image"
	"strings"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/llm"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// VisionCriticID identifies the multimodal raster frame critic node.
var VisionCriticID = nodegraph.MustParseTypeID("agent/vision@1")

// VisionCriticDescriptor returns the NodeDescriptor for agent/vision@1.
func VisionCriticDescriptor() nebula.NodeDescriptor {
	return nebula.NodeDescriptor{
		TypeDef: nodegraph.TypeDef{
			ID:          VisionCriticID,
			Description: "Inspects rasterized image frames with a multimodal vision LLM and emits actionable revision critiques when visual defects are detected.",
			Inlets: []nodegraph.PortDef{
				{Name: "frame", Type: nodegraph.TypeFrame, Required: true, Description: "Rendered viewport frame to evaluate (hot)."},
				{Name: "prompt", Type: nodegraph.TypeString, Description: "Original user prompt for semantic alignment checks (cold)."},
				{Name: "rubric", Type: nodegraph.TypeString, Description: "Optional live art-direction rubric override (cold)."},
			},
			Outlets: []nodegraph.PortDef{
				{Name: "critique", Type: nodegraph.TypeString, Description: "Emitted ONLY when approved=false so approved renders halt feedback loops cleanly."},
				{Name: "verdict", Type: nodegraph.TypeJSON, Description: "Structured verdict JSON {\"approved\": bool, \"critique\": \"...\"}."},
				{Name: "approved", Type: nodegraph.TypeBool, Description: "Boolean approval signal."},
			},
			Params: []nodegraph.ParamDef{
				{
					Name:        "provider",
					Type:        nodegraph.ParamString,
					Default:     "mock",
					Description: "Multimodal LLM provider id.",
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
					Description: "Optional API key override.",
				},
				{
					Name:        "model",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Vision model identifier.",
				},
				{
					Name:        "rubric",
					Type:        nodegraph.ParamString,
					Default:     "",
					Description: "Optional custom critique rubric.",
				},
				{
					Name:        "max_tokens",
					Type:        nodegraph.ParamInt,
					Default:     1024,
					Min:         nodegraph.FloatBound(64),
					Max:         nodegraph.FloatBound(8192),
					Description: "Maximum output tokens per critique.",
				},
			},
			Backends: []string{nebula.BackendName},
		},
		InletHot: map[string]bool{
			"frame":  true,
			"prompt": false,
			"rubric": false,
		},
		Factory: newVisionCriticNode,
	}
}

type visionJob struct {
	rgba   *image.RGBA
	prompt string
	rubric string
}

type visionCriticNode struct {
	host          nebula.HostServices
	baseCfg       llm.Config
	defaultRubric string
	jobsCh        chan visionJob
}

func newVisionCriticNode(init nebula.NodeInit) (nebula.Node, error) {
	maxTokens := int(init.Params.Int("max_tokens", 1024))
	cfg := llm.Config{
		Provider:        init.Params.String("provider", "mock"),
		BaseURL:         init.Params.String("base_url", ""),
		APIKey:          init.Params.String("api_key", ""),
		Model:           init.Params.String("model", ""),
		MaxOutputTokens: maxTokens,
		Temperature:     0.1,
		MaxRetries:      0,
		HTTPClient:      init.Host.HTTPClient(),
	}
	return &visionCriticNode{
		host:          init.Host,
		baseCfg:       cfg,
		defaultRubric: init.Params.String("rubric", ""),
		jobsCh:        make(chan visionJob, 8),
	}, nil
}

func (n *visionCriticNode) OnInput(_ context.Context, inlet string, val nebula.Value, state nebula.InletState, _ nebula.Emitter) error {
	if inlet != "frame" {
		return nil
	}
	frm, ok := val.Frame()
	if !ok || frm == nil {
		return nil
	}
	prompt := ""
	if pv, ok := state.Get("prompt"); ok {
		if s, ok := pv.StringVal(); ok {
			prompt = s
		}
	}
	rubric := n.defaultRubric
	if rv, ok := state.Get("rubric"); ok {
		if s, ok := rv.StringVal(); ok && strings.TrimSpace(s) != "" {
			rubric = s
		}
	}

	job := visionJob{
		rgba:   frm.RGBA(),
		prompt: prompt,
		rubric: rubric,
	}
	// Coalesce to latest frame if critic is busy so stale renders don't pile up.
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

func (n *visionCriticNode) Run(ctx context.Context, out nebula.Emitter) error {
	turns := agent.FollowTurns(ctx, func() bool { return len(n.jobsCh) > 0 })
	for {
		select {
		case <-ctx.Done():
			return nil
		case job := <-n.jobsCh:
			turns.Begin()
			err := n.evaluateFrame(ctx, job, out)
			turns.End(err)
			if err != nil {
				if isPolicyViolation(err) {
					return err
				}
				if ctx.Err() != nil {
					return nil
				}
				n.host.Logf("vision critic error: %v", err)
			}
		}
	}
}

func (n *visionCriticNode) evaluateFrame(ctx context.Context, job visionJob, out nebula.Emitter) error {
	pngBytes, err := svgdoc.EncodePNG(job.rgba)
	if err != nil {
		return err
	}
	client, err := llm.New(ctx, n.baseCfg)
	if err != nil {
		return err
	}

	sysPrompt := svgdoc.VisionCriticSystemPrompt
	if strings.TrimSpace(job.rubric) != "" {
		sysPrompt += "\n\nAdditional rubric:\n" + strings.TrimSpace(job.rubric)
	}
	userText := "Inspect this rendered SVG viewport and return a JSON verdict."
	if strings.TrimSpace(job.prompt) != "" {
		userText = "Target prompt: " + strings.TrimSpace(job.prompt) + "\n\n" + userText
	}

	res, err := client.Generate(ctx, llm.Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: sysPrompt},
			{Role: llm.RoleUser, Content: userText},
		},
		Images: []llm.Image{
			{Data: pngBytes, MediaType: "image/png"},
		},
		MaxTokens: n.baseCfg.MaxOutputTokens,
	})
	if err != nil {
		return err
	}

	approved, critique := svgdoc.ParseCritiqueVerdict(res.Text)
	if err := out.Emit(ctx, "approved", nebula.BoolValue(approved)); err != nil {
		return err
	}

	verdictBytes, err := marshalNoEscape(struct {
		Approved bool      `json:"approved"`
		Critique string    `json:"critique"`
		Usage    llm.Usage `json:"usage"`
	}{
		Approved: approved,
		Critique: critique,
		Usage:    res.Usage,
	})
	if err != nil {
		return err
	}
	vv, err := nebula.JSONValue(verdictBytes)
	if err != nil {
		return err
	}
	if err := out.Emit(ctx, "verdict", vv); err != nil {
		return err
	}

	if !approved && strings.TrimSpace(critique) != "" {
		cv, err := nebula.StringValue(critique)
		if err != nil {
			return err
		}
		return out.Emit(ctx, "critique", cv)
	}
	return nil
}

func (n *visionCriticNode) Close() error { return nil }
