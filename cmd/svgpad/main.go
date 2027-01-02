// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Command svgpad launches an interactive Max/MSP-style Nebula Studio SVG
// patchbay powered by charm.land/fantasy (local Ollama/Kronk/llama-server small
// models, hosted OpenAI/Anthropic/Gemini/OpenRouter models, or
// deterministic --no-engine procedural mock mode).
package main

import (
	"context"
	"fmt"
	"image"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/pflag"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/internal/agent"
	"nimbleterminal.dev/nebula-apps/internal/version"
	"nimbleterminal.dev/nebula-apps/llm"
	"nimbleterminal.dev/nebula-apps/svgpad/app"
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/svgpad/presets"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
	"nimbleterminal.dev/nebula/mcp"
	"nimbleterminal.dev/nebula/studio"
	nodegraph "nimbleterminal.dev/ntnodegraph"
	"nimbleterminal.dev/ntnodegraph/editor"
)

var appVersion = version.String()

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(runContext(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := pflag.NewFlagSet("svgpad", pflag.ContinueOnError)
	fs.SetOutput(stderr)

	presetName := fs.String("preset", presets.Small, "Embedded preset patch: svgpad-small, svgpad-vision-loop, or svgpad-showdown")
	specFile := fs.String("spec", "", "Load a custom ntnodegraph YAML/JSON spec file instead of an embedded preset")
	listPresets := fs.Bool("list-presets", false, "List embedded svgpad preset patches and exit")
	printVersion := fs.BoolP("version", "v", false, "Print version and exit")

	provider := fs.String("provider", "", "Override LLM provider on agent nodes (mock, ollama, kronk, llamacpp, lmstudio, vllm, openaicompat, openai, openrouter, anthropic, google)")
	model := fs.String("model", "", "Override model ID on agent/svg-coder@1 nodes")
	baseURL := fs.String("base-url", "", "Override HTTP API base URL on agent nodes")
	apiKey := fs.String("api-key", "", "Override API key on agent nodes (prefer env vars)")
	coderMode := fs.String("coder-mode", "", "Override authoring mode on agent/svg-coder@1: auto, raw, or tools")
	visionModel := fs.String("vision-model", "", "Override model ID on agent/vision@1 nodes")
	promptOverride := fs.String("prompt", "", "Override initial prompt text on source/prompt@1")
	noEngine := fs.Bool("no-engine", false, "Run deterministically offline using the procedural mock provider (zero network)")

	capFlags := fs.StringArray("cap", nil, "Grant host capability (repeatable, e.g. --cap net:api.openai.com)")
	libFlags := fs.StringArray("lib", nil, "Load workspace subgraph component library directory (repeatable)")
	allowPrivateNet := fs.Bool("allow-private-net", false, "Allow HTTP connections to loopback/private addresses")
	gpuBackendStr := fs.String("gpu-backend", "auto", "GPU backend when --cap gpu is granted: auto, wgpu, or software")

	fps := fs.Float64("fps", nebula.DefaultFPS, "Frame clock frequency in Hz")
	startStudio := fs.Bool("studio", false, "Start directly in the Nebula Studio node-graph patchbay (Ctrl+G toggles anytime)")
	modeStr := fs.String("mode", "vector", "Studio canvas render mode: vector (Kitty/half-block) or grid")
	layoutStr := fs.String("layout", "split", "Initial Studio layout: split, graph, or output")
	showInspector := fs.Bool("inspector", true, "Open the right-hand node inspector panel in Studio")
	mcpListen := fs.String("mcp-listen", "", "Expose a loopback/unix MCP live co-editing endpoint in Studio (e.g. 127.0.0.1:9777)")
	mcpStdio := fs.Bool("mcp-stdio", false, "Serve Model Context Protocol (MCP) tools for svgpad over stdio and exit")

	demoMode := fs.Bool("demo", false, "Execute one-shot headless verification/render and print telemetry summary")
	logFile := fs.String("log-file", "", "Append structured LLM/tool/error diagnostics to path (or set $NEBULA_APPS_LOG)")
	saveSVG := fs.String("save-svg", "", "Write validated SVG output to path (with --demo)")
	savePNG := fs.String("save-png", "", "Write rasterized PNG output to path (with --demo)")

	if err := fs.Parse(args); err != nil {
		if err == pflag.ErrHelp {
			return 0
		}
		fmt.Fprintf(stderr, "svgpad: %v (see --help)\n", err)
		return 2
	}
	if *printVersion {
		fmt.Fprintf(stdout, "svgpad %s\n", appVersion)
		return 0
	}
	if *listPresets {
		for _, name := range presets.Names() {
			sp, err := presets.Load(name)
			if err != nil {
				continue
			}
			fmt.Fprintf(stdout, "%-20s %s\n", name, sp.Description)
		}
		return 0
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "svgpad: expected at most one optional [spec.yaml] argument")
		return 2
	}
	if strings.TrimSpace(*logFile) != "" {
		closer, lErr := llm.OpenLogFile(strings.TrimSpace(*logFile))
		if lErr != nil {
			fmt.Fprintf(stderr, "svgpad: --log-file: %v\n", lErr)
			return 1
		}
		defer func() { _ = closer.Close() }()
	}

	gpuBackend, err := nebula.ParseGPUBackendMode(*gpuBackendStr)
	if err != nil {
		fmt.Fprintf(stderr, "svgpad: %v\n", err)
		return 2
	}

	var grants []nodegraph.Capability
	for _, rawCap := range *capFlags {
		c, cErr := nodegraph.ParseCapability(rawCap)
		if cErr != nil {
			fmt.Fprintf(stderr, "svgpad: invalid --cap %q: %v\n", rawCap, cErr)
			return 2
		}
		grants = append(grants, c)
	}

	cat := nodes.Catalog()

	targetSpecPath := strings.TrimSpace(*specFile)
	if fs.NArg() == 1 {
		if targetSpecPath != "" {
			fmt.Fprintln(stderr, "svgpad: specify either --spec or a positional [spec.yaml], not both")
			return 2
		}
		targetSpecPath = fs.Arg(0)
	}

	if *mcpStdio {
		srv, sErr := mcp.NewServer(mcp.Config{
			Version:       appVersion,
			Catalog:       cat,
			LibraryDirs:   *libFlags,
			WorkspaceRoot: ".",
			DefaultSpec:   targetSpecPath,
			Policy: nebula.Policy{
				Grants:          grants,
				AllowPrivateNet: *allowPrivateNet,
				GPUBackend:      gpuBackend,
			},
		})
		if sErr != nil {
			fmt.Fprintf(stderr, "svgpad: mcp: %v\n", sErr)
			return 1
		}
		if sErr := srv.ServeStdio(ctx, stdin, stdout); sErr != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "svgpad: mcp: %v\n", sErr)
			return 1
		}
		return 0
	}

	var (
		spec     *nodegraph.Spec
		savePath string
	)
	if targetSpecPath != "" {
		savePath = filepath.Clean(targetSpecPath)
		raw, rErr := os.ReadFile(savePath)
		if rErr != nil {
			fmt.Fprintf(stderr, "svgpad: read %s: %v\n", savePath, rErr)
			return 1
		}
		spec, err = nodegraph.Parse(raw)
		if err != nil {
			fmt.Fprintf(stderr, "svgpad: parse %s: %v\n", savePath, err)
			return 1
		}
	} else {
		spec, err = presets.Load(*presetName)
		if err != nil {
			fmt.Fprintf(stderr, "svgpad: %v\n", err)
			return 2
		}
	}

	autoPrivateNet := applyCLIOverrides(spec, cliOverrides{
		interactive: !*demoMode,
		noEngine:    *noEngine,
		provider:    strings.TrimSpace(*provider),
		model:       strings.TrimSpace(*model),
		baseURL:     strings.TrimSpace(*baseURL),
		coderMode:   strings.TrimSpace(*coderMode),
		visionModel: strings.TrimSpace(*visionModel),
		prompt:      strings.TrimSpace(*promptOverride),
	}, &grants)

	if !*noEngine {
		cat, err = agent.CatalogWithAPIKey(cat, strings.TrimSpace(*apiKey))
		if err != nil {
			fmt.Fprintf(stderr, "svgpad: %v\n", err)
			return 1
		}
	}

	policy := nebula.Policy{
		Grants:          grants,
		AllowPrivateNet: *allowPrivateNet || autoPrivateNet,
		GPUBackend:      gpuBackend,
	}

	if *demoMode {
		return runDemo(ctx, spec, cat, policy, *fps, *saveSVG, *savePNG, stdout, stderr)
	}

	return runStudio(ctx, studioRunArgs{
		spec:          spec,
		specPath:      savePath,
		cat:           cat,
		libDirs:       *libFlags,
		policy:        policy,
		fps:           *fps,
		startStudio:   *startStudio,
		modeStr:       *modeStr,
		layoutStr:     *layoutStr,
		showInspector: *showInspector,
		mcpListen:     *mcpListen,
		stdin:         stdin,
		stdout:        stdout,
		stderr:        stderr,
	})
}

