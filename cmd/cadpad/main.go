// Command cadpad launches an interactive 3D Lua SDF CAD modeling environment
// and Nebula Studio node-graph patchbay powered by charm.land/fantasy,
// gsdf (including forge/threads & forge/textsdf), WebGPU sphere-tracing, and ntlayout.
package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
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
	"nimbleterminal.dev/nebula-apps/cadpad/app"
	"nimbleterminal.dev/nebula-apps/cadpad/caddoc"
	"nimbleterminal.dev/nebula-apps/cadpad/nodes"
	"nimbleterminal.dev/nebula-apps/cadpad/presets"
	"nimbleterminal.dev/nebula-apps/llm"
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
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
	fs := pflag.NewFlagSet("cadpad", pflag.ContinueOnError)
	fs.SetOutput(stderr)

	presetName := fs.String("preset", presets.Small, "Embedded preset patch: cadpad-small, cadpad-vision-loop, cadpad-showdown, or cadpad-shader-fx")
	specFile := fs.String("spec", "", "Load a custom ntnodegraph YAML/JSON spec file instead of an embedded preset")
	listPresets := fs.Bool("list-presets", false, "List embedded cadpad preset patches and exit")
	printVersion := fs.BoolP("version", "v", false, "Print version and exit")

	provider := fs.String("provider", "", "Override LLM provider on agent nodes (mock, ollama, kronk, llamacpp, lmstudio, vllm, openaicompat, openai, openrouter, anthropic, google, ds4go)")
	model := fs.String("model", "", "Override model ID on agent/cad-coder@1 nodes")
	baseURL := fs.String("base-url", "", "Override HTTP API base URL on agent nodes")
	apiKey := fs.String("api-key", "", "Override API key on agent nodes (prefer env vars)")
	coderMode := fs.String("coder-mode", "", "Override authoring mode on agent/cad-coder@1: auto, raw, or tools")
	visionModel := fs.String("vision-model", "", "Override model ID on agent/vision@1 nodes")
	promptOverride := fs.String("prompt", "", "Override initial prompt text on source/prompt@1")
	noEngine := fs.Bool("no-engine", false, "Run deterministically offline using the procedural CAD mock provider (zero network)")

	capFlags := fs.StringArray("cap", nil, "Grant additional host capability (repeatable; gpu is granted by default unless --no-gpu)")
	noGPUCap := fs.Bool("no-gpu", false, "Do not grant the gpu capability by default")
	libFlags := fs.StringArray("lib", nil, "Load workspace subgraph component library directory (repeatable)")
	cadLibDir := fs.String("cad-lib", "cadlib", "Confined Lua parametric CAD module library directory (os.Root; empty disables disk library)")
	cadLibReadOnly := fs.Bool("cad-lib-readonly", false, "Mount --cad-lib as read-only (disables lib_write/lib_edit and /lib save)")
	allowPrivateNet := fs.Bool("allow-private-net", false, "Allow HTTP connections to loopback/private addresses")
	gpuBackendStr := fs.String("gpu-backend", "auto", "GPU backend: auto (WebGPU with CPU fallback), wgpu, or software")

	fps := fs.Float64("fps", nebula.DefaultFPS, "Frame clock frequency in Hz")
	startStudio := fs.Bool("studio", false, "Start directly in the Nebula Studio node-graph patchbay (Ctrl+G toggles anytime)")
	modeStr := fs.String("mode", "vector", "Studio canvas render mode: vector (Kitty/half-block) or grid")
	layoutStr := fs.String("layout", "split", "Initial Studio layout: split, graph, or output")
	showInspector := fs.Bool("inspector", true, "Open the right-hand node inspector panel in Studio")
	mcpListen := fs.String("mcp-listen", "", "Expose a loopback/unix MCP live co-editing endpoint in Studio (e.g. 127.0.0.1:9778)")
	mcpStdio := fs.Bool("mcp-stdio", false, "Serve Model Context Protocol (MCP) tools for cadpad over stdio and exit")

	demoMode := fs.Bool("demo", false, "Execute one-shot headless verification/render and print telemetry summary")
	logFile := fs.String("log-file", "", "Append structured LLM/tool/error diagnostics to path (or set $NEBULA_APPS_LOG)")
	saveLua := fs.String("save-lua", "", "Write validated Lua CAD script to path (with --demo)")
	saveSTL := fs.String("save-stl", "", "Write binary STL 3D mesh to path (with --demo)")
	savePNG := fs.String("save-png", "", "Write rendered 3D viewport PNG to path (with --demo)")
	saveSheet := fs.String("save-sheet", "", "Write 2x2 CAD contact-sheet PNG to path (with --demo)")

	if err := fs.Parse(args); err != nil {
		if err == pflag.ErrHelp {
			return 0
		}
		return 2
	}
	if *printVersion {
		fmt.Fprintf(stdout, "cadpad %s\n", version)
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
		fmt.Fprintln(stderr, "cadpad: expected at most one optional [spec.yaml] argument")
		return 2
	}
	if strings.TrimSpace(*logFile) != "" {
		closer, lErr := llm.OpenLogFile(strings.TrimSpace(*logFile))
		if lErr != nil {
			fmt.Fprintf(stderr, "cadpad: --log-file: %v\n", lErr)
			return 1
		}
		defer func() { _ = closer.Close() }()
	}

	gpuBackend, err := nebula.ParseGPUBackendMode(*gpuBackendStr)
	if err != nil {
		fmt.Fprintf(stderr, "cadpad: %v\n", err)
		return 2
	}

	var grants []nodegraph.Capability
	if !*noGPUCap {
		grants = append(grants, nodegraph.Capability{Kind: "gpu"})
	}
	for _, rawCap := range *capFlags {
		c, cErr := nodegraph.ParseCapability(rawCap)
		if cErr != nil {
			fmt.Fprintf(stderr, "cadpad: invalid --cap %q: %v\n", rawCap, cErr)
			return 2
		}
		ensureCapability(&grants, c)
	}

	cat := nodes.Catalog()

	targetSpecPath := strings.TrimSpace(*specFile)
	if fs.NArg() == 1 {
		if targetSpecPath != "" {
			fmt.Fprintln(stderr, "cadpad: specify either --spec or a positional [spec.yaml], not both")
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
			fmt.Fprintf(stderr, "cadpad: mcp: %v\n", sErr)
			return 1
		}
		if sErr := srv.ServeStdio(ctx, stdin, stdout); sErr != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "cadpad: mcp: %v\n", sErr)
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
			fmt.Fprintf(stderr, "cadpad: read %s: %v\n", savePath, rErr)
			return 1
		}
		spec, err = nodegraph.Parse(raw)
		if err != nil {
			fmt.Fprintf(stderr, "cadpad: parse %s: %v\n", savePath, err)
			return 1
		}
	} else {
		spec, err = presets.Load(*presetName)
		if err != nil {
			fmt.Fprintf(stderr, "cadpad: %v\n", err)
			return 2
		}
	}

	effectiveCadLib := ""
	if runtime.GOOS != "js" {
		if !*demoMode || fs.Changed("cad-lib") {
			effectiveCadLib = strings.TrimSpace(*cadLibDir)
		}
	}

	autoPrivateNet := applyCLIOverrides(spec, cliOverrides{
		interactive:    !*demoMode,
		noEngine:       *noEngine,
		provider:       strings.TrimSpace(*provider),
		model:          strings.TrimSpace(*model),
		baseURL:        strings.TrimSpace(*baseURL),
		apiKey:         strings.TrimSpace(*apiKey),
		coderMode:      strings.TrimSpace(*coderMode),
		visionModel:    strings.TrimSpace(*visionModel),
		prompt:         strings.TrimSpace(*promptOverride),
		cadLibDir:      effectiveCadLib,
		cadLibChanged:  fs.Changed("cad-lib"),
		cadLibReadOnly: *cadLibReadOnly,
		cadROChanged:   fs.Changed("cad-lib-readonly"),
	}, &grants)

	policy := nebula.Policy{
		Grants:          grants,
		AllowPrivateNet: *allowPrivateNet || autoPrivateNet,
		GPUBackend:      gpuBackend,
	}

	if *demoMode {
		return runDemo(ctx, spec, cat, policy, *fps, demoExportArgs{
			saveLua:   *saveLua,
			saveSTL:   *saveSTL,
			savePNG:   *savePNG,
			saveSheet: *saveSheet,
		}, stdout, stderr)
	}

	return runStudio(ctx, studioRunArgs{
		spec:           spec,
		specPath:       savePath,
		cat:            cat,
		libDirs:        *libFlags,
		cadLibDir:      effectiveCadLib,
		cadLibReadOnly: *cadLibReadOnly,
		policy:         policy,
		fps:            *fps,
		startStudio:    *startStudio,
		modeStr:        *modeStr,
		layoutStr:      *layoutStr,
		showInspector:  *showInspector,
		mcpListen:      *mcpListen,
		stdin:          stdin,
		stdout:         stdout,
		stderr:         stderr,
	})
}

