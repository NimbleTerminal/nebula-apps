// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package nodes_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/llm"
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/svgpad/presets"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

func TestPresetsValidateAndRenderOffline(t *testing.T) {
	cat := nodes.Catalog()
	backend := cat.BackendProfile()

	for _, name := range presets.Names() {
		t.Run(name, func(t *testing.T) {
			spec, err := presets.Load(name)
			if err != nil {
				t.Fatalf("presets.Load(%q): %v", name, err)
			}

			if _, err := nodegraph.Validate(spec, cat.BaseRegistry(), nodegraph.ValidateOptions{
				Backend: backend,
			}); err != nil {
				t.Fatalf("Validate(%q) failed: %v", name, err)
			}

			// Silence terminal escape output during unit tests while exercising full raster pipeline.
			if vp, ok := spec.Nodes["viewport"]; ok {
				if vp.Params == nil {
					vp.Params = map[string]any{}
				}
				vp.Params["mode"] = "discard"
				spec.Nodes["viewport"] = vp
			}

			var (
				renders []nebula.FrameRenderEvent
				diags   []nebula.Diagnostic
			)
			clk, err := nebula.NewTickerClock(120)
			if err != nil {
				t.Fatalf("NewTickerClock: %v", err)
			}

			eng, err := nebula.NewEngine(spec, cat, nebula.EngineOptions{
				Clock:                clk,
				StopAfterFirstRender: true,
				OnRender: func(ev nebula.FrameRenderEvent) {
					renders = append(renders, ev)
				},
				OnDiagnostic: func(d nebula.Diagnostic) {
					if d.Level == nebula.DiagError || d.Level == nebula.DiagFault {
						diags = append(diags, d)
					}
				},
			})
			if err != nil {
				t.Fatalf("NewEngine(%q): %v", name, err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := eng.Run(ctx); err != nil {
				t.Fatalf("eng.Run(%q): %v", name, err)
			}
			if len(diags) > 0 {
				t.Fatalf("unexpected error/fault diagnostics on %q: %+v", name, diags)
			}
			if len(renders) == 0 || renders[0].Frame == nil {
				t.Fatalf("expected at least one rendered frame for %q, got %d", name, len(renders))
			}
			if gotW, gotH := renders[0].Frame.Width(), renders[0].Frame.Height(); gotW <= 0 || gotH <= 0 || gotW > 640 || gotH > 400 {
				t.Fatalf("unexpected frame dimensions %dx%d (want within 640x400)", gotW, gotH)
			}
		})
	}
}

func TestSmallModelAutoRepairLoopOverFrameEdge(t *testing.T) {
	const flakyProvider = "test-flaky-small"
	var calls atomic.Int32
	var sawRepairDiagnostic atomic.Bool

	llm.RegisterProvider(flakyProvider, func(_ llm.Config) (fantasy.Provider, error) {
		return llm.NewMockProvider(func(_ context.Context, _ string, call fantasy.Call) (llm.MockTurn, error) {
			n := calls.Add(1)
			var combined strings.Builder
			for _, m := range call.Prompt {
				for _, p := range m.Content {
					if tp, ok := fantasy.AsMessagePart[fantasy.TextPart](p); ok {
						combined.WriteString(tp.Text)
						combined.WriteByte('\n')
					}
				}
			}
			if n == 1 {
				// Deliberately broken XML + banned rgba() color so svg-doc emits line-numbered repair feedback.
				return llm.MockTurn{
					Text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 400"><rect width="640" height="400" fill="rgba(10,20,30,0.5)">`,
				}, nil
			}
			if strings.Contains(combined.String(), "Your SVG failed validation") {
				sawRepairDiagnostic.Store(true)
			}
			return llm.MockTurn{
				Text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 400"><rect width="640" height="400" fill="#102030"/><circle cx="320" cy="200" r="90" fill="#ff77aa"/></svg>`,
			}, nil
		}), nil
	})

	spec, err := presets.Load(presets.Small)
	if err != nil {
		t.Fatalf("presets.Load: %v", err)
	}
	coder := spec.Nodes["coder"]
	coder.Params["provider"] = flakyProvider
	spec.Nodes["coder"] = coder

	vp := spec.Nodes["viewport"]
	vp.Params["mode"] = "discard"
	spec.Nodes["viewport"] = vp

	clk, _ := nebula.NewTickerClock(120)
	var renders []nebula.FrameRenderEvent
	eng, err := nebula.NewEngine(spec, nodes.Catalog(), nebula.EngineOptions{
		Clock:                clk,
		StopAfterFirstRender: true,
		OnRender: func(ev nebula.FrameRenderEvent) {
			renders = append(renders, ev)
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := eng.Run(ctx); err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if got := calls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 coder calls (1 broken + 1 repaired), got %d", got)
	}
	if !sawRepairDiagnostic.Load() {
		t.Fatal("expected second coder call to receive line-numbered SVG validation feedback")
	}
	if len(renders) == 0 || renders[0].Frame == nil {
		t.Fatal("expected repaired SVG to render a valid frame")
	}
}

func TestHumanGatedVisionCriticLoop(t *testing.T) {
	const visionTestProvider = "test-vision-loop"
	var (
		coderCalls  atomic.Int32
		visionCalls atomic.Int32
		mu          sync.Mutex
		renderedSVG []string
	)

	llm.RegisterProvider(visionTestProvider, func(_ llm.Config) (fantasy.Provider, error) {
		return llm.NewMockProvider(func(_ context.Context, _ string, call fantasy.Call) (llm.MockTurn, error) {
			hasImage := false
			for _, m := range call.Prompt {
				for _, p := range m.Content {
					if _, ok := fantasy.AsMessagePart[fantasy.FilePart](p); ok {
						hasImage = true
					}
				}
			}
			if hasImage {
				v := visionCalls.Add(1)
				if v == 1 {
					return llm.MockTurn{
						Text: `{"approved": false, "critique": "Add a bright cyan center beacon circle at (320,200)."}`,
					}, nil
				}
				return llm.MockTurn{
					Text: `{"approved": true, "critique": "APPROVED: center beacon is crisp and balanced."}`,
				}, nil
			}

			c := coderCalls.Add(1)
			if c == 1 {
				return llm.MockTurn{
					Text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 400"><rect width="640" height="400" fill="#090d16"/></svg>`,
				}, nil
			}
			return llm.MockTurn{
				Text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 400"><rect width="640" height="400" fill="#090d16"/><circle cx="320" cy="200" r="64" fill="#00f0ff"/></svg>`,
			}, nil
		}), nil
	})

	spec, err := presets.Load(presets.VisionLoop)
	if err != nil {
		t.Fatalf("presets.Load: %v", err)
	}
	// Use raw mode for crisp 2-turn counting and open critic_gate so vision critic runs.
	coder := spec.Nodes["coder"]
	coder.Params["provider"] = visionTestProvider
	coder.Params["mode"] = "raw"
	spec.Nodes["coder"] = coder

	vision := spec.Nodes["vision"]
	vision.Params["provider"] = visionTestProvider
	spec.Nodes["vision"] = vision

	gate := spec.Nodes["critic_gate"]
	gate.Params["open"] = true
	spec.Nodes["critic_gate"] = gate

	vp := spec.Nodes["viewport"]
	vp.Params["mode"] = "discard"
	spec.Nodes["viewport"] = vp

	clk, _ := nebula.NewTickerClock(120)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var eng *nebula.Engine
	eng, err = nebula.NewEngine(spec, nodes.Catalog(), nebula.EngineOptions{
		Clock: clk,
		Tap: nebula.TapConfig{
			WatchedNodes: map[string]string{
				"doc":    "svg",
				"vision": "verdict",
			},
		},
		OnTap: func(ev nebula.OutletTapEvent) {
			if ev.NodeID == "doc" && ev.Outlet == "svg" {
				if s, ok := ev.Value.StringVal(); ok {
					mu.Lock()
					renderedSVG = append(renderedSVG, s)
					mu.Unlock()
				}
			}
			if ev.NodeID == "vision" && ev.Outlet == "verdict" {
				if jb, ok := ev.Value.JSON(); ok {
					var v struct {
						Approved bool `json:"approved"`
					}
					if json.Unmarshal(jb, &v) == nil && v.Approved {
						eng.Stop()
					}
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	if err := eng.Run(ctx); err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if got := coderCalls.Load(); got != 2 {
		t.Fatalf("expected 2 coder turns (initial + critique revision), got %d", got)
	}
	if got := visionCalls.Load(); got != 2 {
		t.Fatalf("expected 2 vision evaluations (reject + approve), got %d", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(renderedSVG) < 2 || !strings.Contains(renderedSVG[len(renderedSVG)-1], "#00f0ff") {
		t.Fatalf("expected revised SVG containing #00f0ff beacon, got %v", renderedSVG)
	}
}

func TestHostHTTPClientEnforcesCapabilityIsolation(t *testing.T) {
	var serverHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"<svg xmlns=\\\"http://www.w3.org/2000/svg\\\" viewBox=\\\"0 0 640 400\\\"><rect width=\\\"640\\\" height=\\\"400\\\" fill=\\\"#123456\\\"/></svg>\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	host := u.Hostname()
	netCap, err := nodegraph.ParseCapability("net:" + host)
	if err != nil {
		t.Fatalf("ParseCapability: %v", err)
	}

	makeSpec := func(withNodeCap bool) *nodegraph.Spec {
		spec, err := presets.Load(presets.Small)
		if err != nil {
			t.Fatalf("presets.Load: %v", err)
		}
		coder := spec.Nodes["coder"]
		coder.Params["provider"] = "openaicompat"
		coder.Params["base_url"] = srv.URL + "/v1"
		coder.Params["api_key"] = "test-key"
		coder.Params["model"] = "qwen2.5-coder:3b"
		if withNodeCap {
			coder.Capabilities = []nodegraph.Capability{netCap}
		}
		spec.Nodes["coder"] = coder

		vp := spec.Nodes["viewport"]
		vp.Params["mode"] = "discard"
		spec.Nodes["viewport"] = vp
		return spec
	}

	// 1. Node omits net:<host> capability -> Host.HTTPClient() must fail closed with ErrCapabilityDenied and 0 hits.
	t.Run("denied_without_capability", func(t *testing.T) {
		clk, _ := nebula.NewTickerClock(120)
		var faultErr error
		eng, err := nebula.NewEngine(makeSpec(false), nodes.Catalog(), nebula.EngineOptions{
			Clock:                clk,
			StopAfterFirstRender: true,
			Policy: nebula.Policy{
				AllowPrivateNet: true,
			},
			OnDiagnostic: func(d nebula.Diagnostic) {
				if d.Level == nebula.DiagFault && d.NodeID == "coder" {
					faultErr = d.Err
				}
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := eng.Run(ctx); err != nil {
			t.Fatalf("eng.Run: %v", err)
		}
		if serverHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP hits when capability missing, got %d", serverHits.Load())
		}
		if !errors.Is(faultErr, nebula.ErrCapabilityDenied) {
			t.Fatalf("expected coder node fault wrapping ErrCapabilityDenied, got %v", faultErr)
		}
	})

	// 2. Node declares net:<host> AND Policy grants net:<host> + AllowPrivateNet -> succeeds!
	t.Run("allowed_with_capability_grant", func(t *testing.T) {
		clk, _ := nebula.NewTickerClock(120)
		var rendered int
		eng, err := nebula.NewEngine(makeSpec(true), nodes.Catalog(), nebula.EngineOptions{
			Clock:                clk,
			StopAfterFirstRender: true,
			Policy: nebula.Policy{
				Grants:          []nodegraph.Capability{netCap},
				AllowPrivateNet: true,
			},
			OnRender: func(nebula.FrameRenderEvent) {
				rendered++
			},
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := eng.Run(ctx); err != nil {
			t.Fatalf("eng.Run: %v", err)
		}
		if serverHits.Load() == 0 {
			t.Fatal("expected HTTP server to be called once capability was granted")
		}
		if rendered == 0 {
			t.Fatal("expected rendered frame from authorized HTTP LLM call")
		}
	})
}
