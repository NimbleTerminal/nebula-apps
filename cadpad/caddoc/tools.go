// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"nimbleterminal.dev/nebula-apps/llm"
)

// Draft manages a thread-safe in-memory Lua CAD buffer during multi-round
// tool-streaming LLM sessions, invoking OnValid whenever an edit evaluates to
// valid 3D SDF geometry.
type Draft struct {
	mu       sync.Mutex
	code     string
	modified bool
	lib      *Library
	lastDoc  *Document
	onValid  func(*Document)
}

// NewDraft creates a Lua Draft seeded with initialCode, built-in `std.*` modules,
// and an optional live callback.
func NewDraft(initialCode string, onValid func(*Document)) *Draft {
	return NewDraftWithLibrary(initialCode, DefaultReadOnlyLibrary(), onValid)
}

// NewDraftWithLibrary creates a Lua Draft bound to parametric Library lib.
func NewDraftWithLibrary(initialCode string, lib *Library, onValid func(*Document)) *Draft {
	if lib == nil {
		lib = DefaultReadOnlyLibrary()
	}
	return &Draft{
		code:    initialCode,
		lib:     lib,
		onValid: onValid,
	}
}

// Library returns the parametric Library attached to d.
func (d *Draft) Library() *Library {
	return d.lib
}

// Snapshot returns the current Lua draft string.
func (d *Draft) Snapshot() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.code
}

// Modified reports whether Write or Replace mutated the draft during this session.
func (d *Draft) Modified() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.modified
}

// LastValidDocument returns the latest successfully evaluated *Document, if any.
func (d *Draft) LastValidDocument() *Document {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastDoc
}

// Write replaces the draft content and evaluates it immediately.
func (d *Draft) Write(ctx context.Context, content string) string {
	d.mu.Lock()
	d.code = content
	d.modified = true
	d.mu.Unlock()
	return d.Evaluate(ctx)
}

// Replace substitutes a unique target match (optionally containing one `[upto]`
// anchor marker between unique head and tail anchors, matching ds4-go/workspacetool)
// with replacement and immediately evaluates the updated draft.
func (d *Draft) Replace(ctx context.Context, target, replacement string) string {
	d.mu.Lock()
	start, end, _, err := FindEditSpan(d.code, target)
	if err != nil {
		d.mu.Unlock()
		return "ERROR: " + err.Error()
	}
	d.code = d.code[:start] + replacement + d.code[end:]
	d.modified = true
	d.mu.Unlock()
	return d.Evaluate(ctx)
}

// ReadLines formats 1-indexed numbered lines [startLine, endLine].
func (d *Draft) ReadLines(startLine, endLine int) string {
	d.mu.Lock()
	cur := d.code
	d.mu.Unlock()
	if strings.TrimSpace(cur) == "" {
		return "(draft Lua script is empty — call lua_write first)"
	}
	lines := strings.Split(cur, "\n")
	if startLine <= 0 {
		startLine = 1
	}
	if endLine <= 0 || endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine > endLine {
		return fmt.Sprintf("ERROR: start_line %d > end_line %d (total %d lines)", startLine, endLine, len(lines))
	}
	var b strings.Builder
	for i := startLine; i <= endLine; i++ {
		fmt.Fprintf(&b, "%03d | %s\n", i, lines[i-1])
	}
	return strings.TrimRight(b.String(), "\n")
}

// Evaluate runs the current draft inside the sandboxed Lua SDF evaluator (with
// d.lib mounted for `require(...)`).
func (d *Draft) Evaluate(ctx context.Context) string {
	snap := d.Snapshot()
	if strings.TrimSpace(snap) == "" {
		return "ERROR: draft Lua script is empty."
	}
	doc, err := EvaluateLuaWithOptions(ctx, snap, EvalOptions{Library: d.lib})
	if err != nil {
		return "Invalid:\n" + err.Error()
	}
	d.mu.Lock()
	d.lastDoc = doc
	cb := d.onValid
	d.mu.Unlock()
	if cb != nil {
		cb(doc)
	}

	var b strings.Builder
	sz := doc.Metadata.BoundsSz
	fmt.Fprintf(&b, "Valid: registered %d part(s), assembly size %.2f × %.2f × %.2f.\n",
		doc.Metadata.PartCount, sz[0], sz[1], sz[2])
	for _, pm := range doc.Metadata.Parts {
		fmt.Fprintf(&b, "  - %s: size [%.2f, %.2f, %.2f] min [%.2f, %.2f, %.2f] max [%.2f, %.2f, %.2f]\n",
			pm.Name, pm.Size[0], pm.Size[1], pm.Size[2],
			pm.Min[0], pm.Min[1], pm.Min[2],
			pm.Max[0], pm.Max[1], pm.Max[2])
	}
	if strings.TrimSpace(doc.Console) != "" {
		fmt.Fprintf(&b, "Console:\n%s\n", strings.TrimSpace(doc.Console))
	}
	return strings.TrimSpace(b.String())
}

