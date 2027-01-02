// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package glyphdoc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"nimbleterminal.dev/nebula-apps/llm"
)

// BuildTools binds interactive glyph authoring tools onto draft so tool-calling
// models stream strokes live onto the canvas with immediate validation feedback.
func BuildTools(draft *Draft) []llm.Tool {
	return []llm.Tool{
		{
			Name:        "glyph_canvas_info",
			Description: "Return current canvas dimensions, active cell count, command count, and description.",
			Parameters:  map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				doc := draft.Current()
				raw, err := json.Marshal(doc.Metadata)
				if err != nil {
					return "", err
				}
				return string(raw), nil
			},
		},
		{
			Name:        "glyph_clear",
			Description: "Clear the canvas and install new initial drawing commands.",
			Parameters: map[string]any{
				"commands": map[string]any{
					"type":        "string",
					"description": "Newline-separated glyph drawing commands (e.g. `color cyan\\nbox 1 0 62 24`).",
				},
				"name": map[string]any{
					"type":        "string",
					"description": "Optional short artwork slug.",
				},
			},
			Required: []string{"commands"},
			Run: func(_ context.Context, input string) (string, error) {
				var args struct {
					Commands string `json:"commands"`
					Name     string `json:"name"`
				}
				if err := json.Unmarshal([]byte(input), &args); err != nil {
					return fmt.Sprintf("invalid JSON arguments: %v", err), nil
				}
				cur := draft.Current()
				doc, err := draft.ApplyPreset(Preset{
					Name:        args.Name,
					Width:       cur.Width,
					Height:      cur.Height,
					Canvas:      args.Commands,
					Description: cur.Preset.Description,
				})
				if err != nil {
					return "validation error: " + err.Error(), nil
				}
				return fmt.Sprintf("ok: %d commands, %d active cells on %dx%d canvas",
					doc.Metadata.CommandCount, doc.Metadata.ActiveCells, doc.Width, doc.Height), nil
			},
		},
		{
			Name:        "glyph_draw",
			Description: "Append or replace newline-separated glyph drawing commands (`color`, `bg`, `poke`, `htext`, `vtext`, `ltext`, `ctext`, `line`, `bline`, `box`, `rect`, `fill`, `circle`, `bcircle`, `disc`).",
			Parameters: map[string]any{
				"commands": map[string]any{
					"type":        "string",
					"description": "Newline-separated glyph drawing commands.",
				},
				"replace": map[string]any{
					"type":        "boolean",
					"description": "If true, replace the entire canvas script instead of appending.",
				},
			},
			Required: []string{"commands"},
			Run: func(_ context.Context, input string) (string, error) {
				var args struct {
					Commands string `json:"commands"`
					Replace  bool   `json:"replace"`
				}
				if err := json.Unmarshal([]byte(input), &args); err != nil {
					return fmt.Sprintf("invalid JSON arguments: %v", err), nil
				}
				var (
					doc *Document
					err error
				)
				if args.Replace {
					cur := draft.Current()
					next := cur.Preset
					next.Canvas = args.Commands
					doc, err = draft.ApplyPreset(next)
				} else {
					doc, err = draft.AppendCommands(args.Commands)
				}
				if err != nil {
					return "validation error: " + err.Error(), nil
				}
				return fmt.Sprintf("ok: %d commands, %d active cells (%d out-of-bounds skipped)",
					doc.Metadata.CommandCount, doc.Metadata.ActiveCells, doc.Metadata.OutOfBounds), nil
			},
		},
		{
			Name:        "glyph_inspect",
			Description: "Return the plain-text character grid so you can verify spatial alignment.",
			Parameters:  map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				doc := draft.Current()
				return doc.Grid.RenderPlain(), nil
			},
		},
		{
			Name:        "glyph_set_description",
			Description: "Set the short artist description/caption for the finished glyph artwork.",
			Parameters: map[string]any{
				"description": map[string]any{
					"type":        "string",
					"description": "1-2 sentence description of the glyph piece.",
				},
			},
			Required: []string{"description"},
			Run: func(_ context.Context, input string) (string, error) {
				var args struct {
					Description string `json:"description"`
				}
				if err := json.Unmarshal([]byte(input), &args); err != nil {
					return fmt.Sprintf("invalid JSON arguments: %v", err), nil
				}
				doc := draft.SetDescription(strings.TrimSpace(args.Description))
				return fmt.Sprintf("ok: description set (%d active cells)", doc.Metadata.ActiveCells), nil
			},
		},
	}
}
