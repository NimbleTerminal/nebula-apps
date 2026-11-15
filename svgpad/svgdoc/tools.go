// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import (
	"context"
	"encoding/json"
	"fmt"

	"nimbleterminal.dev/nebula-apps/llm"
)

// ToolOptions configures optional capabilities on the svg_* tool suite.
type ToolOptions struct {
	// EnablePreview adds an svg_preview tool that rasterizes the current draft
	// to a PNG image tool result (for multimodal coder models).
	EnablePreview bool

	// PreviewMaxEdge bounds the pixel edge of svg_preview captures (default 512).
	PreviewMaxEdge int
}

// BuildTools constructs the stateful svg_* tool suite bound to Draft d.
func BuildTools(d *Draft, opts ToolOptions) []llm.Tool {
	tools := []llm.Tool{
		{
			Name:        "svg_clear",
			Description: "Clear the draft SVG file. Only valid while the draft is empty; once populated, clearing is refused — fix issues with svg_replace or svg_replace_lines instead.",
			Parameters:  map[string]any{},
			Run: func(context.Context, string) (string, error) {
				if err := d.Clear(); err != nil {
					return "Error: " + err.Error(), nil
				}
				return "Draft cleared.", nil
			},
		},
		{
			Name:        "svg_read",
			Description: `Read the draft SVG file with 1-indexed line numbers ("NNN | content"). Optional start_line/end_line read a sub-range. Never include the "NNN | " prefix in svg_replace or svg_append inputs.`,
			Parameters: map[string]any{
				"start_line": map[string]any{"type": "integer", "description": "First line to read (1-indexed, optional; defaults to 1)"},
				"end_line":   map[string]any{"type": "integer", "description": "Last line to read (inclusive, optional; defaults to end of file)"},
			},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					StartLine int `json:"start_line"`
					EndLine   int `json:"end_line"`
				}
				if len(input) > 0 {
					_ = json.Unmarshal([]byte(input), &p)
				}
				if d.IsEmpty() {
					return "Draft file is empty.", nil
				}
				return d.Read(p.StartLine, p.EndLine), nil
			},
		},
		{
			Name:        "svg_append",
			Description: "Append SVG markup to the end of the draft file.",
			Parameters: map[string]any{
				"chunk": map[string]any{"type": "string", "description": "SVG markup chunk to append"},
			},
			Required: []string{"chunk"},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					Chunk string `json:"chunk"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				d.Append(p.Chunk)
				return "Chunk appended successfully.", nil
			},
		},
		{
			Name:        "svg_replace",
			Description: "Replace the first occurrence of target substring in the draft SVG file with replacement.",
			Parameters: map[string]any{
				"target":      map[string]any{"type": "string", "description": "Exact substring to replace"},
				"replacement": map[string]any{"type": "string", "description": "Replacement SVG markup"},
			},
			Required: []string{"target", "replacement"},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					Target      string `json:"target"`
					Replacement string `json:"replacement"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				if err := d.Replace(p.Target, p.Replacement); err != nil {
					return "Error: " + err.Error() + ".", nil
				}
				return "Target substring replaced successfully.", nil
			},
		},
		{
			Name:        "svg_replace_lines",
			Description: "Replace 1-indexed inclusive line range [start_line, end_line] in the draft SVG file.",
			Parameters: map[string]any{
				"start_line":  map[string]any{"type": "integer", "description": "1-indexed starting line number (inclusive)"},
				"end_line":    map[string]any{"type": "integer", "description": "1-indexed ending line number (inclusive)"},
				"replacement": map[string]any{"type": "string", "description": "Replacement line(s)"},
			},
			Required: []string{"start_line", "end_line", "replacement"},
			Run: func(_ context.Context, input string) (string, error) {
				var p struct {
					StartLine   int    `json:"start_line"`
					EndLine     int    `json:"end_line"`
					Replacement string `json:"replacement"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				if err := d.ReplaceLines(p.StartLine, p.EndLine, p.Replacement); err != nil {
					return "Error: " + err.Error() + ".", nil
				}
				return "Lines replaced successfully.", nil
			},
		},
		{
			Name:        "svg_validate",
			Description: "Validate the draft SVG file for XML well-formedness, supported attributes, and oksvg/ntsvg rasterization.",
			Parameters:  map[string]any{},
			Run: func(context.Context, string) (string, error) {
				if d.IsEmpty() {
					return "Error: Draft file is empty. Call svg_append first.", nil
				}
				return ValidateDetailed(d.Snapshot()), nil
			},
		},
	}

	if opts.EnablePreview {
		edge := opts.PreviewMaxEdge
		if edge <= 0 {
			edge = 512
		}
		tools = append(tools, llm.Tool{
			Name:        "svg_preview",
			Description: "Rasterize the current draft SVG to a PNG preview image for visual self-inspection.",
			Parameters:  map[string]any{},
			RunResult: func(context.Context, string) (llm.ToolResult, error) {
				snap := d.Snapshot()
				res := Validate([]byte(snap))
				if !res.Valid {
					return llm.ToolResult{
						Text: "Invalid:\n" + fmt.Sprint(ValidateDetailed(snap)),
					}, nil
				}
				rgba, meta, err := RasterizeRGBA([]byte(snap), edge, edge)
				if err != nil {
					return llm.ToolResult{}, err
				}
				pngBytes, err := EncodePNG(rgba)
				if err != nil {
					return llm.ToolResult{}, err
				}
				return llm.ToolResult{
					Text:      fmt.Sprintf("Rendered %dx%d PNG preview (viewBox %g×%g).", rgba.Bounds().Dx(), rgba.Bounds().Dy(), meta.ViewBox[2], meta.ViewBox[3]),
					Data:      pngBytes,
					MediaType: "image/png",
				}, nil
			},
		})
	}

	return tools
}
