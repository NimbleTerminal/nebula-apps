// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
)

// Client wraps a configured fantasy.Agent along with its resolved Config and
// bound tools so callers can stream turns, run one-shot calls, or clone the
// client with a swapped model or toolset.
type Client struct {
	agent fantasy.Agent
	lm    fantasy.LanguageModel
	cfg   Config
	tools []Tool
}

// New resolves cfg, instantiates the registered provider, and constructs a Client.
func New(ctx context.Context, cfg Config, tools ...Tool) (*Client, error) {
	resolved := ResolveConfig(cfg, nil)
	factory, ok := lookupProvider(resolved.Provider)
	if !ok {
		return nil, fmt.Errorf("llm: unknown provider %q (registered: %s)", resolved.Provider, strings.Join(Providers(), ", "))
	}

	provider, err := factory(resolved)
	if err != nil {
		return nil, fmt.Errorf("llm: init provider %q: %w", resolved.Provider, err)
	}
	lm, err := provider.LanguageModel(ctx, resolved.Model)
	if err != nil {
		return nil, fmt.Errorf("llm: language model %q on %q: %w", resolved.Model, resolved.Provider, err)
	}

	retries := max(resolved.MaxRetries, 0)
	opts := []fantasy.AgentOption{
		fantasy.WithPrepareStep(prepareToolImages),
		fantasy.WithMaxRetries(retries),
	}
	copiedTools := slices.Clone(tools)
	if len(copiedTools) > 0 {
		ats := make([]fantasy.AgentTool, len(copiedTools))
		for i := range copiedTools {
			ats[i] = &agentTool{t: copiedTools[i]}
		}
		rounds := resolved.MaxRounds
		if rounds <= 0 {
			rounds = 12
		}
		opts = append(opts, fantasy.WithTools(ats...), fantasy.WithStopConditions(fantasy.StepCountIs(rounds)))
	} else {
		opts = append(opts, fantasy.WithToolChoice(fantasy.ToolChoiceNone), fantasy.WithStopConditions(fantasy.StepCountIs(1)))
	}

	return &Client{
		agent: fantasy.NewAgent(lm, opts...),
		lm:    lm,
		cfg:   resolved,
		tools: copiedTools,
	}, nil
}

// Config returns a copy of the resolved Client configuration.
func (c *Client) Config() Config {
	cfg := c.cfg
	if len(cfg.Headers) > 0 {
		h := make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			h[k] = v
		}
		cfg.Headers = h
	}
	return cfg
}

// Provider returns the resolved provider identifier.
func (c *Client) Provider() string { return c.cfg.Provider }

// Model returns the resolved model identifier.
func (c *Client) Model() string { return c.cfg.Model }

// BaseURL returns the resolved HTTP endpoint base URL, if any.
func (c *Client) BaseURL() string { return c.cfg.BaseURL }

// WithModel clones Client onto a different model ID under the same provider,
// HTTPClient, and tool bindings.
func (c *Client) WithModel(ctx context.Context, modelID string) (*Client, error) {
	if strings.TrimSpace(modelID) == "" {
		return nil, fmt.Errorf("llm: empty model id")
	}
	cfg := c.Config()
	cfg.Model = strings.TrimSpace(modelID)
	return New(ctx, cfg, c.tools...)
}

// WithTools clones Client with a replacement toolset.
func (c *Client) WithTools(ctx context.Context, tools ...Tool) (*Client, error) {
	return New(ctx, c.Config(), tools...)
}

func (c *Client) httpClient() *http.Client {
	if c.cfg.HTTPClient != nil {
		return c.cfg.HTTPClient
	}
	return http.DefaultClient
}

// Stream executes a generation turn (including multi-step tool execution if
// tools were registered on the Client), invoking h's callbacks as chunks and
// tool events arrive.
func (c *Client) Stream(ctx context.Context, req Request, h Handlers) error {
	if req.MaxTokens == 0 {
		req.MaxTokens = c.cfg.MaxOutputTokens
	}
	if req.Temperature == 0 && c.cfg.Temperature > 0 {
		req.Temperature = c.cfg.Temperature
	}
	_, err := c.agent.Stream(ctx, buildStreamCall(req, h))
	return err
}

// Generate runs a single non-streaming turn with tool calls disabled.
func (c *Client) Generate(ctx context.Context, req Request) (Result, error) {
	if req.MaxTokens == 0 {
		req.MaxTokens = c.cfg.MaxOutputTokens
	}
	if req.Temperature == 0 && c.cfg.Temperature > 0 {
		req.Temperature = c.cfg.Temperature
	}
	none := fantasy.ToolChoiceNone
	call := fantasy.AgentCall{
		Messages:   requestMessages(req),
		ToolChoice: &none,
	}
	if req.MaxTokens > 0 {
		mt := int64(req.MaxTokens)
		call.MaxOutputTokens = &mt
	}
	if req.Temperature > 0 {
		t := req.Temperature
		call.Temperature = &t
	}
	res, err := c.agent.Generate(ctx, call)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Text:      res.Response.Content.Text(),
		Reasoning: res.Response.Content.ReasoningText(),
		Usage:     usageFromFantasy(res.TotalUsage),
		Finish:    FinishReason(res.Response.FinishReason),
	}, nil
}

