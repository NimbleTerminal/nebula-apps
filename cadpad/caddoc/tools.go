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
	mu      sync.Mutex
	code    string
	lastDoc *Document
	onValid func(*Document)
}

// NewDraft creates a Lua Draft seeded with initialCode and an optional live callback.
func NewDraft(initialCode string, onValid func(*Document)) *Draft {
	return &Draft{
		code:    initialCode,
		onValid: onValid,
	}
}

// Snapshot returns the current Lua draft string.
func (d *Draft) Snapshot() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.code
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
	d.mu.Unlock()
	return d.Evaluate(ctx)
}

// Replace substitutes the first occurrence of target with replacement and evaluates.
func (d *Draft) Replace(ctx context.Context, target, replacement string) string {
	d.mu.Lock()
	if !strings.Contains(d.code, target) {
		d.mu.Unlock()
		return "Error: target substring not found in draft Lua script."
	}
	d.code = strings.Replace(d.code, target, replacement, 1)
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
		return fmt.Sprintf("Error: start_line %d > end_line %d (total %d lines)", startLine, endLine, len(lines))
	}
	var b strings.Builder
	for i := startLine; i <= endLine; i++ {
		fmt.Fprintf(&b, "%03d | %s\n", i, lines[i-1])
	}
	return strings.TrimRight(b.String(), "\n")
}

// Evaluate runs the current draft inside the sandboxed Lua SDF evaluator.
func (d *Draft) Evaluate(ctx context.Context) string {
	snap := d.Snapshot()
	if strings.TrimSpace(snap) == "" {
		return "Error: draft Lua script is empty."
	}
	doc, err := EvaluateLua(ctx, snap)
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

// BuildTools constructs the stateful lua_* tool suite bound to Draft d.
func BuildTools(d *Draft) []llm.Tool {
	return []llm.Tool{
		{
			Name:        "lua_clear",
			Description: "Clear an empty draft Lua script.",
			Parameters:  map[string]any{},
			Run: func(context.Context, string) (string, error) {
				if strings.TrimSpace(d.Snapshot()) != "" {
					return "Error: draft already has content; use lua_write or lua_replace instead.", nil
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
			Description: "Write (overwrite) the draft Lua CAD script and immediately execute it in the sandboxed simplesdf VM.",
			Parameters: map[string]any{
				"content": map[string]any{"type": "string", "description": "Complete Lua script calling require(\"sdf\") and sdf.register(...)"},
			},
			Required: []string{"content"},
			Run: func(ctx context.Context, input string) (string, error) {
				var p struct {
					Content string `json:"content"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				return d.Write(ctx, p.Content), nil
			},
		},
		{
			Name:        "lua_replace",
			Description: "Replace the first occurrence of target substring with replacement in the draft Lua script and immediately re-evaluate.",
			Parameters: map[string]any{
				"target":      map[string]any{"type": "string", "description": "Exact substring in current draft to replace"},
				"replacement": map[string]any{"type": "string", "description": "Replacement Lua code"},
			},
			Required: []string{"target", "replacement"},
			Run: func(ctx context.Context, input string) (string, error) {
				var p struct {
					Target      string `json:"target"`
					Replacement string `json:"replacement"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				return d.Replace(ctx, p.Target, p.Replacement), nil
			},
		},
		{
			Name:        "lua_run",
			Description: "Execute the current draft Lua script in the sandboxed simplesdf VM and report registered parts and bounding boxes.",
			Parameters:  map[string]any{},
			Run: func(ctx context.Context, _ string) (string, error) {
				return d.Evaluate(ctx), nil
			},
		},
	}
}
