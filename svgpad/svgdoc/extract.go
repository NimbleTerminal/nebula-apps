// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import "strings"

const svgXMLNS = `http://www.w3.org/2000/svg`

// ExtractSVG locates and extracts a standalone <svg ...>...</svg> document from
// raw LLM output, stripping <think>...</think> blocks and Markdown code fences.
// Small quantized models (0.6B-8B) frequently wrap SVG output in commentary or
// omit xmlns="http://www.w3.org/2000/svg"; when normalizeNS is true, missing
// root xmlns attributes are injected automatically.
func ExtractSVG(raw string, normalizeNS bool) (string, bool) {
	cleaned := stripThinkBlocks(raw)
	cleaned = unwrapCodeFence(cleaned)

	start := findSVGStart(cleaned)
	if start < 0 {
		return "", false
	}
	// Preserve an optional leading <?xml ...?> prolog immediately preceding <svg>.
	docStart := start
	if xmlIdx := strings.LastIndex(asciiLower(cleaned[:start]), "<?xml"); xmlIdx >= 0 {
		if trimmed := strings.TrimSpace(cleaned[xmlIdx:start]); trimmed != "" && strings.HasPrefix(asciiLower(trimmed), "<?xml") {
			if piEnd := strings.Index(cleaned[xmlIdx:start], "?>"); piEnd >= 0 && strings.TrimSpace(cleaned[xmlIdx+piEnd+2:start]) == "" {
				docStart = xmlIdx
			}
		}
	}
	sub := cleaned[docStart:]

	// Prefer the last closing </svg> so nested <svg> viewports remain intact.
	lowerSub := asciiLower(sub)
	if endIdx := strings.LastIndex(lowerSub, "</svg>"); endIdx >= 0 {
		candidate := strings.TrimSpace(sub[:endIdx+len("</svg>")])
		if normalizeNS {
			candidate = EnsureSVGNamespace(candidate)
		}
		return candidate, true
	}

	// Support self-closing <svg .../> roots.
	svgSub := cleaned[start:]
	if closeTag := findOpeningTagEnd(svgSub); closeTag > 0 && strings.HasSuffix(strings.TrimSpace(svgSub[:closeTag+1]), "/>") {
		candidate := strings.TrimSpace(cleaned[docStart : start+closeTag+1])
		if normalizeNS {
			candidate = EnsureSVGNamespace(candidate)
		}
		return candidate, true
	}

	return "", false
}

// EnsureSVGNamespace injects xmlns="http://www.w3.org/2000/svg" into the root
// <svg> opening tag when absent, leaving documents that already declare it
// untouched.
func EnsureSVGNamespace(svgStr string) string {
	trimmed := strings.TrimSpace(svgStr)
	svgStart := findSVGStart(trimmed)
	if svgStart < 0 {
		return svgStr
	}
	svgPart := trimmed[svgStart:]
	tagEnd := findOpeningTagEnd(svgPart)
	if tagEnd < 0 {
		return svgStr
	}
	openTag := svgPart[:tagEnd+1]
	if strings.Contains(openTag, `xmlns="`) || strings.Contains(openTag, `xmlns='`) {
		return trimmed
	}

	insertPos := len("<svg")
	return trimmed[:svgStart] + openTag[:insertPos] + ` xmlns="` + svgXMLNS + `"` + openTag[insertPos:] + svgPart[tagEnd+1:]
}

func stripThinkBlocks(s string) string {
	for {
		lower := asciiLower(s)
		start := strings.Index(lower, "<think>")
		if start < 0 {
			return s
		}
		end := strings.Index(lower[start:], "</think>")
		if end < 0 {
			// Unclosed <think>: keep anything before <think>, or if <svg>
			// appears inside, keep from <svg> onward.
			if svgIdx := findSVGStart(s[start:]); svgIdx >= 0 {
				return s[:start] + s[start+svgIdx:]
			}
			return s[:start]
		}
		s = s[:start] + s[start+end+len("</think>"):]
	}
}

func unwrapCodeFence(s string) string {
	idx := strings.Index(s, "```")
	if idx < 0 {
		return s
	}
	// If <svg> already appears outside or across fences, scanning for <svg>
	// directly works once fence markers are stripped around it; check fenced
	// blocks first in case there are multiple blocks.
	rest := s[idx+3:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		body := rest[nl+1:]
		if endFence := strings.Index(body, "```"); endFence >= 0 {
			if findSVGStart(body[:endFence]) >= 0 {
				return body[:endFence]
			}
		}
	}
	return s
}

func findSVGStart(s string) int {
	lower := asciiLower(s)
	offset := 0
	for {
		idx := strings.Index(lower[offset:], "<svg")
		if idx < 0 {
			return -1
		}
		pos := offset + idx
		after := pos + len("<svg")
		if after < len(s) {
			ch := s[after]
			if ch == '>' || ch == '/' || ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
				return pos
			}
		}
		offset = pos + 4
	}
}

func hasSVGTagPrefix(s string) bool {
	return findSVGStart(s) == 0
}

// asciiLower lowercases ASCII A-Z bytes while preserving exact byte offsets
// across multi-byte and invalid UTF-8 sequences.
func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func findOpeningTagEnd(s string) int {
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '>' {
			return i
		}
	}
	return -1
}