type cliOverrides struct {
	interactive bool
	noEngine    bool
	provider    string
	model       string
	baseURL     string
	coderMode   string
	visionModel string
	prompt      string
}

func applyCLIOverrides(spec *nodegraph.Spec, ov cliOverrides, grants *[]nodegraph.Capability) (allowPrivate bool) {
	endpoint := agent.Endpoint{Provider: ov.provider, BaseURL: ov.baseURL}

	for _, id := range spec.SortedNodeIDs() {
		ns := spec.Nodes[id]
		if ns.Params == nil {
			ns.Params = make(map[string]any)
		}

		switch ns.Type {
		case nodes.PromptSourceID:
			if ov.prompt != "" {
				ns.Params["prompt"] = ov.prompt
				ns.Params["emit_initial"] = true
			} else if ov.interactive {
				ns.Params["prompt"] = ""
				ns.Params["emit_initial"] = false
			}

		case nodes.SVGCoderID, nodes.VisionCriticID:
			if ov.noEngine {
				ns.Params["provider"] = "mock"
				delete(ns.Params, "base_url")
			} else {
				if endpoint.Apply(&ns, grants) {
					allowPrivate = true
				}
				if ns.Type == nodes.SVGCoderID {
					if ov.model != "" {
						ns.Params["model"] = ov.model
					}
					if ov.coderMode != "" {
						ns.Params["mode"] = ov.coderMode
					}
				} else if ov.visionModel != "" {
					ns.Params["model"] = ov.visionModel
				} else if ov.model != "" {
					ns.Params["model"] = ov.model
				}
			}
		}
		spec.Nodes[id] = ns
	}
	return allowPrivate
}