// BuildTools constructs the stateful lua_* and lib_* tool suite bound to Draft d.
func BuildTools(d *Draft) []llm.Tool {
	return BuildToolsWithLibrary(d, d.Library())
}

// BuildToolsWithLibrary constructs the lua_* draft tools alongside the ds4go-style
// lib_list / lib_read / lib_search (and lib_write / lib_edit when writable) tools
// for managing reusable parametric CAD modules.
func BuildToolsWithLibrary(d *Draft, lib *Library) []llm.Tool {
	if lib == nil {
		lib = DefaultReadOnlyLibrary()
	}
	tools := []llm.Tool{
		{
			Name:        "lua_clear",
			Description: "Clear an empty draft Lua script.",
			Parameters:  map[string]any{},
			Run: func(context.Context, string) (string, error) {
				if strings.TrimSpace(d.Snapshot()) != "" {
					return "ERROR: draft already has content; use lua_write or lua_replace instead.", nil
				}
				return "Draft cleared.", nil
			},
		},
		{
			Name:        "lua_read",
			Description: "Read numbered lines (\"NNN | code\") of the current draft Lua CAD script.",
			Parameters: map[string]any{
				"start_line": map[string]any{"type": "integer", "description": "1-indexed start line (optional)"},
				"end_line":   map[string]any{"type": "integer", "description": "1-indexed end line (optional)"},
			},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					StartLine int `json:"start_line"`
					EndLine   int `json:"end_line"`
				}
				if len(input) > 0 {
					_ = json.Unmarshal([]byte(input), &p)
				}
				return d.ReadLines(p.StartLine, p.EndLine), nil
			},
		},
		{
			Name:        "lua_write",
			Description: "Write (overwrite) the active scene Lua CAD script and immediately execute it in the sandboxed gsdf VM.",
			Parameters: map[string]any{
				"content": map[string]any{"type": "string", "description": "Complete Lua 5.1 scene script calling require(\"sdf\") (and optional require(\"<lib_module>\")) and sdf.register(...)"},
			},
			Required: []string{"content"},
			Run: func(ctx context.Context, input string) (string, error) {
				var p struct {
					Content string `json:"content"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "ERROR: invalid JSON arguments: " + err.Error(), nil
				}
				return d.Write(ctx, p.Content), nil
			},
		},
		{
			Name:        "lua_replace",
			Description: "Replace a unique target match in the active scene Lua script (target may include `[upto]` between unique head and tail anchors) and immediately re-evaluate.",
			Parameters: map[string]any{
				"target":      map[string]any{"type": "string", "description": "Unique text in current draft to replace (may use `[upto]` between head and tail anchors)"},
				"replacement": map[string]any{"type": "string", "description": "Replacement Lua 5.1 code"},
			},
			Required: []string{"target", "replacement"},
			Run: func(ctx context.Context, input string) (string, error) {
				var p struct {
					Target      string `json:"target"`
					Replacement string `json:"replacement"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "ERROR: invalid JSON arguments: " + err.Error(), nil
				}
				return d.Replace(ctx, p.Target, p.Replacement), nil
			},
		},
		{
			Name:        "lua_run",
			Description: "Execute the current draft Lua script in the sandboxed gsdf VM and report registered parts and bounding boxes.",
			Parameters:  map[string]any{},
			Run: func(ctx context.Context, _ string) (string, error) {
				return d.Evaluate(ctx), nil
			},
		},
		{
			Name:        "lib_list",
			Description: "List all reusable parametric Lua CAD modules (`std.*` built-ins and saved library modules) available via `require(\"<module>\")`.",
			Parameters:  map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				mods, err := lib.ListModules()
				if err != nil {
					return "ERROR: " + err.Error(), nil
				}
				var b strings.Builder
				fmt.Fprintf(&b, "%d parametric module(s) available:\n", len(mods))
				for _, m := range mods {
					kind := "saved"
					if m.Builtin {
						kind = "builtin"
					}
					fmt.Fprintf(&b, "- %s (%s, %d lines)", m.Name, kind, m.LineCount)
					if m.Description != "" {
						fmt.Fprintf(&b, " — %s", m.Description)
					}
					if len(m.Exports) > 0 {
						fmt.Fprintf(&b, "\n    exports: %s", strings.Join(m.Exports, ", "))
					}
					b.WriteByte('\n')
				}
				return strings.TrimRight(b.String(), "\n"), nil
			},
		},
		{
			Name:        "lib_read",
			Description: "Read numbered lines of a parametric Lua module (built-in `std.*` or saved module) to inspect its parameters and implementation.",
			Parameters: map[string]any{
				"module":     map[string]any{"type": "string", "description": "Module name, e.g. \"std.enclosures\" or \"brackets.nema17\""},
				"start_line": map[string]any{"type": "integer", "description": "1-indexed start line (optional, default 1)"},
				"max_lines":  map[string]any{"type": "integer", "description": "Maximum lines to return (optional, default 200)"},
			},
			Required: []string{"module"},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					Module    string `json:"module"`
					StartLine int    `json:"start_line"`
					MaxLines  int    `json:"max_lines"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "ERROR: invalid JSON arguments: " + err.Error(), nil
				}
				out, err := lib.ReadModule(p.Module, p.StartLine, p.MaxLines)
				if err != nil {
					return "ERROR: " + err.Error(), nil
				}
				return out, nil
			},
		},
		{
			Name:        "lib_search",
			Description: "Search across all parametric Lua library modules by literal string or regular expression.",
			Parameters: map[string]any{
				"query":          map[string]any{"type": "string", "description": "Literal text or regular expression to search for"},
				"mode":           map[string]any{"type": "string", "description": "\"literal\" (default) or \"regex\""},
				"case_sensitive": map[string]any{"type": "boolean", "description": "Case-sensitive search (default false)"},
			},
			Required: []string{"query"},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					Query         string `json:"query"`
					Mode          string `json:"mode"`
					CaseSensitive bool   `json:"case_sensitive"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "ERROR: invalid JSON arguments: " + err.Error(), nil
				}
				out, err := lib.SearchModules(p.Query, strings.EqualFold(p.Mode, "regex"), p.CaseSensitive, 40)
				if err != nil {
					return "ERROR: " + err.Error(), nil
				}
				return out, nil
			},
		},
	}

	if lib.AllowWrite() {
		tools = append(tools,
			llm.Tool{
				Name:        "lib_write",
				Description: "Create or overwrite a reusable parametric `.lua` library module (e.g. `\"motors.nema17\"` or `\"enclosures.clips\"`) so current and future designs can `require(...)` it. Must end with `return M`.",
				Parameters: map[string]any{
					"module":  map[string]any{"type": "string", "description": "Module name (e.g. \"fasteners.standoffs\" or \"nema17\")"},
					"content": map[string]any{"type": "string", "description": "Lua 5.1 module source starting with `-- description`, `local sdf = require(\"sdf\")`, `local M = {}`, `function M.part(opts) ... end`, and ending with `return M`"},
				},
				Required: []string{"module", "content"},
				Run: func(ctx context.Context, input string) (string, error) {
					var p struct {
						Module  string `json:"module"`
						Content string `json:"content"`
					}
					if err := json.Unmarshal([]byte(input), &p); err != nil {
						return "ERROR: invalid JSON arguments: " + err.Error(), nil
					}
					info, err := lib.WriteModule(ctx, p.Module, p.Content)
					if err != nil {
						return "ERROR: " + err.Error(), nil
					}
					return fmt.Sprintf("Saved parametric module %q (%s, %d lines, exports: %s). Use `local mod = require(%q)` in your scene script.",
						info.Name, info.Path, info.LineCount, strings.Join(info.Exports, ", "), info.Name), nil
				},
			},
			llm.Tool{
				Name:        "lib_edit",
				Description: "Apply a unique replacement to an existing parametric library module (`old` may contain `[upto]` between unique head and tail anchors) and re-validate.",
				Parameters: map[string]any{
					"module": map[string]any{"type": "string", "description": "Saved module name to edit"},
					"old":    map[string]any{"type": "string", "description": "Unique existing text to replace (may include one `[upto]` marker)"},
					"new":    map[string]any{"type": "string", "description": "Replacement Lua 5.1 text"},
				},
				Required: []string{"module", "old", "new"},
				Run: func(ctx context.Context, input string) (string, error) {
					var p struct {
						Module string `json:"module"`
						Old    string `json:"old"`
						New    string `json:"new"`
					}
					if err := json.Unmarshal([]byte(input), &p); err != nil {
						return "ERROR: invalid JSON arguments: " + err.Error(), nil
					}
					info, err := lib.EditModule(ctx, p.Module, p.Old, p.New)
					if err != nil {
						return "ERROR: " + err.Error(), nil
					}
					return fmt.Sprintf("Updated parametric module %q (%d lines, exports: %s).",
						info.Name, info.LineCount, strings.Join(info.Exports, ", ")), nil
				},
			},
		)
	}
	return tools
}
