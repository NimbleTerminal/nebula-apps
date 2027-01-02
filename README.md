# nebula-apps

<p>
    <a href="https://github.com/NimbleTerminal/nebula-apps/tags"><img src="https://img.shields.io/github/tag/NimbleTerminal/nebula-apps.svg" alt="Latest Release"></a>
    <a href="https://pkg.go.dev/nimbleterminal.dev/nebula-apps"><img src="https://pkg.go.dev/badge/nimbleterminal.dev/nebula-apps.svg" alt="Go Reference"></a>
    <a href="https://github.com/NimbleTerminal/nebula-apps/actions/workflows/ci.yml"><img src="https://github.com/NimbleTerminal/nebula-apps/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
    <a href="./LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License: MIT"></a>
    <a href="./CODE_OF_CONDUCT.md"><img src="https://img.shields.io/badge/Contributor%20Covenant-2.1-4baaaa.svg" alt="Code Of Conduct"></a>
</p>

Interactive agentic patches and creative instruments built on **Nebula** (`nimbleterminal.dev/nebula`), **`ntlayout`** (`nimbleterminal.dev/ntlayout`), **`ntnodegraph`** (`nimbleterminal.dev/ntnodegraph`), **`ntsvg`** (`nimbleterminal.dev/ntsvg`), **`gsdf` (`forge/threads`, `forge/textsdf`)**, and **[`charm.land/fantasy`](https://charm.land)**.

Rather than baking opaque multi-round agent loops into monolithic TUIs, `nebula-apps` decomposes generation, validation, WebGPU WGSL raymarching/shader composition, rasterization, human approval gates, and multimodal critiques into live, inspectable Max/MSP-style Nebula node graphs—supporting **small local models** (`0.6B`–`8B` via Kronk, Ollama, `llama-server`, LM Studio, vLLM), **hosted frontier models** (OpenAI, Anthropic, Google Gemini, OpenRouter), deterministic **`mock` / `--no-engine`** runs, and optional in-process engines (`drivers/ds4go`).

Every app ships with a declarative **`ntlayout` Experience Mode** (like Max/MSP Presentation Mode, with responsive CSS Grid slots, Kitty graphics compositing, interactive 3D/2D viewports, prompt UX, live streaming output, and `?` help) paired with **`Ctrl+G` live switching** directly into the Nebula Studio node-graph patchbay (`--studio` launches straight into the patchbay).

---

## Install

The apps need Go 1.27 or later. Get them from a clone:

```sh
git clone https://github.com/NimbleTerminal/nebula-apps
cd nebula-apps
go run ./cmd/glyphpad --no-engine   # or cadpad, svgpad, trippad: no model or network needed
```

With [Task](https://taskfile.dev), `task build` puts all four programs in `bin/`.

`go install nimbleterminal.dev/nebula-apps/cmd/...@latest` does not work: Go refuses it for a module with `replace` lines, and this one needs the same forks as Nebula.

---

## Quickstart (`glyphpad` — Unicode & Braille Art + `tuiffects` Cell Shaders)

```sh
# 1. Instant offline procedural Unicode/Braille studio in Experience UI
go run ./cmd/glyphpad --no-engine

# 2. Small local model via Ollama (incremental JSON streaming + deterministic bounds/syntax repair)
go run ./cmd/glyphpad --preset glyphpad-small --provider ollama --model qwen2.5-coder:3b

# 3. Live tuiffects entrance (decrypt/scattered/waves/pour) + matrix-rain / neon-pulse cell shaders
go run ./cmd/glyphpad --preset glyphpad-tuiffects --fx decrypt --no-engine

# 4. Live tool-streaming + coordinate-ruled JetBrains Mono bitmap feeding a spatial Vision Critic
go run ./cmd/glyphpad --preset glyphpad-vision-loop --provider openrouter --model qwen/qwen3-coder --vision-model google/gemini-2.5-flash

# 5. Side-by-side A/B Unicode & Braille model showdown
go run ./cmd/glyphpad --preset glyphpad-showdown --no-engine

# 6. Headless one-shot render + .glyph.json / .ans / .png export
go run ./cmd/glyphpad --demo --no-engine --preset glyphpad-vision-loop --save-glyph out.glyph.json --save-ans out.ans --save-png out.png
```

### `glyphpad` Experience Mode Shortcuts & Slash Commands

| Shortcut / Command | Action |
| :--- | :--- |
| `Tab` | Toggle between **Prompt Bar** and **Stroke Stepper / Cell FX Mode** |
| `b` / `f` (`←` / `→`) · `g` | Step backward/forward stroke-by-stroke (`0` resets to `LIVE`) · Animate stroke construction replay |
| `x` / `X` · `/fx <mode>` | Cycle terminal cell shaders (`none`, `decrypt`, `scattered`, `waves`, `pour`, `neon-pulse`, `matrix-rain`, `crt-amber`, `glitch`) |
| `[` / `]` · `/preset <name>` | Cycle or load built-in starters (`solar-orrery`, `cyber-owl`, `synth-citadel`, `circuit-mandala`) |
| `F2` / `Ctrl+T` | Cycle stage view: **Native Unicode Canvas** → **JetBrains Mono Bitmap + Rulers** → **Ops Debugger** → **Split** |
| `Ctrl+K` / `Ctrl+U` | Quickly clear the prompt input line |
| `Ctrl+F` · `F3` (`Alt+K`) · `Ctrl+E` | Fullscreen canvas · Toggle Spatial Vision Critic gate · Export `.glyph.json`, `.ans`, and `.png` |
| `Ctrl+G` | Live toggle between **Experience Mode** and **Nebula Studio Patchbay** |

---

## Quickstart (`trippad` — Live WebGPU WGSL Shader + 16-Slider Synth)

```sh
# 1. Instant offline procedural WGSL shader synth in Experience UI (16 live sliders + zero network)
go run ./cmd/trippad --no-engine

# 2. Small local model via Ollama (raw WGSL + // @param sliders + deterministic naga repair loop)
go run ./cmd/trippad --preset trippad-small --provider ollama --model qwen2.5-coder:3b

# 3. Live tool-streaming + 2x2 Temporal Motion Contact-Sheet Critic (T=0..2.6s + % motion delta)
go run ./cmd/trippad --preset trippad-vision-loop --provider openrouter --model qwen/qwen3-coder --vision-model google/gemini-2.5-flash

# 4. Multi-pass Buffer-A feedback -> Buffer-B chromatic trail -> WebGPU bloom pipeline
go run ./cmd/trippad --preset trippad-multipass --no-engine

# 5. Live WGSL shader + sliders projected onto an interactive 3D WebGPU diorama stage
go run ./cmd/trippad --preset trippad-3d-stage --no-engine

# 6. Headless one-shot render + .trip.json / .wgsl / .png / 2x2 motion-sheet export
go run ./cmd/trippad --demo --no-engine --preset trippad-vision-loop --save-trip out.trip.json --save-wgsl out.wgsl --save-png out.png --save-sheet sheet.png
```

### `trippad` Experience Mode Shortcuts & Slash Commands

| Shortcut / Command | Action |
| :--- | :--- |
| `Tab` | Toggle focus between **Prompt Bar** and **16-Slider Parameter Panel** |
| `Click/Drag Sliders` · `↑`/`↓` & `←`/`→` | Scrub or step shader parameters live at 60fps with zero WGSL recompilation (`Shift+←/→` steps `±10×`) |
| `r` · `[` / `]` | Randomize all sliders · Cycle built-in starter shaders (`plasma`, `kaleidoscope`, `tunnel`, `fbm-warp`, `feedback-vortex`) |
| `Space` · `/pause` · `/play` | Toggle live animation clock valve (`play_gate`) |
| `/preset` · `/set` · `/save` · `/load` | Load starters, set slider values (`/set speed 1.5`), or save/load portable `.trip.json` presets |
| `F2` / `Ctrl+T` | Cycle stage view: **Live** → **2×2 Temporal Motion** → **WGSL Source** → **Split** |
| `Ctrl+K` / `Ctrl+U` | Quickly clear the prompt input line |
| `Ctrl+F` | Toggle distraction-free **Fullscreen** shader stage |
| `F3` (`Alt+K`) · `Ctrl+E` | Toggle Temporal Motion Critic gate · Export `<patch>.trip.json`, `<patch>.wgsl`, and `<patch>.png` |
| `Ctrl+G` | Live toggle between **Experience Mode** and **Nebula Studio Patchbay** |

---

## Quickstart (`cadpad` — 3D Lua SDF CAD + WebGPU WGSL)

```sh
# 1. Instant offline procedural 3D CAD in Experience UI (WebGPU raymarching + zero network)
go run ./cmd/cadpad --no-engine

# 2. Small local model via Ollama (tool-free raw Lua SDF + deterministic gopher-lua/gsdf repair loop)
go run ./cmd/cadpad --preset cadpad-small --provider ollama --model qwen2.5-coder:3b

# 3. Live tool-streaming + 4-view contact-sheet Vision Critic (F3 toggles the critic gate)
go run ./cmd/cadpad --preset cadpad-vision-loop --provider openrouter --model qwen/qwen3-coder --vision-model google/gemini-2.5-flash

# 4. Side-by-side 3D A/B model showdown (orbiting synchronizes both viewports!)
go run ./cmd/cadpad --preset cadpad-showdown --no-engine

# 5. Composable Shadertoy-style WGSL post-FX pipeline (gpu/sdf-raymarch@1 -> gpu/shader@1)
go run ./cmd/cadpad --preset cadpad-shader-fx --no-engine

# 6. Launch with a custom os.Root-confined Lua parametric CAD library (--cad-lib defaults to ./cadlib)
go run ./cmd/cadpad --cad-lib ./my-cad-lib --provider openaicompat --base-url http://127.0.0.1:8080/v1 --model qwen3-coder:30b

# 7. Launch directly in Nebula Studio (Studio viewer pane also routes 3D mouse orbit/zoom!)
go run ./cmd/cadpad --studio --no-engine

# 8. Headless one-shot render + Lua / binary STL / PNG / 4-view contact-sheet export + structured diagnostics log
go run ./cmd/cadpad --demo --no-engine --preset cadpad-vision-loop --save-lua out.lua --save-stl out.stl --save-png out.png --save-sheet sheet.png --log-file cadpad.log
```

### `cadpad` Experience Mode Shortcuts & Slash Commands

| Shortcut / Command | Action |
| :--- | :--- |
| `Left-Drag` / `Wheel` | Orbit 3D camera / Zoom (1x interactive drag → auto-upgrades to 3x3 SSAA on 150ms settle; also works inside Nebula Studio's viewer!) |
| `Shift-Drag` / `Right-Drag` | Pan 3D camera target (`Double-Click` or `0` when blurred resets camera) |
| `Tab` | Cycle projection: **3D Perspective** → **XY Slice** → **XZ Slice** → **YZ Slice** |
| `[` / `]` | Cycle **Full Assembly** vs individual `cad.part(...)` sub-parts (when prompt blurred with `Esc`) |
| `F2` / `Ctrl+T` | Cycle stage view: **3D** → **4-View Sheet** → **Lua Source** → **Split** (`1`–`4` when blurred) |
| `/lib [list\|search\|show\|save]` | Inspect or save reusable parametric `.lua` modules (`std.fasteners`, `std.enclosures`, `std.gears` + user modules in `--cad-lib`) |
| `Ctrl+Z` / `Ctrl+Y` | Undo / Redo validated Lua SDF revisions |
| `Ctrl+K` / `Ctrl+U` | Quickly clear the prompt input line |
| `F3` / `Alt+K` | Toggle human-in-the-loop 4-View Contact-Sheet Vision Critic gate (`cadpad-vision-loop`) |
| `Ctrl+E` | Export `<patch>.lua`, binary `<patch>.stl` 3D mesh, and `<patch>.png` to disk |
| `Ctrl+G` | Live toggle between **Experience Mode** and **Nebula Studio Patchbay** |
| `F1` / `?` | Toggle quick-help modal overlay |

---

## Quickstart (`svgpad` — 2D Vector SVG Studio)

```sh
# 1. Instant offline procedural mode in Experience UI (no LLM server or API key required)
go run ./cmd/svgpad --no-engine

# 2. Small local model via Ollama (tool-free raw SVG + deterministic Go oksvg repair loop)
go run ./cmd/svgpad --preset svgpad-small --provider ollama --model qwen2.5-coder:3b

# 3. Live tool-streaming + human-gated multimodal vision critic (F3 opens the critic gate)
go run ./cmd/svgpad --preset svgpad-vision-loop --provider openrouter --model qwen/qwen3-coder --vision-model google/gemini-2.5-flash

# 4. Side-by-side A/B model showdown (composited automatically in Experience Mode)
go run ./cmd/svgpad --preset svgpad-showdown --no-engine

# 5. Launch directly in the Nebula Studio node-graph patchbay (Ctrl+G toggles anytime)
go run ./cmd/svgpad --studio --no-engine

# 6. Headless one-shot render + SVG/PNG export
go run ./cmd/svgpad --demo --no-engine --preset svgpad-small --save-svg out.svg --save-png out.png
```

---

## Providers, API Keys & Network Access

- Prefer the provider's environment variable (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, …) to `--api-key`. Either way the key stays out of the graph: it is not in a saved patch, in Studio, or in what MCP clients see. An `api_key` that you write into a patch yourself is part of the patch.
- `--provider` and `--base-url` allow network access to the host they name, and to no other. A patch can carry a `base_url` of its own, and your key goes wherever that points, so a patch from someone else stays blocked until you allow its host with `--cap net:<host>`.

---

## Package Layout

| Package | Description |
| :--- | :--- |
| [`cmd/glyphpad`](./cmd/glyphpad) | Interactive Unicode & Braille glyph studio launcher (Experience Mode + `--studio` patchbay), `--load-glyph`, `--fx`, `--mcp-listen` / `--mcp-stdio`, and `--demo` headless `.glyph.json`/ANSI/PNG verifier. |
| [`glyphpad/app`](./glyphpad/app) | Declarative `ntlayout` Experience shell (`experience.ntlayout.json`), native 24-bit Unicode cell stage, stroke-by-stroke debugger (`b`/`f`/`g`), live cell FX switcher, coordinate cell cursor, and `Ctrl+G` Studio switching. |
| [`glyphpad/nodes`](./glyphpad/nodes) | Nebula glyph nodes: `agent/glyph-coder@1`, `transform/glyph-doc@1` (validator + zero-LLM step scrubber), `transform/glyph-fx@1` (`tuiffects` + CRT/matrix cell shaders), and `transform/glyph-raster@1` (coordinate-ruled JetBrains Mono rasterizer). |
| [`glyphpad/glyphdoc`](./glyphpad/glyphdoc) | Line-oriented glyph DSL (`color`, `bg`, `poke`, `htext`, `vtext`, `ltext`, `ctext`, `line`, `bline`, `box`, `rect`, `fill`, `circle`, `bcircle`, `disc`), incremental JSON stream parser, `JetBrains Mono` RGBA8 rasterizer, and `glyph_*` Fantasy tools. |
| [`glyphpad/presets`](./glyphpad/presets) | Embedded Nebula YAML patches: `glyphpad-small.yaml`, `glyphpad-vision-loop.yaml`, `glyphpad-tuiffects.yaml`, and `glyphpad-showdown.yaml`. |
| [`cmd/trippad`](./cmd/trippad) | Interactive WGSL shader synthesizer launcher (Experience Mode + `--studio` patchbay), `--load-trip`, `--gallery-dir`, `--mcp-listen` / `--mcp-stdio`, and `--demo` headless `.trip.json`/WGSL/PNG/Motion-Sheet verifier. |
| [`trippad/app`](./trippad/app) | Declarative `ntlayout` Experience shell (`experience.ntlayout.json`), live 16-slider panel, mouse `uni.mouse` / 3D diorama camera routing, `Live` / `Motion` / `WGSL` / `Split` views, `Ctrl+F` fullscreen, slash commands, and `Ctrl+G` Studio switching. |
| [`trippad/nodes`](./trippad/nodes) | Nebula shader nodes: `agent/trip-coder@1`, `transform/trip-doc@1` (stateful `naga`-validated WGSL + zero-recompile uniform streaming), and `transform/trip-sheet@1` (2×2 `T=0.0s..2.6s` temporal motion contact sheet + `% motion` delta). |
| [`trippad/tripdoc`](./trippad/tripdoc) | `.trip.json` preset compatibility (`{name, shader, params, values}`), `// @param` WGSL directive parser, pure-Go `gogpu/naga` line-mapped diagnostics, content-addressed `GalleryStore`, built-in starters, and `trip_*` Fantasy tools. |
| [`trippad/presets`](./trippad/presets) | Embedded Nebula YAML patches: `trippad-small.yaml`, `trippad-vision-loop.yaml`, `trippad-multipass.yaml`, and `trippad-3d-stage.yaml`. |
| [`cmd/cadpad`](./cmd/cadpad) | Interactive 3D CAD launcher (Experience Mode + `--studio` patchbay), `--cad-lib` confined Lua parametric module library, `--mcp-listen` / `--mcp-stdio`, and `--demo` headless Lua/STL/PNG/Sheet verifier. |
| [`cadpad/app`](./cadpad/app) | Declarative `ntlayout` Experience shell (`experience.ntlayout.json`), interactive 3D WebGPU stage (`3D` / `Sheet` / `Lua` / `Split`), `/lib` parametric module manager, mouse orbit/pan/zoom routing + 150ms SSAA settle, orthographic slice/part inspection, and `Ctrl+G` Studio switching. |
| [`cadpad/nodes`](./cadpad/nodes) | Nebula CAD nodes: `agent/cad-coder@1`, `transform/cad-doc@1` (emitting `scene<sdf>`), `gpu/sdf-raymarch@1` (emitting `texture<rgba8>` + `frame<rgba8>` for chaining into `gpu/shader@1`), and `transform/cad-sheet@1` (2×2 labeled `3D ISO + XY + XZ + YZ` contact-sheet rasterizer). |
| [`cadpad/caddoc`](./cadpad/caddoc) | Thread-safe Lua SDF buffer with undo/redo, `*os.Root`-confined parametric module `Library` (`std.fasteners`, `std.enclosures`, `std.gears` + user `require(...)` modules), sandboxed `gopher-lua` + full `gsdf` (`Builder`, `ms2.PolygonBuilder` sketches, `forge/threads`, `forge/textsdf`), multi-part GLSL→WGSL transpiler (`naga`-validated), WebGPU sphere-tracing & slice shaders, binary STL export, and `lua_*` / `lib_*` (`[upto]`-anchored) Fantasy tools. |
| [`cadpad/presets`](./cadpad/presets) | Embedded Nebula YAML patches: `cadpad-small.yaml`, `cadpad-vision-loop.yaml` (with 2×2 `cad-sheet` → `gate` → `vision` critic), `cadpad-showdown.yaml` (dual-model 3D A/B), and `cadpad-shader-fx.yaml` (`gpu/sdf-raymarch@1` → `gpu/shader@1` blueprint post-FX). |
| [`cmd/svgpad`](./cmd/svgpad) | Interactive `svgpad` launcher (Experience Mode + `--studio` patchbay), `--mcp-listen` live co-editing bridge, `--mcp-stdio` server, and `--demo` headless verifier. |
| [`svgpad/app`](./svgpad/app) | Declarative `ntlayout` Experience shell (`experience.ntlayout.json`), responsive Kitty/half-block SVG stage (`Image` / `SVG` / `Split`), live agent/graph activity stream, prompt bar, `?` help modal, and `Ctrl+G` Studio patchbay switching. |
| [`svgpad/nodes`](./svgpad/nodes) | Nebula runtime nodes: `source/prompt@1`, `agent/svg-coder@1`, `transform/svg-doc@1`, `transform/svg-raster@1`, `transform/gate@1` (supporting `frame`, `texture`, `scene`, `svg`, `text`, `json`), and `agent/vision@1`. |
| [`svgpad/svgdoc`](./svgpad/svgdoc) | Thread-safe SVG draft buffer with undo/redo history, live `OnMutate` streaming hooks, `<think>` / code-fence `<svg>` extraction, strict XML + `oksvg` + `ntsvg` validation with line-numbered repair snippets, pure-Go RGBA8 rasterization, and `svg_*` Fantasy tools. |
| [`svgpad/presets`](./svgpad/presets) | Embedded Nebula YAML patches: `svgpad-small.yaml`, `svgpad-vision-loop.yaml`, and `svgpad-showdown.yaml`. |
| [`internal/agent`](./internal/agent) | Connects agent nodes to the provider chosen on the command line: grants its host and hands nodes the API key without putting it in the graph. |
| [`llm`](./llm) | Multi-provider `charm.land/fantasy` client (`openaicompat`, `kronk`, `ollama`, `llamacpp`, `lmstudio`, `vllm`, `openai`, `anthropic`, `google`, `openrouter`, `mock`) with capability-scoped `*http.Client` injection (`HostServices.HTTPClient()`) and a pluggable `RegisterProvider` registry. |
| [`drivers/ds4go`](./drivers/ds4go) | Standalone Go submodule adapting local in-process DS4 / GGUF engines (including activation-steering scales) to `fantasy.Provider` + `fantasy.LanguageModel`, keeping C++/CGO weights out of default and `js/wasm` builds. |

---

## Use as a Library

The `nodes`, `presets`, `app` and `llm` packages are importable. Copy the `replace` lines of [`go.mod`](./go.mod) into yours, since Go doesn't take them from a dependency.

`drivers/ds4go` is a module of its own. To offer it as `--provider ds4go`, build a program that calls `ds4go.Register` with your engine.

---

## Development

```sh
task ci     # everything that must pass: format, lint, vulnerabilities, tests (race, js/wasm), builds, demos, fuzzing
task demo   # draws every preset once, offline
task fuzz   # fuzzes the SVG validator and the Lua string functions
```

To work on Nebula at the same time, make a Go workspace with a checkout next to this one. Tasks ignore it.

```sh
go work init . ../nebula
```

---

## License

Released under the [MIT License](./LICENSE).

These apps link Nebula, which has a license of its own: AGPL-3.0 with a linking exception, or commercial. MIT covers the code in this repository, not Nebula, so check [Nebula's terms](https://github.com/NimbleTerminal/nebula#license) before you distribute an app or offer it as a hosted service.

Copyright (c) 2026 [Neomantra Corp](https://www.neomantra.com).

----
Made with :heart: and :fire: by the team behind [Nimble Terminal](https://nimbleterminal.com).
