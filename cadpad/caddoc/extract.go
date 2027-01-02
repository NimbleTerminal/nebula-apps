// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package caddoc

import (
	"fmt"
	"strings"
)

// ExtractLua extracts a Lua CAD script from raw LLM text (unwrapping <think>
// and leaked <tool_call>/<function=...> blocks, selecting the best ```lua ... ```
// markdown fence when multiple fences appear, and stripping leading non-Lua prose).
func ExtractLua(raw string) (string, error) {
	cleaned := stripTagBlocks(raw, "<think>", "</think>")
	cleaned = stripTagBlocks(cleaned, "<tool_call>", "</tool_call>")
	cleaned = stripTagBlocks(cleaned, "<function=", "</function>")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return "", fmt.Errorf("empty response (expected Lua CAD script)")
	}

	if fenced, ok := extractMarkdownFence(cleaned); ok {
		return fenced, nil
	}

	// If the model emitted unfenced prose before `local sdf = require("sdf")`, trim leading prose.
	if idx := strings.Index(cleaned, `local sdf`); idx > 0 {
		prefix := strings.TrimSpace(cleaned[:idx])
		if !strings.HasPrefix(prefix, "--") && !strings.Contains(prefix, "=") && !strings.Contains(prefix, "function ") {
			return strings.TrimSpace(cleaned[idx:]), nil
		}
	}
	return cleaned, nil
}

// LooksLikeLuaCAD reports whether s contains recognizable Lua SDF scene constructs
// (as opposed to conversational prose after a library-only tool turn).
func LooksLikeLuaCAD(s string) bool {
	return strings.Contains(s, "sdf.") ||
		strings.Contains(s, `require("sdf")`) ||
		strings.Contains(s, `require('sdf')`)
}

func stripThinkTags(s string) string {
	return stripTagBlocks(s, "<think>", "</think>")
}

func stripTagBlocks(s, openTag, closeTag string) string {
	for {
		open := strings.Index(s, openTag)
		if open < 0 {
			break
		}
		closeIdx := strings.Index(s[open:], closeTag)
		if closeIdx < 0 {
			s = s[:open]
			break
		}
		s = s[:open] + s[open+closeIdx+len(closeTag):]
	}
	return s
}

func extractMarkdownFence(s string) (string, bool) {
	var blocks []string
	cur := s
	for {
		idx := strings.Index(cur, "```")
		if idx < 0 {
			break
		}
		rest := cur[idx+3:]
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			break
		}
		body := rest[nl+1:]
		end := strings.Index(body, "```")
		if end < 0 {
			if trimmed := strings.TrimSpace(body); trimmed != "" {
				blocks = append(blocks, trimmed)
			}
			break
		}
		if trimmed := strings.TrimSpace(body[:end]); trimmed != "" {
			blocks = append(blocks, trimmed)
		}
		cur = body[end+3:]
	}
	if len(blocks) == 0 {
		return "", false
	}
	best := blocks[0]
	for _, b := range blocks {
		if strings.Contains(b, "sdf.register") {
			best = b
		}
	}
	return best, true
}
