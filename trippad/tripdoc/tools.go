// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package tripdoc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"nimbleterminal.dev/nebula-apps/llm"
)

func paramArrayPropSchema() map[string]any {
	return map[string]any{
		"type":     "array",
		"maxItems": MaxParams,
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":    map[string]any{"type": "string"},
				"min":     map[string]any{"type": "number"},
				"max":     map[string]any{"type": "number"},
				"step":    map[string]any{"type": "number"},
				"default": map[string]any{"type": "number"},
			},
			"required": []string{"name", "min", "max", "step", "default"},
		},
	}
}

// BuildTools constructs the Fantasy tool suite bound to draft for live
// interactive WGSL shader authoring, naga validation, and slider tuning.
func BuildTools(draft *Draft) []llm.Tool {
	return []llm.Tool{
		{
			Name:        "trip_describe",
			Description: "Inspect the currently active WGSL shader name, shade_body, slider parameter definitions, and values.",
			Parameters:  map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				doc := draft.Current()
				raw, err := json.MarshalIndent(doc.Preset, "", "  ")
				if err != nil {
					return "", err
				}
				return string(raw), nil
			},
		},
		{
			Name:        "trip_validate_shader",
			Description: "Dry-run gogpu/naga WGSL compilation and unused-parameter analysis without mutating the live shader.",
			Parameters: map[string]any{
				"name":       map[string]any{"type": "string", "description": "Optional shader name"},
				"shade_body": map[string]any{"type": "string", "description": "WGSL body returning vec3<f32> RGB in [0,1]"},
				"params":     paramArrayPropSchema(),
			},
			Required: []string{"shade_body"},
			Run: func(_ context.Context, input string) (string, error) {
				var args struct {
					Name      string  `json:"name"`
					ShadeBody string  `json:"shade_body"`
					Params    []Param `json:"params"`
				}
				if err := json.Unmarshal([]byte(input), &args); err != nil {
					return "", fmt.Errorf("invalid arguments: %w", err)
				}
				cur := draft.Current().Preset
				name := strings.TrimSpace(args.Name)
				if name == "" {
					name = cur.Name
				}
				params := args.Params
				if params == nil {
					params = cur.Params
				}
				doc, err := CompilePreset(Preset{
					Name:   name,
					Shader: args.ShadeBody,
					Params: params,
				})
				if err != nil {
					return fmt.Sprintf("Invalid WGSL:\n%v", err), nil
				}
				resp := struct {
					CompileOK    bool     `json:"compile_ok"`
					Name         string   `json:"name"`
					Lines        int      `json:"lines"`
					UnusedParams []string `json:"unused_params,omitempty"`
				}{
					CompileOK:    true,
					Name:         doc.Preset.Name,
					Lines:        doc.Metadata.LineCount,
					UnusedParams: doc.UnusedParams,
				}
				out, _ := json.Marshal(resp)
				return "Valid: " + string(out), nil
			},
		},
		{
			Name:        "trip_set_shader",
			Description: "Compile and hot-swap the live animated WGSL shade_body and slider controls.",
			Parameters: map[string]any{
				"name":       map[string]any{"type": "string", "description": "Descriptive shader name"},
				"shade_body": map[string]any{"type": "string", "description": "WGSL body returning vec3<f32> RGB in [0,1]"},
				"params":     paramArrayPropSchema(),
				"values": map[string]any{
					"type":                 "object",
					"additionalProperties": map[string]any{"type": "number"},
				},
			},
			Required: []string{"shade_body"},
			Run: func(_ context.Context, input string) (string, error) {
				var args struct {
					Name      string             `json:"name"`
					ShadeBody string             `json:"shade_body"`
					Params    []Param            `json:"params"`
					Values    map[string]float32 `json:"values"`
				}
				if err := json.Unmarshal([]byte(input), &args); err != nil {
					return "", fmt.Errorf("invalid arguments: %w", err)
				}
				cur := draft.Current().Preset
				name := strings.TrimSpace(args.Name)
				if name == "" {
					name = cur.Name
				}
				params := args.Params
				if params == nil {
					params = cur.Params
				}
				doc, changed, err := draft.ApplyPreset(Preset{
					Name:   name,
					Shader: args.ShadeBody,
					Params: params,
					Values: args.Values,
				})
				if err != nil {
					return fmt.Sprintf("Invalid WGSL (live shader unchanged):\n%v", err), nil
				}
				resp := struct {
					Status       string             `json:"status"`
					Changed      bool               `json:"changed"`
					Name         string             `json:"name"`
					Hash         string             `json:"hash"`
					Values       map[string]float32 `json:"values"`
					UnusedParams []string           `json:"unused_params,omitempty"`
				}{
					Status:       "installed",
					Changed:      changed,
					Name:         doc.Preset.Name,
					Hash:         doc.Hash,
					Values:       doc.NamedValues,
					UnusedParams: doc.UnusedParams,
				}
				out, _ := json.Marshal(resp)
				return "Valid: " + string(out), nil
			},
		},
		{
			Name:        "trip_list_params",
			Description: "List the active shader's slider definitions and current values.",
			Parameters:  map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				doc := draft.Current()
				out, _ := json.Marshal(struct {
					Params []Param            `json:"params"`
					Values map[string]float32 `json:"values"`
				}{
					Params: doc.Preset.Params,
					Values: doc.NamedValues,
				})
				return string(out), nil
			},
		},
		{
			Name:        "trip_set_param",
			Description: "Update a single named slider parameter on the live shader.",
			Parameters: map[string]any{
				"name":  map[string]any{"type": "string"},
				"value": map[string]any{"type": "number"},
			},
			Required: []string{"name", "value"},
			Run: func(_ context.Context, input string) (string, error) {
				var args struct {
					Name  string   `json:"name"`
					Value *float32 `json:"value"`
				}
				if err := json.Unmarshal([]byte(input), &args); err != nil {
					return "", err
				}
				if args.Value == nil {
					return "", fmt.Errorf("value is required")
				}
				_, clamped, err := draft.SetParam(args.Name, *args.Value)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s = %g", args.Name, clamped), nil
			},
		},
		{
			Name:        "trip_randomize",
			Description: "Randomize all active slider values along their defined [min, max] step grids.",
			Parameters:  map[string]any{},
			Run: func(_ context.Context, _ string) (string, error) {
				doc := draft.Randomize()
				out, _ := json.Marshal(doc.NamedValues)
				return string(out), nil
			},
		},
	}
}
