# Security

Report a problem privately to security@neomantra.net, with the version and the smallest example that shows it. Please don't open a public issue first.

## What is protected

- **API keys.** A key from the environment or `--api-key` is not written to a saved graph, and Studio and MCP clients don't see it. A key that you write into a graph yourself is part of the graph.
- **Network access.** A graph reaches only the hosts that you allow. `--provider` and `--base-url` allow the host they name; `--cap net:<host>` allows another. Your key goes to the address that a graph names once its host is allowed, so look at a graph from someone else first.
- **Lua scripts in `cadpad`.** They come from a model. They have no access to files, the network or other programs. They can load the built-in modules and those in the library folder (`--cad-lib`, by default `cadlib`). A script stops after 5 seconds, and a string function refuses a result over 4 MiB.

## What is not

- A model that uses tools can add and change `.lua` modules in the library folder, and nowhere else. `--cad-lib-readonly` stops that.
- A Lua script can use a lot of memory before its time is up. Run `cadpad` under a memory limit if you don't trust the prompt.
- In a js/wasm build, a busy loop inside a Lua coroutine is not stopped.
- Anyone who can connect to `--mcp-listen` can change the graph. It accepts only loopback and Unix socket addresses.
