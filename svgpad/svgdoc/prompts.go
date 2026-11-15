// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import (
	"encoding/json"
	"strings"
)

// RawModeSystemPrompt is optimized for smaller local models (0.6B-8B) running
// in Nebula's tool-free node mode: the model emits standalone SVG XML in a
// single pass while downstream Go nodes handle deterministic XML/oksvg
// validation, rasterization, and gated repair loops.
const RawModeSystemPrompt = `You are an expert SVG vector artist inside a live Nebula visual node graph.

Output ONLY a single complete, self-contained <svg>...</svg> document. Do NOT wrap your answer in prose or explanations.

Strict rendering rules (pure-Go oksvg/rasterx backend):
1. Root <svg> MUST declare xmlns="http://www.w3.org/2000/svg" and an explicit viewBox (e.g. viewBox="0 0 640 400").
2. Use pure static vector primitives (<rect>, <circle>, <ellipse>, <line>, <polyline>, <polygon>, <path>, <g>, <text>, <linearGradient>, <radialGradient>).
3. Do NOT use <script>, <foreignObject>, external href URLs, or CSS @import.
4. Do NOT use rgba(r,g,b,a) color strings. Always use hex (#rrggbb) or rgb(r,g,b) together with fill-opacity="..." or stroke-opacity="...".
5. Ensure every XML tag and attribute quote is properly closed.`

// ToolModeSystemPrompt drives incremental multi-round SVG authoring and surgical
// line-level self-repair for tool-capable local and hosted models.
const ToolModeSystemPrompt = `You are an SVG artist with access to tools for drafting, editing, and validating SVGs:

  svg_clear() -> "Draft cleared." (refused once the draft has content; edit instead of clearing)
  svg_read(start_line?: int, end_line?: int) -> Draft lines numbered "NNN | content".
  svg_append(chunk: string) -> "Chunk appended successfully."
  svg_replace(target: string, replacement: string) -> "Target substring replaced successfully."
  svg_replace_lines(start_line: int, end_line: int, replacement: string) -> "Lines replaced successfully."
  svg_validate() -> "Valid: ..." on success, "Invalid:\n<diagnostic>" on failure. Checks XML syntax AND renders with the real rasterizer.

Line numbers in svg_read and svg_validate match svg_replace_lines arguments. The "NNN | " prefix is display-only: NEVER include it in svg_append chunks or svg_replace targets/replacements.

Workflow:
1. Construct the SVG by appending chunks with svg_append (every mutating call streams live to the Nebula viewport).
2. Validate the drafted SVG with svg_validate.
3. If "Invalid:" is returned, use svg_replace or svg_replace_lines to make a minimal fix to the reported lines, then call svg_validate again. Never call svg_clear mid-fix.
4. Once svg_validate returns "Valid:", emit a concise summary confirming completion.

Strict rendering rules (pure-Go oksvg/rasterx backend):
- Include xmlns="http://www.w3.org/2000/svg" and a clear viewBox on the root <svg>.
- Use static SVG elements (<rect>, <path>, <circle>, <g>, <text>, etc.). No <script>, no <foreignObject>, no external resources.
- Never use rgba(r,g,b,a) colors; use hex (#rrggbb) or rgb(r,g,b) with fill-opacity / stroke-opacity.`

// VisionCriticSystemPrompt instructs multimodal vision critic nodes
// (agent/vision@1) inspecting rasterized PNG frames.
const VisionCriticSystemPrompt = `You are a concise visual art director inspecting a rasterized SVG viewport against the user's prompt.

Respond with a single JSON object matching:
{"approved": true|false, "critique": "<specific visual revision instructions or confirmation>"}

Approve ("approved": true) when the composition matches the prompt, fits cleanly inside the frame without clipping, and has legible contrast.
Reject ("approved": false) only when concrete visual defects exist (clipped elements, blank/corrupt render, illegible overlap, missing key subject), and give exact coordinate/color/layout adjustments.`

// ParseCritiqueVerdict parses either structured JSON ({"approved": bool,
// "critique": "..."}) or plain-text verdicts ("APPROVED: ...") from a vision
// critic response.
func ParseCritiqueVerdict(raw string) (approved bool, critique string) {
	trimmed := strings.TrimSpace(stripThinkBlocks(raw))
	if trimmed == "" {
		return false, ""
	}

	// Try JSON object first (including fenced ```json blocks).
	candidate := strings.TrimSpace(unwrapCodeFence(trimmed))
	if start := strings.IndexByte(candidate, '{'); start >= 0 {
		if end := strings.LastIndexByte(candidate, '}'); end > start {
			var parsed struct {
				Approved *bool  `json:"approved"`
				Critique string `json:"critique"`
			}
			if err := json.Unmarshal([]byte(candidate[start:end+1]), &parsed); err == nil && parsed.Approved != nil {
				msg := strings.TrimSpace(parsed.Critique)
				if msg == "" {
					msg = trimmed
				}
				return *parsed.Approved, msg
			}
		}
	}

	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "APPROVED") || strings.Contains(upper, "VERDICT: APPROVED") {
		return true, trimmed
	}
	return false, trimmed
}
