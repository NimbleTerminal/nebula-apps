package caddoc

import (
	"fmt"
	"strings"
)

// ExtractLua extracts a Lua CAD script from raw LLM text (unwrapping <think>
// blocks and ```lua ... ``` markdown fences when present).
func ExtractLua(raw string) (string, error) {
	cleaned := stripThinkTags(raw)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return "", fmt.Errorf("empty response (expected Lua CAD script)")
	}

	if fenced, ok := extractMarkdownFence(cleaned); ok {
		return fenced, nil
	}
	return cleaned, nil
}

func stripThinkTags(s string) string {
	for {
		open := strings.Index(s, "<think>")
		if open < 0 {
			break
		}
		closeIdx := strings.Index(s[open:], "</think>")
		if closeIdx < 0 {
			s = s[:open]
			break
		}
		s = s[:open] + s[open+closeIdx+len("</think>"):]
	}
	return s
}

func extractMarkdownFence(s string) (string, bool) {
	idx := strings.Index(s, "```")
	if idx < 0 {
		return "", false
	}
	rest := s[idx+3:]
	nl := strings.IndexByte(rest, '\n')
	if nl < 0 {
		return "", false
	}
	body := rest[nl+1:]
	end := strings.Index(body, "```")
	if end < 0 {
		return strings.TrimSpace(body), strings.TrimSpace(body) != ""
	}
	code := strings.TrimSpace(body[:end])
	return code, code != ""
}
