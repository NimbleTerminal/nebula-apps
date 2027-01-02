# Changelog

Notable changes to `nebula-apps`. `drivers/ds4go` is a module of its own, and gets a tag of its own when it changes.

## v0.1.1 (2027-01-02)

### Fixed
- **`glyphpad`:** the picture of `glyphpad-tuiffects` no longer freezes on a machine that needs more than 50 ms to draw one step of the effect. A graph that you saved from it needs `kind: frame` on its edge from `play_gate.event` to `fx.trigger`.

`drivers/ds4go` has not changed and stays at v0.1.0.

## v0.1.0 (2027-01-02)

The first release. It needs Go 1.27 and builds against Nebula v0.1.1.

### Apps
- **`svgpad`** draws SVG, **`cadpad`** makes 3D models from Lua scripts, **`trippad`** makes WGSL shaders with live sliders, and **`glyphpad`** makes Unicode and Braille art.
- Each app is a Nebula graph that you can open, rewire and save in Nebula Studio with `Ctrl+G`. 15 graphs are built in.
- They work with local models (Ollama, Kronk, llama.cpp, LM Studio, vLLM), hosted ones (OpenAI, Anthropic, Google, OpenRouter), or none at all with `--no-engine`.
- `--demo` draws one result without a window and saves it. It ends when the model has finished, repairs included, and exits with status 1 and the reason if the model can't be reached or gives nothing valid.
- `--mcp-listen` and `--mcp-stdio` let another program edit the graph over MCP.

### Packages
- The graph nodes, built-in graphs, app shells and the `llm` client are importable. `drivers/ds4go` connects an in-process engine.

### Known limits
- `go install` does not work, because `go.mod` has `replace` lines. Build from a clone.
- A Lua script in `cadpad` stops after 5 seconds, but can use a lot of memory until then.
