# nebula-apps

Interactive agentic patches and creative instruments built on **Nebula** (`nimbleterminal.dev/nebula`), **`ntlayout`** (`nimbleterminal.dev/ntlayout`), **`ntnodegraph`** (`nimbleterminal.dev/ntnodegraph`), **`ntsvg`** (`nimbleterminal.dev/ntsvg`), and **[`charm.land/fantasy`](https://charm.land)**.

Rather than baking opaque multi-round agent loops into monolithic TUIs, `nebula-apps` decomposes generation, validation, rasterization, human approval gates, and multimodal critiques into live, inspectable Max/MSP-style Nebula node graphs—supporting **small local models** (`0.6B`–`8B` via Kronk, Ollama, `llama-server`, LM Studio, vLLM), **hosted frontier models** (OpenAI, Anthropic, Google Gemini, OpenRouter), deterministic **`mock` / `--no-engine`** runs, and optional in-process engines (`drivers/ds4go`).

Every app ships with a declarative **`ntlayout` Experience Mode** (like Max/MSP Presentation Mode, with responsive CSS Grid slots, Kitty graphics compositing, prompt UX, live streaming output, and `?` help) paired with **`Ctrl+G` live switching** directly into the Nebula Studio node-graph patchbay (`--studio` launches straight into the patchbay).

---

## Quickstart (`svgpad`)

```sh
# 1. Instant offline procedural mode in Experience UI (no LLM server or API key required)
go run ./cmd/svgpad --no-engine

# 2. Small local model via Ollama (tool-free raw SVG + deterministic Go oksvg repair loop)
go run ./cmd/svgpad --preset svgpad-small --provider ollama --model qwen2.5-coder:3b

# 3. Live tool-streaming + human-gated multimodal vision critic (Ctrl+K opens critic gate)
go run ./cmd/svgpad --preset svgpad-vision-loop --provider openrouter --model qwen/qwen3-coder --vision-model google/gemini-2.5-flash

# 4. Side-by-side A/B model showdown (composited automatically in Experience Mode)
go run ./cmd/svgpad --preset svgpad-showdown --no-engine

# 5. Launch directly in the Nebula Studio node-graph patchbay (Ctrl+G toggles anytime)
go run ./cmd/svgpad --studio --no-engine

# 6. Live MCP co-editing alongside Claude Code / Gemini CLI / Cursor
go run ./cmd/svgpad --no-engine --mcp-listen 127.0.0.1:9777

# 7. Headless one-shot render + SVG/PNG export
go run ./cmd/svgpad --demo --no-engine --preset svgpad-small --save-svg out.svg --save-png out.png
```

### Experience Mode Shortcuts

| Shortcut | Action |
| :--- | :--- |
| `Enter` | Submit prompt to `source/prompt@1` and trigger generation (`↑` / `↓` cycles history) |
| `F2` / `Ctrl+T` | Cycle stage view: **Image** → **SVG Source** → **Split** (`1` / `2` / `3` when prompt blurred with `Esc`) |
| `Ctrl+Z` / `Ctrl+Y` | Undo / Redo validated `<svg>` revision snapshots |
| `Ctrl+K` | Toggle human-in-the-loop multimodal Vision Critic gate (`svgpad-vision-loop`) |
| `Ctrl+E` | Export `<patch>.svg` and `<patch>.png` artifacts to disk |
| `Ctrl+S` | Save canonical Nebula YAML patch |
| `Ctrl+G` | Live toggle between **Experience Mode** and **Nebula Studio Patchbay** |
| `F1` / `?` | Toggle quick-help modal overlay |

---

## Package Layout

| Package | Description |
| :--- | :--- |
| [`cmd/svgpad`](./cmd/svgpad) | Interactive `svgpad` launcher (Experience Mode + `--studio` patchbay), `--mcp-listen` live co-editing bridge, `--mcp-stdio` server, and `--demo` headless verifier. |
| [`svgpad/app`](./svgpad/app) | Declarative `ntlayout` Experience shell (`experience.ntlayout.json`), responsive Kitty/half-block SVG stage (`Image` / `SVG` / `Split`), live agent/graph activity stream, prompt bar, `?` help modal, and `Ctrl+G` Studio patchbay switching. |
| [`svgpad/nodes`](./svgpad/nodes) | Nebula runtime nodes: `source/prompt@1`, `agent/svg-coder@1`, `transform/svg-doc@1`, `transform/svg-raster@1`, `transform/gate@1`, and `agent/vision@1`. |
| [`svgpad/svgdoc`](./svgpad/svgdoc) | Thread-safe SVG draft buffer with undo/redo history, live `OnMutate` streaming hooks, `<think>` / code-fence `<svg>` extraction, strict XML + `oksvg` + `ntsvg` validation with line-numbered repair snippets, pure-Go RGBA8 rasterization, and `svg_*` Fantasy tools. |
| [`svgpad/presets`](./svgpad/presets) | Embedded Nebula YAML patches: `svgpad-small.yaml` (tool-free small-model + bounded repair loop), `svgpad-vision-loop.yaml` (live tool streaming + human-gated vision critic), and `svgpad-showdown.yaml` (side-by-side A/B model comparison). |
| [`llm`](./llm) | Multi-provider `charm.land/fantasy` client (`openaicompat`, `kronk`, `ollama`, `llamacpp`, `lmstudio`, `vllm`, `openai`, `anthropic`, `google`, `openrouter`, `mock`) with capability-scoped `*http.Client` injection (`HostServices.HTTPClient()`) and a pluggable `RegisterProvider` registry. |
| [`drivers/ds4go`](./drivers/ds4go) | Standalone Go submodule adapting local in-process DS4 / GGUF engines (including activation-steering scales) to `fantasy.Provider` + `fantasy.LanguageModel`, keeping C++/CGO weights out of default and `js/wasm` builds. |

---

## Development

```sh
task ci     # runs go vet, -race unit tests (root + drivers/ds4go), GOOS=js GOARCH=wasm compile checks, build, and headless demos
task fuzz   # runs bounded fuzz targets in svgpad/svgdoc
```
