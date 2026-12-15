// Command trippad launches an interactive live WGSL shader + 16-slider synthesizer
// and Nebula Studio node-graph patchbay powered by charm.land/fantasy,
// pure-Go gogpu/naga WGSL validation, WebGPU shader/filter/scene3d pipelines, and ntlayout.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"math"
	"net/netip"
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
	"nimbleterminal.dev/nebula-apps/llm"
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/trippad/app"
	"nimbleterminal.dev/nebula-apps/trippad/nodes"
	"nimbleterminal.dev/nebula-apps/trippad/presets"
	"nimbleterminal.dev/nebula-apps/trippad/tripdoc"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
	"nimbleterminal.dev/nebula/mcp"
	"nimbleterminal.dev/nebula/studio"
	nodegraph "nimbleterminal.dev/ntnodegraph"
	"nimbleterminal.dev/ntnodegraph/editor"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(runContext(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := pflag.NewFlagSet("trippad", pflag.ContinueOnError)
	fs.SetOutput(stderr)

	presetName := fs.String("preset", presets.Small, "Embedded preset patch: trippad-small, trippad-vision-loop, trippad-multipass, or trippad-3d-stage")
	specFile := fs.String("spec", "", "Load a custom ntnodegraph YAML/JSON spec file instead of an embedded preset")
	loadTrip := fs.String("load-trip", "", "Load an existing .trip.json shader preset onto transform/trip-doc@1 at startup")
	galleryDir := fs.String("gallery-dir", "", "Optional directory to archive content-addressed .trip.json shader revisions")
	listPresets := fs.Bool("list-presets", false, "List embedded trippad preset patches and exit")
	printVersion := fs.BoolP("version", "v", false, "Print version and exit")

	provider := fs.String("provider", "", "Override LLM provider on agent nodes (mock, ollama, kronk, llamacpp, lmstudio, vllm, openaicompat, openai, openrouter, anthropic, google, ds4go)")
	model := fs.String("model", "", "Override model ID on agent/trip-coder@1 nodes")
	baseURL := fs.String("base-url", "", "Override HTTP API base URL on agent nodes")
	apiKey := fs.String("api-key", "", "Override API key on agent nodes (prefer env vars)")
	coderMode := fs.String("coder-mode", "", "Override authoring mode on agent/trip-coder@1: auto, raw, or tools")
	visionModel := fs.String("vision-model", "", "Override model ID on agent/vision@1 nodes")
	promptOverride := fs.String("prompt", "", "Override initial prompt text on source/prompt@1")
	noEngine := fs.Bool("no-engine", false, "Run deterministically offline using the procedural WGSL mock provider (zero network)")

	capFlags := fs.StringArray("cap", nil, "Grant additional host capability (repeatable; gpu is granted by default unless --no-gpu)")
	noGPUCap := fs.Bool("no-gpu", false, "Do not grant the gpu capability by default")
	libFlags := fs.StringArray("lib", nil, "Load workspace subgraph component library directory (repeatable)")
	allowPrivateNet := fs.Bool("allow-private-net", false, "Allow HTTP connections to loopback/private addresses")
	gpuBackendStr := fs.String("gpu-backend", "auto", "GPU backend: auto (WebGPU with CPU fallback), wgpu, or software")

	fps := fs.Float64("fps", nebula.DefaultFPS, "Frame clock frequency in Hz")
	startStudio := fs.Bool("studio", false, "Start directly in the Nebula Studio node-graph patchbay (Ctrl+G toggles anytime)")
	modeStr := fs.String("mode", "vector", "Studio canvas render mode: vector (Kitty/half-block) or grid")
	layoutStr := fs.String("layout", "split", "Initial Studio layout: split, graph, or output")
	showInspector := fs.Bool("inspector", true, "Open the right-hand node inspector panel in Studio")
	mcpListen := fs.String("mcp-listen", "", "Expose a loopback/unix MCP live co-editing endpoint in Studio (e.g. 127.0.0.1:9779)")
	mcpStdio := fs.Bool("mcp-stdio", false, "Serve Model Context Protocol (MCP) tools for trippad over stdio and exit")

	demoMode := fs.Bool("demo", false, "Execute one-shot headless verification/render and print telemetry summary")
	logFile := fs.String("log-file", "", "Append structured LLM/tool/error diagnostics to path (or set $NEBULA_APPS_LOG)")
	saveTrip := fs.String("save-trip", "", "Write validated .trip.json shader preset to path (with --demo)")
	saveWGSL := fs.String("save-wgsl", "", "Write expanded naga-validated WGSL shader module to path (with --demo)")
	savePNG := fs.String("save-png", "", "Write rendered shader viewport PNG to path (with --demo)")
	saveSheet := fs.String("save-sheet", "", "Write 2x2 temporal motion contact-sheet PNG to path (with --demo)")

	if err := fs.Parse(args); err != nil {
		if err == pflag.ErrHelp {
			return 0
		}
		return 2
	}
	if *printVersion {
		fmt.Fprintf(stdout, "trippad %s\n", version)
		return 0
	}
	if *listPresets {
		for _, name := range presets.Names() {
			sp, err := presets.Load(name)
			if err != nil {
				continue
			}
			fmt.Fprintf(stdout, "%-22s %s\n", name, sp.Description)
		}
		return 0
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "trippad: expected at most one optional [spec.yaml] argument")
		return 2
	}
	if strings.TrimSpace(*logFile) != "" {
		closer, lErr := llm.OpenLogFile(strings.TrimSpace(*logFile))
		if lErr != nil {
			fmt.Fprintf(stderr, "trippad: --log-file: %v\n", lErr)
			return 1
		}
		defer func() { _ = closer.Close() }()
	}

	gpuBackend, err := nebula.ParseGPUBackendMode(*gpuBackendStr)
	if err != nil {
		fmt.Fprintf(stderr, "trippad: %v\n", err)
		return 2
	}

	var grants []nodegraph.Capability
	if !*noGPUCap {
		grants = append(grants, nodegraph.Capability{Kind: "gpu"})
	}
	for _, rawCap := range *capFlags {
		c, cErr := nodegraph.ParseCapability(rawCap)
		if cErr != nil {
			fmt.Fprintf(stderr, "trippad: invalid --cap %q: %v\n", rawCap, cErr)
			return 2
		}
		ensureCapability(&grants, c)
	}

	cat := nodes.Catalog()

	targetSpecPath := strings.TrimSpace(*specFile)
	if fs.NArg() == 1 {
		if targetSpecPath != "" {
			fmt.Fprintln(stderr, "trippad: specify either --spec or a positional [spec.yaml], not both")
			return 2
		}
		targetSpecPath = fs.Arg(0)
	}

	if *mcpStdio {
		srv, sErr := mcp.NewServer(mcp.Config{
			Version:       version,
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
			fmt.Fprintf(stderr, "trippad: mcp: %v\n", sErr)
			return 1
		}
		if sErr := srv.ServeStdio(ctx, stdin, stdout); sErr != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "trippad: mcp: %v\n", sErr)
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
			fmt.Fprintf(stderr, "trippad: read %s: %v\n", savePath, rErr)
			return 1
		}
		spec, err = nodegraph.Parse(raw)
		if err != nil {
			fmt.Fprintf(stderr, "trippad: parse %s: %v\n", savePath, err)
			return 1
		}
	} else {
		spec, err = presets.Load(*presetName)
		if err != nil {
			fmt.Fprintf(stderr, "trippad: %v\n", err)
			return 2
		}
	}

	var loadedPresetJSON string
	if strings.TrimSpace(*loadTrip) != "" {
		p, lErr := tripdoc.LoadPreset(strings.TrimSpace(*loadTrip))
		if lErr != nil {
			fmt.Fprintf(stderr, "trippad: --load-trip: %v\n", lErr)
			return 1
		}
		rawP, mErr := json.Marshal(p)
		if mErr != nil {
			fmt.Fprintf(stderr, "trippad: --load-trip encode: %v\n", mErr)
			return 1
		}
		loadedPresetJSON = string(rawP)
	}

	var gallery *tripdoc.GalleryStore
	if strings.TrimSpace(*galleryDir) != "" {
		gallery, err = tripdoc.NewGalleryStore(strings.TrimSpace(*galleryDir))
		if err != nil {
			fmt.Fprintf(stderr, "trippad: --gallery-dir: %v\n", err)
			return 1
		}
	}

	autoPrivateNet := applyCLIOverrides(spec, cliOverrides{
		interactive:      !*demoMode,
		noEngine:         *noEngine,
		provider:         strings.TrimSpace(*provider),
		model:            strings.TrimSpace(*model),
		baseURL:          strings.TrimSpace(*baseURL),
		apiKey:           strings.TrimSpace(*apiKey),
		coderMode:        strings.TrimSpace(*coderMode),
		visionModel:      strings.TrimSpace(*visionModel),
		prompt:           strings.TrimSpace(*promptOverride),
		loadedPresetJSON: loadedPresetJSON,
	}, &grants)

	policy := nebula.Policy{
		Grants:          grants,
		AllowPrivateNet: *allowPrivateNet || autoPrivateNet,
		GPUBackend:      gpuBackend,
	}

	if *demoMode {
		return runDemo(ctx, spec, cat, policy, *fps, demoExportArgs{
			saveTrip:  *saveTrip,
			saveWGSL:  *saveWGSL,
			savePNG:   *savePNG,
			saveSheet: *saveSheet,
		}, stdout, stderr)
	}

	return runStudio(ctx, studioRunArgs{
		spec:          spec,
		specPath:      savePath,
		cat:           cat,
		libDirs:       *libFlags,
		policy:        policy,
		fps:           *fps,
		startStudio:   *startStudio,
		gallery:       gallery,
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
	interactive      bool
	noEngine         bool
	provider         string
	model            string
	baseURL          string
	apiKey           string
	coderMode        string
	visionModel      string
	prompt           string
	loadedPresetJSON string
}

func applyCLIOverrides(spec *nodegraph.Spec, ov cliOverrides, grants *[]nodegraph.Capability) (allowPrivate bool) {
	explicitEndpoint := ov.provider != "" || ov.baseURL != ""

	for _, id := range spec.SortedNodeIDs() {
		ns := spec.Nodes[id]
		if ns.Params == nil {
			ns.Params = make(map[string]any)
		}

		switch ns.Type {
		case svgnodes.PromptSourceID:
			if ov.prompt != "" {
				ns.Params["prompt"] = ov.prompt
				ns.Params["emit_initial"] = true
			} else if ov.loadedPresetJSON != "" {
				ns.Params["emit_initial"] = false
			} else if ov.interactive {
				ns.Params["prompt"] = ""
				ns.Params["emit_initial"] = false
			}

		case nodes.TripDocID:
			if ov.loadedPresetJSON != "" {
				ns.Params["preset_json"] = ov.loadedPresetJSON
				ns.Params["emit_initial"] = true
			} else if ov.interactive && ov.prompt == "" {
				ns.Params["emit_initial"] = true
			}

		case nodes.TripCoderID, svgnodes.VisionCriticID:
			if ov.noEngine {
				ns.Params["provider"] = "mock"
				delete(ns.Params, "base_url")
			} else {
				if ov.provider != "" {
					ns.Params["provider"] = ov.provider
				}
				if ov.baseURL != "" {
					ns.Params["base_url"] = ov.baseURL
				}
				if ov.apiKey != "" {
					ns.Params["api_key"] = ov.apiKey
				}
				if ns.Type == nodes.TripCoderID {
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

				if explicitEndpoint {
					host := llm.TargetHost(llm.Config{
						Provider: stringParam(ns.Params, "provider"),
						BaseURL:  stringParam(ns.Params, "base_url"),
					})
					if host != "" {
						if capVal, err := nodegraph.ParseCapability("net:" + host); err == nil {
							ensureCapability(&ns.Capabilities, capVal)
							ensureCapability(grants, capVal)
							if isLoopbackOrPrivateHost(host) {
								allowPrivate = true
							}
						}
					}
				}
			}
		}
		spec.Nodes[id] = ns
	}
	return allowPrivate
}

func stringParam(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func ensureCapability(list *[]nodegraph.Capability, req nodegraph.Capability) {
	for _, existing := range *list {
		if existing.Covers(req) {
			return
		}
	}
	*list = append(*list, req)
}

func isLoopbackOrPrivateHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.IsLoopback() || addr.IsPrivate()
}

type demoExportArgs struct {
	saveTrip  string
	saveWGSL  string
	savePNG   string
	saveSheet string
}

func runDemo(
	ctx context.Context,
	spec *nodegraph.Spec,
	cat *nebula.Catalog,
	policy nebula.Policy,
	fps float64,
	exp demoExportArgs,
	stdout, stderr io.Writer,
) int {
	demoSpec := spec.Clone()
	watched := make(map[string]string)
	fullRes := make(map[string]bool)

	for _, id := range demoSpec.SortedNodeIDs() {
		ns := demoSpec.Nodes[id]
		if ns.Type.Namespace == nodegraph.NamespaceSurface {
			if ns.Params == nil {
				ns.Params = make(map[string]any)
			}
			ns.Params["mode"] = "discard"
			demoSpec.Nodes[id] = ns
		}
		switch ns.Type {
		case nodes.TripDocID:
			watched[id] = "*"
		case nodes.TripSheetID:
			watched[id] = "*"
			fullRes[id] = true
		default:
			if ns.Type.Namespace == nodegraph.NamespaceGPU {
				watched[id] = "*"
				fullRes[id] = true
			}
		}
	}

	clk, err := nebula.NewTickerClock(fps)
	if err != nil {
		fmt.Fprintf(stderr, "trippad: %v\n", err)
		return 2
	}

	var (
		mu           sync.Mutex
		latestSpec   string
		latestWGSL   string
		latestPreset tripdoc.Preset
		latestFrame  *image.RGBA
		latestSheet  *image.RGBA
		latestMotion float64
		diags        []nebula.Diagnostic
	)

	eng, err := nebula.NewEngine(demoSpec, cat, nebula.EngineOptions{
		Policy:               policy,
		Clock:                clk,
		StopAfterFirstRender: true,
		Tap: nebula.TapConfig{
			WatchedNodes: watched,
			FullResNodes: fullRes,
		},
		OnTap: func(ev nebula.OutletTapEvent) {
			mu.Lock()
			defer mu.Unlock()
			switch ev.Outlet {
			case "spec":
				if s, ok := ev.Value.StringVal(); ok {
					latestSpec = s
					_ = json.Unmarshal([]byte(s), &latestPreset)
				}
			case "wgsl":
				if s, ok := ev.Value.StringVal(); ok {
					latestWGSL = s
				}
			case "motion":
				if pct, ok := ev.Value.Number(); ok {
					latestMotion = pct
				}
			case "texture":
				if ev.Frame != nil {
					latestFrame = ev.Frame.RGBA()
				}
			case "frame":
				if ev.Frame != nil {
					if demoSpec.Nodes[ev.NodeID].Type == nodes.TripSheetID {
						latestSheet = ev.Frame.RGBA()
					} else {
						latestFrame = ev.Frame.RGBA()
					}
				}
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
		fmt.Fprintf(stderr, "trippad: %v\n", err)
		return 1
	}

	if err := eng.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "trippad: %v\n", err)
		return 1
	}

	mu.Lock()
	specOut := latestSpec
	wgslOut := latestWGSL
	presetOut := latestPreset
	frameOut := latestFrame
	sheetOut := latestSheet
	motionOut := latestMotion
	errDiags := slices.Clone(diags)
	mu.Unlock()

	if len(errDiags) > 0 {
		for _, d := range errDiags {
			fmt.Fprintf(stderr, "trippad [%s] %s: %s (%v)\n", d.Level, d.NodeID, d.Message, d.Err)
		}
		return 1
	}
	if frameOut == nil {
		fmt.Fprintln(stderr, "trippad: graph exited without rendering a shader viewport frame")
		return 1
	}

	if strings.TrimSpace(exp.saveTrip) != "" {
		if presetOut.Shader != "" {
			if err := tripdoc.SavePreset(filepath.Clean(exp.saveTrip), presetOut); err != nil {
				fmt.Fprintf(stderr, "trippad: --save-trip: %v\n", err)
				return 1
			}
		} else if specOut != "" {
			if err := os.WriteFile(tripdoc.TripFilename(filepath.Clean(exp.saveTrip)), []byte(specOut+"\n"), 0o644); err != nil {
				fmt.Fprintf(stderr, "trippad: --save-trip write: %v\n", err)
				return 1
			}
		}
	}
	if strings.TrimSpace(exp.saveWGSL) != "" && wgslOut != "" {
		_, fullWGSL := nebulanodes.ExpandShaderSource(wgslOut)
		if err := os.WriteFile(filepath.Clean(exp.saveWGSL), []byte(fullWGSL), 0o644); err != nil {
			fmt.Fprintf(stderr, "trippad: --save-wgsl: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(exp.savePNG) != "" {
		pngBytes, err := tripdoc.EncodePNG(frameOut)
		if err != nil {
			fmt.Fprintf(stderr, "trippad: --save-png encode: %v\n", err)
			return 1
		}
		if err := os.WriteFile(filepath.Clean(exp.savePNG), pngBytes, 0o644); err != nil {
			fmt.Fprintf(stderr, "trippad: --save-png write: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(exp.saveSheet) != "" {
		if sheetOut == nil {
			arr, _ := presetOut.ResolvedValues()
			var quads [4]*image.RGBA
			for i, tSec := range tripdoc.DefaultSheetTimes {
				quads[i] = renderDemoFallbackQuad(384, 256, tSec, arr)
			}
			sheetOut, motionOut = tripdoc.ComposeTemporalSheet(768, 512, tripdoc.DefaultSheetTimes, quads)
		}
		pngBytes, err := tripdoc.EncodePNG(sheetOut)
		if err != nil {
			fmt.Fprintf(stderr, "trippad: --save-sheet encode: %v\n", err)
			return 1
		}
		if err := os.WriteFile(filepath.Clean(exp.saveSheet), pngBytes, 0o644); err != nil {
			fmt.Fprintf(stderr, "trippad: --save-sheet write: %v\n", err)
			return 1
		}
	}

	stats := eng.Stats()
	b := frameOut.Bounds()
	fmt.Fprintf(
		stdout,
		"trippad demo ok: patch=%s nodes=%d edges=%d frame=%dx%d wgsl_bytes=%d params=%d motion=%.1f%% emitted=%d renders=%d\n",
		demoSpec.Name,
		len(demoSpec.Nodes),
		len(demoSpec.Edges),
		b.Dx(),
		b.Dy(),
		len(wgslOut),
		len(presetOut.Params),
		motionOut,
		stats.Emitted,
		stats.SurfaceRenders,
	)
	return 0
}

func renderDemoFallbackQuad(w, h int, t float32, params [tripdoc.MaxParams]float32) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	speed := max(0.2, float64(params[0]))
	scale := max(0.5, float64(params[1]))
	phase := float64(t) * speed
	for y := range h {
		ny := (float64(y)/float64(max(1, h)) - 0.5) * 2.0 * scale
		for x := range w {
			nx := (float64(x)/float64(max(1, w)) - 0.5) * 2.0 * scale
			v := math.Sin(nx*2.5+phase) + math.Cos(ny*2.5-phase*0.8)
			off := img.PixOffset(x, y)
			img.Pix[off] = uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2]))))
			img.Pix[off+1] = uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2])+0.33)))
			img.Pix[off+2] = uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2])+0.67)))
			img.Pix[off+3] = 255
		}
	}
	return img
}