// ListModels queries an OpenAI-compatible {BaseURL}/models endpoint using the
// Client's configured HTTPClient (preserving Nebula net:<host> capability rules).
// For the offline "mock" provider, it returns built-in mock model IDs.
func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	if c.cfg.Provider == "mock" {
		return []string{DefaultMockModel, "mock-svg-chart", "mock-svg-rosette"}, nil
	}
	if c.cfg.BaseURL == "" {
		return []string{c.cfg.Model}, nil
	}

	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + "/models"
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if c.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	for k, v := range c.cfg.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("llm: list models: %s", resp.Status)
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("llm: list models decode: %w", err)
	}
	ids := make([]string, 0, len(body.Data))
	for _, m := range body.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// Ping checks endpoint reachability via the Client's configured HTTPClient.
// It tries {BaseURL}/models (supported by Ollama, Kronk, llama-server, vLLM,
// OpenAI, and OpenRouter) and returns nil immediately for offline providers.
func (c *Client) Ping(ctx context.Context) error {
	if c.cfg.Provider == "mock" || c.cfg.BaseURL == "" {
		return nil
	}
	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + "/models"
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if c.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	for k, v := range c.cfg.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("llm: endpoint ping %s: %s", endpoint, resp.Status)
	}
	return nil
}

func buildStreamCall(req Request, h Handlers) fantasy.AgentStreamCall {
	call := fantasy.AgentStreamCall{Messages: requestMessages(req)}
	if req.MaxTokens > 0 {
		mt := int64(req.MaxTokens)
		call.MaxOutputTokens = &mt
	}
	if req.Temperature > 0 {
		t := req.Temperature
		call.Temperature = &t
	}
	if h.OnText != nil {
		call.OnTextDelta = func(_, text string) error {
			h.OnText(text)
			return nil
		}
	}
	if h.OnReasoning != nil {
		call.OnReasoningDelta = func(_, text string) error {
			h.OnReasoning(text)
			return nil
		}
	}
	if h.OnToolCall != nil {
		call.OnToolCall = func(tc fantasy.ToolCallContent) error {
			h.OnToolCall(tc.ToolName, tc.Input)
			return nil
		}
	}
	if h.OnToolResult != nil {
		call.OnToolResult = func(tr fantasy.ToolResultContent) error {
			out, _ := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](tr.Result)
			text := out.Text
			if tr.Result.GetType() == fantasy.ToolResultContentTypeMedia {
				text = "[preview image returned]"
			}
			if e, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](tr.Result); ok && e.Error != nil {
				text = "ERROR: " + e.Error.Error()
			}
			h.OnToolResult(tr.ToolName, text)
			return nil
		}
	}
	if h.OnFinish != nil {
		call.OnStreamFinish = func(u fantasy.Usage, fr fantasy.FinishReason, _ fantasy.ProviderMetadata) error {
			h.OnFinish(usageFromFantasy(u), FinishReason(fr))
			return nil
		}
	}
	return call
}

func toFantasyMessage(m Message) fantasy.Message {
	switch m.Role {
	case RoleSystem:
		return fantasy.NewSystemMessage(m.Content)
	case RoleAssistant:
		return fantasy.Message{
			Role:    fantasy.MessageRoleAssistant,
			Content: []fantasy.MessagePart{fantasy.TextPart{Text: m.Content}},
		}
	default:
		return fantasy.NewUserMessage(m.Content)
	}
}

func toFantasyMessages(in []Message) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(in))
	for _, m := range in {
		out = append(out, toFantasyMessage(m))
	}
	return out
}

func requestMessages(req Request) []fantasy.Message {
	out := toFantasyMessages(req.Messages)
	if len(req.Images) == 0 {
		return out
	}
	if len(out) == 0 || out[len(out)-1].Role != fantasy.MessageRoleUser {
		out = append(out, fantasy.Message{Role: fantasy.MessageRoleUser})
	}
	last := &out[len(out)-1]
	// Clone Content slice before appending so caller slices are never aliased.
	last.Content = append(slices.Clone(last.Content), make([]fantasy.MessagePart, 0, len(req.Images))...)
	for _, img := range req.Images {
		mediaType := img.MediaType
		if mediaType == "" {
			mediaType = "image/png"
		}
		last.Content = append(last.Content, fantasy.FilePart{Data: img.Data, MediaType: mediaType})
	}
	return out
}

type agentTool struct {
	t  Tool
	po fantasy.ProviderOptions
}

func (a *agentTool) Info() fantasy.ToolInfo {
	params := a.t.Parameters
	if params == nil {
		params = map[string]any{}
	}
	return fantasy.ToolInfo{
		Name:        a.t.Name,
		Description: a.t.Description,
		Parameters:  params,
		Required:    a.t.Required,
	}
}

func (a *agentTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	if a.t.RunResult != nil {
		out, err := a.t.RunResult(ctx, call.Input)
		if err != nil {
			return fantasy.NewTextErrorResponse(err.Error()), nil
		}
		if len(out.Data) > 0 {
			mediaType := out.MediaType
			if mediaType == "" {
				mediaType = "image/png"
			}
			resp := fantasy.NewImageResponse(out.Data, mediaType)
			resp.Content = out.Text
			return resp, nil
		}
		return fantasy.NewTextResponse(out.Text), nil
	}
	if a.t.Run == nil {
		return fantasy.NewTextErrorResponse("tool has no Run handler"), nil
	}
	out, err := a.t.Run(ctx, call.Input)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	return fantasy.NewTextResponse(out), nil
}

func (a *agentTool) ProviderOptions() fantasy.ProviderOptions      { return a.po }
func (a *agentTool) SetProviderOptions(po fantasy.ProviderOptions) { a.po = po }