type cliOverrides struct {
	interactive    bool
	noEngine       bool
	provider       string
	model          string
	baseURL        string
	apiKey         string
	coderMode      string
	visionModel    string
	prompt         string
	cadLibDir      string
	cadLibChanged  bool
	cadLibReadOnly bool
	cadROChanged   bool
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
			} else if ov.interactive {
				ns.Params["prompt"] = ""
				ns.Params["emit_initial"] = false
			}

		case nodes.CADDocID:
			if ov.cadLibChanged || (ov.cadLibDir != "" && stringParam(ns.Params, "library_dir") == "") {
				ns.Params["library_dir"] = ov.cadLibDir
			}

		case nodes.CADCoderID, svgnodes.VisionCriticID:
			if ns.Type == nodes.CADCoderID {
				if ov.cadLibChanged || (ov.cadLibDir != "" && stringParam(ns.Params, "library_dir") == "") {
					ns.Params["library_dir"] = ov.cadLibDir
				}
				if ov.cadROChanged || stringParam(ns.Params, "library_dir") != "" {
					ns.Params["library_writable"] = !ov.cadLibReadOnly && stringParam(ns.Params, "library_dir") != ""
				}
			}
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
				if ns.Type == nodes.CADCoderID {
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
	saveLua   string
	saveSTL   string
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
		case nodes.CADDocID:
			watched[id] = "*"
		case nodes.SDFRaymarchID, nodes.CADSheetID:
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
		fmt.Fprintf(stderr, "cadpad: %v\n", err)
		return 2
	}

	var (
		mu          sync.Mutex
		latestLua   string
		latestDoc   *caddoc.Document
		latestFrame *image.RGBA
		latestSheet *image.RGBA
		renderBadge string
		diags       []nebula.Diagnostic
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
			case "lua":
				if s, ok := ev.Value.StringVal(); ok {
					latestLua = s
				}
			case "scene":
				if scn, ok := ev.Value.Scene(); ok {
					if doc, ok := caddoc.DocumentFromScene(scn); ok {
						latestDoc = doc
					}
				}
			case "mode":
				if s, ok := ev.Value.StringVal(); ok {
					renderBadge = s
				}
			case "texture":
				if ev.Frame != nil {
					latestFrame = ev.Frame.RGBA()
				}
			case "frame":
				if ev.Frame != nil {
					if demoSpec.Nodes[ev.NodeID].Type == nodes.CADSheetID {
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
		fmt.Fprintf(stderr, "cadpad: %v\n", err)
		return 1
	}

	if err := eng.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "cadpad: %v\n", err)
		return 1
	}

	mu.Lock()
	luaOut := latestLua
	docOut := latestDoc
	frameOut := latestFrame
	sheetOut := latestSheet
	badgeOut := renderBadge
	errDiags := slices.Clone(diags)
	mu.Unlock()

	if len(errDiags) > 0 {
		for _, d := range errDiags {
			fmt.Fprintf(stderr, "cadpad [%s] %s: %s (%v)\n", d.Level, d.NodeID, d.Message, d.Err)
		}
		return 1
	}
	if frameOut == nil {
		fmt.Fprintln(stderr, "cadpad: graph exited without rendering a 3D viewport frame")
		return 1
	}

	if strings.TrimSpace(exp.saveLua) != "" && luaOut != "" {
		if err := os.WriteFile(filepath.Clean(exp.saveLua), []byte(luaOut), 0o644); err != nil {
			fmt.Fprintf(stderr, "cadpad: --save-lua: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(exp.saveSTL) != "" && docOut != nil {
		var stlBuf bytes.Buffer
		if _, err := caddoc.ExportSTL(&stlBuf, docOut, "", 192); err != nil {
			fmt.Fprintf(stderr, "cadpad: --save-stl: %v\n", err)
			return 1
		}
		if err := os.WriteFile(filepath.Clean(exp.saveSTL), stlBuf.Bytes(), 0o644); err != nil {
			fmt.Fprintf(stderr, "cadpad: --save-stl write: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(exp.savePNG) != "" {
		pngBytes, err := caddoc.EncodePNG(frameOut)
		if err != nil {
			fmt.Fprintf(stderr, "cadpad: --save-png encode: %v\n", err)
			return 1
		}
		if err := os.WriteFile(filepath.Clean(exp.savePNG), pngBytes, 0o644); err != nil {
			fmt.Fprintf(stderr, "cadpad: --save-png write: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(exp.saveSheet) != "" {
		if sheetOut == nil && docOut != nil {
			sheetOut, err = caddoc.RenderContactSheet(docOut, 768, 576)
			if err != nil {
				fmt.Fprintf(stderr, "cadpad: --save-sheet render: %v\n", err)
				return 1
			}
		}
		if sheetOut != nil {
			pngBytes, err := caddoc.EncodePNG(sheetOut)
			if err != nil {
				fmt.Fprintf(stderr, "cadpad: --save-sheet encode: %v\n", err)
				return 1
			}
			if err := os.WriteFile(filepath.Clean(exp.saveSheet), pngBytes, 0o644); err != nil {
				fmt.Fprintf(stderr, "cadpad: --save-sheet write: %v\n", err)
				return 1
			}
		}
	}

	stats := eng.Stats()
	b := frameOut.Bounds()
	partCount := 0
	if docOut != nil {
		partCount = docOut.Metadata.PartCount
	}
	if badgeOut == "" {
		badgeOut = "3D"
	}
	fmt.Fprintf(
		stdout,
		"cadpad demo ok: patch=%s mode=%s nodes=%d edges=%d frame=%dx%d lua_bytes=%d parts=%d emitted=%d renders=%d\n",
		demoSpec.Name,
		badgeOut,
		len(demoSpec.Nodes),
		len(demoSpec.Edges),
		b.Dx(),
		b.Dy(),
		len(luaOut),
		partCount,
		stats.Emitted,
		stats.SurfaceRenders,
	)
	return 0
}

type studioRunArgs struct {
	spec           *nodegraph.Spec
	specPath       string
	cat            *nebula.Catalog
	libDirs        []string
	cadLibDir      string
	cadLibReadOnly bool
	policy         nebula.Policy
	fps            float64
	startStudio    bool
	modeStr        string
	layoutStr      string
	showInspector  bool
	mcpListen      string
	stdin          io.Reader
	stdout         io.Writer
	stderr         io.Writer
}

func runStudio(ctx context.Context, a studioRunArgs) int {
	var mode editor.RenderMode
	switch strings.ToLower(strings.TrimSpace(a.modeStr)) {
	case "vector":
		mode = editor.RenderVector
	case "grid":
		mode = editor.RenderGrid
	default:
		fmt.Fprintf(a.stderr, "cadpad: invalid --mode %q (expected vector or grid)\n", a.modeStr)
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
		fmt.Fprintf(a.stderr, "cadpad: invalid --layout %q (expected split, graph, or output)\n", a.layoutStr)
		return 2
	}

	clk, err := nebula.NewTickerClock(a.fps)
	if err != nil {
		fmt.Fprintf(a.stderr, "cadpad: %v\n", err)
		return 2
	}

	specPath := a.specPath
	var onSave func(*nodegraph.Spec, []byte) (string, error)
	if specPath == "" {
		defaultName := a.spec.Name
		if defaultName == "" {
			defaultName = "cadpad"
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
		fmt.Fprintf(a.stderr, "cadpad: studio: %v\n", err)
		return 1
	}
	configureStudioStartupUX(st)

	cadLib := caddoc.DefaultReadOnlyLibrary()
	if strings.TrimSpace(a.cadLibDir) != "" {
		var lErr error
		cadLib, lErr = caddoc.NewLibrary(caddoc.LibraryConfig{
			Root:       strings.TrimSpace(a.cadLibDir),
			AllowWrite: !a.cadLibReadOnly,
		})
		if lErr != nil {
			_ = st.Shutdown()
			fmt.Fprintf(a.stderr, "cadpad: --cad-lib: %v\n", lErr)
			return 1
		}
		defer func() { _ = cadLib.Close() }()
	}

	rootUI, err := app.New(ctx, app.Config{
		Studio:      st,
		StartStudio: a.startStudio,
		Library:     cadLib,
	})
	if err != nil {
		_ = st.Shutdown()
		fmt.Fprintf(a.stderr, "cadpad: app: %v\n", err)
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
			fmt.Fprintf(a.stderr, "cadpad: --mcp-listen: %v\n", mErr)
			return 1
		}
		ln, lErr := mcp.ListenLoopback(ctx, a.mcpListen, mcpSrv)
		if lErr != nil {
			mcpBridge.Close()
			_ = st.Shutdown()
			fmt.Fprintf(a.stderr, "cadpad: --mcp-listen: %v\n", lErr)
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
		fmt.Fprintf(a.stderr, "cadpad: %v\n", progErr)
		return 1
	}
	if shutErr != nil {
		fmt.Fprintf(a.stderr, "cadpad: %v\n", shutErr)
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
		case svgnodes.GateID, nodes.SDFRaymarchID:
			_ = ed.SetNodeParamsExpanded(id, true)
		}
	}

	if promptNodeID != "" {
		ed.SelectNode(promptNodeID)
		st.SetPinnedParamNode(promptNodeID)
		st.SetStatusBanner("Edit prompt below · Drag right-hand viewer to orbit 3D · [t] tap sheet/lua")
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