type studioRunArgs struct {
	spec          *nodegraph.Spec
	specPath      string
	cat           *nebula.Catalog
	libDirs       []string
	policy        nebula.Policy
	fps           float64
	startStudio   bool
	gallery       *tripdoc.GalleryStore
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
		fmt.Fprintf(a.stderr, "trippad: invalid --mode %q (expected vector or grid)\n", a.modeStr)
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
		fmt.Fprintf(a.stderr, "trippad: invalid --layout %q (expected split, graph, or output)\n", a.layoutStr)
		return 2
	}

	clk, err := nebula.NewTickerClock(a.fps)
	if err != nil {
		fmt.Fprintf(a.stderr, "trippad: %v\n", err)
		return 2
	}

	specPath := a.specPath
	var onSave func(*nodegraph.Spec, []byte) (string, error)
	if specPath == "" {
		defaultName := a.spec.Name
		if defaultName == "" {
			defaultName = "trippad"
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
		fmt.Fprintf(a.stderr, "trippad: studio: %v\n", err)
		return 1
	}
	configureStudioStartupUX(st)

	rootUI, err := app.New(ctx, app.Config{
		Studio:      st,
		StartStudio: a.startStudio,
		Gallery:     a.gallery,
	})
	if err != nil {
		_ = st.Shutdown()
		fmt.Fprintf(a.stderr, "trippad: app: %v\n", err)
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
			Version:     version,
			Catalog:     a.cat,
			LibraryDirs: a.libDirs,
			Policy:      a.policy,
			Studio:      mcpBridge,
		})
		if mErr != nil {
			_ = st.Shutdown()
			fmt.Fprintf(a.stderr, "trippad: --mcp-listen: %v\n", mErr)
			return 1
		}
		ln, lErr := mcp.ListenLoopback(ctx, a.mcpListen, mcpSrv)
		if lErr != nil {
			mcpBridge.Close()
			_ = st.Shutdown()
			fmt.Fprintf(a.stderr, "trippad: --mcp-listen: %v\n", lErr)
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
		fmt.Fprintf(a.stderr, "trippad: %v\n", progErr)
		return 1
	}
	if shutErr != nil {
		fmt.Fprintf(a.stderr, "trippad: %v\n", shutErr)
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
		case svgnodes.PromptSourceID:
			if promptNodeID == "" {
				promptNodeID = id
			}
			_ = ed.SetNodeParamsExpanded(id, true)
		case svgnodes.GateID, nebulanodes.GPUShaderID:
			_ = ed.SetNodeParamsExpanded(id, true)
		}
	}

	if promptNodeID != "" {
		ed.SelectNode(promptNodeID)
		st.SetPinnedParamNode(promptNodeID)
		st.SetStatusBanner("Edit prompt below · Live WebGPU WGSL + Sliders · [t] tap sheet/wgsl")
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
