# nebula-apps

Interactive agentic patches and creative instruments built on **Nebula** (`nimbleterminal.dev/nebula`), **`ntnodegraph`** (`nimbleterminal.dev/ntnodegraph`), **`ntsvg`** (`nimbleterminal.dev/ntsvg`), and **[`charm.land/fantasy`](https://charm.land)**.

Rather than baking opaque multi-round agent loops into monolithic TUIs, `nebula-apps` decomposes generation, validation, rasterization, human approval gates, and multimodal critiques into live, inspectable Max/MSP-style Nebula node graphs—supporting **small local models** (`0.6B`–`8B` via Kronk, Ollama, `llama-server`, LM Studio, vLLM), **hosted frontier models** (OpenAI, Anthropic, Google Gemini, OpenRouter), deterministic **`mock` / `--no-engine`** runs, and optional in-process engines (`drivers/ds4go`).

---

## Quickstart (`svgpad`)

```sh
# 1. Instant offline procedural mode (no LLM server or API key required)
go run ./cmd/svgpad --no-engine

# 2. Small local model via Ollama (tool-free raw SVG + deterministic Go oksvg repair loop)
go run ./cmd/svgpad --preset svgpad-small --provider ollama --model qwen2.5-coder:3b

# 3. Live tool-streaming + human-gated multimodal vision critic
go run ./cmd/svgpad --preset svgpad-vision-loop --provider openrouter --model qwen/qwen3-coder --vision-model google/gemini-2.5-flash

# 4. Side-by-side A/B model showdown (press 't' in Studio to tap raster_a, 'm' for split-wipe compare)
go run ./cmd/svgpad --preset svgpad-showdown --no-engine

# 5. Live MCP co-editing alongside Claude Code / Gemini CLI / Cursor
go run ./cmd/svgpad --no-engine --mcp-listen 127.0.0.1:9777

# 6. Headless one-shot render + SVG/PNG export
go run ./cmd/svgpad --demo --no-engine --preset svgpad-small --save-svg out.svg --save-png out.png
```

---

## Package Layout

| Package | Description |
| :--- | :--- |
| [`cmd/svgpad`](./cmd/svgpad) | Interactive Nebula Studio TUI launcher, `--mcp-listen` live co-editing bridge, `--mcp-stdio` server, and `--demo` headless verifier for `svgpad`. |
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
