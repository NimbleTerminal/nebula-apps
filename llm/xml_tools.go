// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

type leakedToolCall struct {
	Name      string
	Arguments string
}

// extractLeakedToolCalls recovers tool calls emitted as raw markup in assistant
// text when an upstream inference server (e.g. Ollama with qwen3-coder omitting
// the outer <tool_call> tag) fails to lift them into structured tool_calls.
//
// Supported forms:
//  1. Qwen3 XML (<function=NAME><parameter=KEY>VALUE</parameter></function>,
//     with or without surrounding <tool_call>...</tool_call>, following
//     ds4-go/dsml/qwen.go value framing and &lt;/parameter> unescaping).
//  2. Hermes/Qwen2.5 JSON (<tool_call>{"name":"...","arguments":{...}}</tool_call>).
func extractLeakedToolCalls(raw string, tools []Tool) []leakedToolCall {
	if len(tools) == 0 || strings.TrimSpace(raw) == "" {
		return nil
	}
	toolByName := make(map[string]Tool, len(tools))
	for _, t := range tools {
		toolByName[t.Name] = t
	}

	text := stripStructuralThink(raw)
	var out []leakedToolCall

	// 1. Scan for <function=NAME>...</function> blocks (wrapped or bare).
	const (
		fnStart    = "<function="
		fnEnd      = "</function>"
		paramStart = "<parameter="
		paramEnd   = "</parameter>"
	)
	pos := 0
	for pos < len(text) {
		rel := strings.Index(text[pos:], fnStart)
		if rel < 0 {
			break
		}
		idx := pos + rel + len(fnStart)
		gt := strings.IndexAny(text[idx:], "<>")
		if gt < 0 || text[idx+gt] != '>' {
			pos = idx
			continue
		}
		name := strings.TrimSpace(text[idx : idx+gt])
		tl, known := toolByName[name]
		if !known {
			pos = idx + gt + 1
			continue
		}
		bodyPos := idx + gt + 1
		argsJSON, nextPos, ok := parseQwenFunctionBody(text, bodyPos, tl)
		if !ok {
			pos = bodyPos
			continue
		}
		out = append(out, leakedToolCall{
			Name:      name,
			Arguments: argsJSON,
		})
		pos = nextPos
	}
	if len(out) > 0 {
		return out
	}

	// 2. Scan for <tool_call>{...}</tool_call> JSON blocks.
	const (
		tcStart = "<tool_call>"
		tcEnd   = "</tool_call>"
	)
	pos = 0
	for pos < len(text) {
		rel := strings.Index(text[pos:], tcStart)
		if rel < 0 {
			break
		}
		bodyStart := pos + rel + len(tcStart)
		endRel := strings.Index(text[bodyStart:], tcEnd)
		if endRel < 0 {
			break
		}
		inner := strings.TrimSpace(text[bodyStart : bodyStart+endRel])
		pos = bodyStart + endRel + len(tcEnd)
		var payload struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal([]byte(inner), &payload) != nil {
			continue
		}
		if _, known := toolByName[payload.Name]; !known {
			continue
		}
		argsStr := strings.TrimSpace(string(payload.Arguments))
		if argsStr == "" || argsStr == "null" {
			argsStr = "{}"
		}
		out = append(out, leakedToolCall{
			Name:      payload.Name,
			Arguments: argsStr,
		})
	}
	return out
}

func parseQwenFunctionBody(text string, index int, tl Tool) (string, int, bool) {
	const (
		fnEnd      = "</function>"
		paramStart = "<parameter="
		paramEnd   = "</parameter>"
	)
	props, _ := normalizeToolParameters(tl.Parameters, tl.Required)

	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true

	for {
		index = skipASCIISpace(text, index)
		if index >= len(text) {
			return "", 0, false
		}
		if strings.HasPrefix(text[index:], fnEnd) {
			index += len(fnEnd)
			break
		}
		if !strings.HasPrefix(text[index:], paramStart) {
			return "", 0, false
		}
		index += len(paramStart)
		gt := strings.IndexAny(text[index:], "<>")
		if gt < 0 || text[index+gt] != '>' {
			return "", 0, false
		}
		key := strings.TrimSpace(text[index : index+gt])
		if key == "" {
			return "", 0, false
		}
		index += gt + 1

		endRel := strings.Index(text[index:], paramEnd)
		if endRel < 0 {
			return "", 0, false
		}
		rawVal := stripFramingNewlines(text[index : index+endRel])
		index += endRel + len(paramEnd)

		if !first {
			buf.WriteByte(',')
		}
		first = false
		keyBytes, _ := json.Marshal(key)
		buf.Write(keyBytes)
		buf.WriteByte(':')
		buf.WriteString(encodeQwenParamValue(rawVal, schemaPropType(props, key)))
	}

	buf.WriteByte('}')
	return buf.String(), index, true
}

func schemaPropType(props map[string]any, key string) string {
	raw, ok := props[key]
	if !ok {
		return ""
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	t, _ := m["type"].(string)
	return strings.ToLower(strings.TrimSpace(t))
}

func encodeQwenParamValue(v string, expectedType string) string {
	if expectedType == "string" {
		s := unescapeQwenParamEnd(v)
		b, _ := json.Marshal(s)
		return string(b)
	}
	trimmed := strings.TrimRight(strings.TrimLeft(v, " \t"), " \t\r\n")
	if isQwenTypedJSON(trimmed) {
		return trimmed
	}
	s := unescapeQwenParamEnd(v)
	b, _ := json.Marshal(s)
	return string(b)
}

func isQwenTypedJSON(v string) bool {
	if v == "" {
		return false
	}
	if (v[0] == '{' && v[len(v)-1] == '}') || (v[0] == '[' && v[len(v)-1] == ']') {
		return json.Valid([]byte(v))
	}
	if v == "true" || v == "false" || v == "null" {
		return true
	}
	if len(v) < 64 {
		if _, err := strconv.ParseFloat(v, 64); err == nil && json.Valid([]byte(v)) {
			return true
		}
	}
	return false
}

func unescapeQwenParamEnd(v string) string {
	v = strings.ReplaceAll(v, "&lt;/parameter>", "</parameter>")
	v = strings.ReplaceAll(v, "&amp;lt;/parameter>", "&lt;/parameter>")
	return v
}

func stripFramingNewlines(v string) string {
	v = strings.TrimPrefix(v, "\r\n")
	v = strings.TrimPrefix(v, "\n")
	if strings.HasSuffix(v, "\r\n") {
		return strings.TrimSuffix(v, "\r\n")
	}
	return strings.TrimSuffix(v, "\n")
}

func skipASCIISpace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func stripStructuralThink(s string) string {
	const endTag = "</think>"
	if last := strings.LastIndex(s, endTag); last >= 0 {
		return s[last+len(endTag):]
	}
	return s
}
