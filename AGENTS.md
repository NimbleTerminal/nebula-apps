# Working on nebula-apps

Four apps built on [Nebula](https://github.com/NimbleTerminal/nebula): `svgpad`, `cadpad`, `trippad` and `glyphpad`. They share one shape: `cmd/<app>` is the program, `<app>/app` the terminal interface, `<app>/nodes` the graph nodes, `<app>/presets` the built-in graphs, and `<app>/<kind>doc` the document the model writes. `source/prompt`, `transform/gate` and `agent/vision` live in `svgpad/nodes`, and all four use them.

## Rules

- **The work is in the graph.** An app shows and steers a graph. It must not hide an agent loop that Studio can't show.
- **What a model writes is untrusted.** So is a graph from someone else. Validate it, bound its size and time, and keep its control characters out of the terminal.
- **API keys stay out of graphs.** `internal/agent` hands the key to the node. Never put it in a parameter, a log or a saved file.
- **Grant only the host that the user named.** Never grant a `base_url` that came with a graph.
- **Agent nodes report their turns** with `agent.FollowTurns`. `--demo` relies on it to know when a model has finished or failed.
- **No cgo, and js/wasm must build.** An engine that needs cgo is a module of its own, like `drivers/ds4go`.
- **`--no-engine` needs no network**, and its built-in model always gives the same answer. CI runs every preset that way.

## Dependencies

- Keep the `replace` lines on the forks that the pinned Nebula uses, in both `go.mod` files.
- Depend on released versions of the NimbleTerminal modules. Use a Go workspace to try a local Nebula; don't commit a `replace` to a path, other than `drivers/ds4go`'s to this repository.
- Run `task notices` when the modules that the apps link change.

## Checks

Run `task ci` before you say that a change is done. `cmd/cadpad`'s export test takes about half a minute under the race detector.

## Releases

- Give `CHANGELOG.md` a section for the version, `## vX.Y.Z (YYYY-MM-DD)`, and run `task ci`.
- Tag the commit `vX.Y.Z`. If `drivers/ds4go` has changed, set that version for `nebula-apps` in its `go.mod` first, and tag the same commit `drivers/ds4go/vX.Y.Z` too. The tags are the whole release, and a pushed tag never moves.
- Don't commit, push, tag or release unless asked.