func runDemo(
	ctx context.Context,
	spec *nodegraph.Spec,
	cat *nebula.Catalog,
	policy nebula.Policy,
	fps float64,
	saveSVGPath string,
	savePNGPath string,
	stdout, stderr io.Writer,
) int {
	demoSpec := spec.Clone()
	watched := make(map[string]string)
	for _, id := range demoSpec.SortedNodeIDs() {
		ns := demoSpec.Nodes[id]
		if ns.Type.String() == "surface/image@1" {
			if ns.Params == nil {
				ns.Params = make(map[string]any)
			}
			ns.Params["mode"] = "discard"
			demoSpec.Nodes[id] = ns
		}
		if ns.Type == nodes.SVGDocID {
			watched[id] = "*"
		}
	}

	clk, err := nebula.NewTickerClock(fps)
	if err != nil {
		fmt.Fprintf(stderr, "svgpad: %v\n", err)
		return 2
	}

	var (
		mu          sync.Mutex
		latestSVG   string
		latestFrame *image.RGBA
		diags       []nebula.Diagnostic
	)

	// Why each document's last version was refused, until a valid one replaces it.
	problems := make(map[string]string)
	startsTurn := agent.StartsTurn(demoSpec, cat)

	eng, err := nebula.NewEngine(demoSpec, cat, nebula.EngineOptions{
		Policy:               policy,
		Clock:                clk,
		StopAfterFirstRender: !startsTurn,
		Tap: nebula.TapConfig{
			WatchedNodes: watched,
		},
		OnTap: func(ev nebula.OutletTapEvent) {
			s, ok := ev.Value.StringVal()
			if !ok {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch ev.Outlet {
			case "svg":
				latestSVG = s
				delete(problems, ev.NodeID)
			case "error":
				problems[ev.NodeID] = s
			}
		},
		OnRender: func(ev nebula.FrameRenderEvent) {
			if ev.Frame != nil {
				mu.Lock()
				latestFrame = ev.Frame.RGBA()
				mu.Unlock()
			}
		},
		OnDiagnostic: func(d nebula.Diagnostic) {
			if d.Level == nebula.DiagError || d.Level == nebula.DiagFault {
				mu.Lock()
				diags = append(diags, d)
				mu.Unlock()
			}
		},
	})
	if err != nil {
		fmt.Fprintf(stderr, "svgpad: %v\n", err)
		return 1
	}

	if err := agent.RunOnce(ctx, eng); err != nil {
		fmt.Fprintf(stderr, "svgpad: %v\n", err)
		return 1
	}

	mu.Lock()
	svgOut := latestSVG
	frameOut := latestFrame
	errDiags := slices.Clone(diags)
	mu.Unlock()

	if len(errDiags) > 0 {
		for _, d := range errDiags {
			fmt.Fprintf(stderr, "svgpad [%s] %s: %s (%v)\n", d.Level, d.NodeID, d.Message, d.Err)
		}
		return 1
	}
	for _, id := range demoSpec.SortedNodeIDs() {
		if why, bad := problems[id]; bad {
			fmt.Fprintf(stderr, "svgpad: the model's last drawing is not valid (%s): %s\n", id, why)
			return 1
		}
	}
	if startsTurn && svgOut == "" {
		fmt.Fprintln(stderr, "svgpad: the model finished without a drawing")
		return 1
	}
	if frameOut == nil {
		fmt.Fprintln(stderr, "svgpad: graph exited without rendering a viewport frame")
		return 1
	}

	if strings.TrimSpace(saveSVGPath) != "" && svgOut != "" {
		if err := os.WriteFile(filepath.Clean(saveSVGPath), []byte(svgOut), 0o644); err != nil {
			fmt.Fprintf(stderr, "svgpad: --save-svg: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(savePNGPath) != "" {
		pngBytes, err := svgdoc.EncodePNG(frameOut)
		if err != nil {
			fmt.Fprintf(stderr, "svgpad: --save-png encode: %v\n", err)
			return 1
		}
		if err := os.WriteFile(filepath.Clean(savePNGPath), pngBytes, 0o644); err != nil {
			fmt.Fprintf(stderr, "svgpad: --save-png write: %v\n", err)
			return 1
		}
	}

	stats := eng.Stats()
	valRes := svgdoc.Validate([]byte(svgOut))
	b := frameOut.Bounds()
	fmt.Fprintf(
		stdout,
		"svgpad demo ok: patch=%s nodes=%d edges=%d frame=%dx%d svg_bytes=%d elements=%d emitted=%d renders=%d\n",
		demoSpec.Name,
		len(demoSpec.Nodes),
		len(demoSpec.Edges),
		b.Dx(),
		b.Dy(),
		len(svgOut),
		valRes.Metadata.TotalElements,
		stats.Emitted,
		stats.SurfaceRenders,
	)
	return 0
}

type studioRunArgs struct {
	spec          *nodegraph.Spec
	specPath      string
	cat           *nebula.Catalog
	libDirs       []string
	policy        nebula.Policy
	fps           float64
	startStudio   bool
	modeStr       string
	layoutStr     string
	showInspector bool
	mcpListen     string
	stdin         io.Reader
	stdout        io.Writer
	stderr        io.Writer
}

func runStudio(ctx context.Context, a studioRunArgs) int {
	var mode editor.RenderMode
	switch strings.ToLower(strings.TrimSpace(a.modeStr)) {
	case "vector":
		mode = editor.RenderVector
	case "grid":
		mode = editor.RenderGrid
	default:
		fmt.Fprintf(a.stderr, "svgpad: invalid --mode %q (expected vector or grid)\n", a.modeStr)
		return 2
	}

	var layout studio.LayoutMode
	switch strings.ToLower(strings.TrimSpace(a.layoutStr)) {
	case "split":
		layout = studio.LayoutSplit
	case "graph":
		layout = studio.LayoutGraphFull
	case "output":
		layout = studio.LayoutOutputFull
	default:
		fmt.Fprintf(a.stderr, "svgpad: invalid --layout %q (expected split, graph, or output)\n", a.layoutStr)
		return 2
	}

	clk, err := nebula.NewTickerClock(a.fps)
	if err != nil {
		fmt.Fprintf(a.stderr, "svgpad: %v\n", err)
		return 2
	}

	specPath := a.specPath
	var onSave func(*nodegraph.Spec, []byte) (string, error)
	if specPath == "" {
		defaultName := a.spec.Name
		if defaultName == "" {
			defaultName = "svgpad"
		}
		onSave = func(_ *nodegraph.Spec, canonicalYAML []byte) (string, error) {
			outPath := defaultName + ".yaml"
			if wErr := os.WriteFile(outPath, canonicalYAML, 0o644); wErr != nil {
				return "", wErr
			}
			return "Saved " + outPath, nil
		}
	}

	st, err := studio.New(ctx, studio.Config{
		InitialSpec:         a.spec,
		SpecPath:            specPath,
		OnSave:              onSave,
		Catalog:             a.cat,
		LibraryDirs:         a.libDirs,
		Policy:              a.policy,
		Clock:               clk,
		Mode:                mode,
		Layout:              layout,
		GraphLayout:         editor.DefaultLayoutOptions(),
		ShowInspector:       a.showInspector,
		AutoTriggerOnReload: true,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "svgpad: studio: %v\n", err)
		return 1
	}
	configureStudioStartupUX(st)

	rootUI, err := app.New(ctx, app.Config{
		Studio:      st,
		StartStudio: a.startStudio,
	})
	if err != nil {
		_ = st.Shutdown()
		fmt.Fprintf(a.stderr, "svgpad: app: %v\n", err)
		return 1
	}

	prog := tea.NewProgram(rootUI, teaProgramOptions(ctx, a.stdin, a.stdout)...)

	var (
		mcpBridge   *studio.RemoteBridge
		mcpListener *mcp.Listener
	)
	if strings.TrimSpace(a.mcpListen) != "" {
		mcpBridge = studio.NewRemoteBridge(st)
		mcpBridge.BindProgram(prog.Send)
		mcpSrv, mErr := mcp.NewServer(mcp.Config{
			Version:     appVersion,
			Catalog:     a.cat,
			LibraryDirs: a.libDirs,
			Policy:      a.policy,
			Studio:      mcpBridge,
		})
		if mErr != nil {
			_ = st.Shutdown()
			fmt.Fprintf(a.stderr, "svgpad: --mcp-listen: %v\n", mErr)
			return 1
		}
		ln, lErr := mcp.ListenLoopback(ctx, a.mcpListen, mcpSrv)
		if lErr != nil {
			mcpBridge.Close()
			_ = st.Shutdown()
			fmt.Fprintf(a.stderr, "svgpad: --mcp-listen: %v\n", lErr)
			return 1
		}
		mcpListener = ln
		st.SetStatusBanner("MCP live co-editing on " + ln.Addr())
	}

	_, progErr := prog.Run()
	if mcpBridge != nil {
		mcpBridge.Close()
	}
	if mcpListener != nil {
		_ = mcpListener.Close()
	}
	shutErr := st.Shutdown()
	if progErr != nil && ctx.Err() == nil {
		fmt.Fprintf(a.stderr, "svgpad: %v\n", progErr)
		return 1
	}
	if shutErr != nil {
		fmt.Fprintf(a.stderr, "svgpad: %v\n", shutErr)
		return 1
	}
	return 0
}

func configureStudioStartupUX(st *studio.Model) {
	if st == nil || st.Editor() == nil {
		return
	}
	ed := st.Editor()
	spec := ed.Spec()
	if spec == nil {
		return
	}

	var promptNodeID string
	for _, id := range spec.SortedNodeIDs() {
		ns := spec.Nodes[id]
		switch ns.Type {
		case nodes.PromptSourceID:
			if promptNodeID == "" {
				promptNodeID = id
			}
			_ = ed.SetNodeParamsExpanded(id, true)
		case nodes.GateID:
			_ = ed.SetNodeParamsExpanded(id, true)
		}
	}

	if promptNodeID != "" {
		ed.SelectNode(promptNodeID)
		st.SetPinnedParamNode(promptNodeID)
		st.SetStatusBanner("Edit prompt below · [⚡Bang / b] generate · select doc + [t] toggle SVG source")
	}
}

func teaProgramOptions(ctx context.Context, stdin io.Reader, stdout io.Writer) []tea.ProgramOption {
	opts := []tea.ProgramOption{
		tea.WithContext(ctx),
		tea.WithoutSignalHandler(),
	}
	if runtime.GOOS == "js" {
		opts = append(opts, tea.WithFPS(30))
	}
	if stdin != nil && stdin != os.Stdin {
		opts = append(opts, tea.WithInput(stdin))
	}
	if stdout != nil && stdout != os.Stdout {
		opts = append(opts, tea.WithOutput(stdout))
	}
	return opts
}
