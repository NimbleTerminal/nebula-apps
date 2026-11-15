// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/NimbleMarkets/oksvg"
	"nimbleterminal.dev/ntsvg"
)

const (
	// MaxSVGBytes caps untrusted or LLM-generated SVG documents at 8 MiB.
	MaxSVGBytes = 8 << 20

	// validationRenderEdge is the small target bitmap edge used to verify end-to-end
	// rasterization during validation.
	validationRenderEdge = 64

	snippetContextLines = 2
)

// ValidationResult captures structured XML, strict oksvg attribute/path, and
// ntsvg rasterization outcomes for an SVG document.
type ValidationResult struct {
	Valid    bool           `json:"valid"`
	Status   string         `json:"status"`
	Issues   []string       `json:"issues,omitempty"`
	Line     int            `json:"line,omitempty"`
	ByteLen  int            `json:"byte_len"`
	Metadata ntsvg.Metadata `json:"metadata,omitempty"`
}

// Validate checks XML well-formedness, safety constraints (no <script> or DTD
// entities), strict oksvg parsing (catching invalid colors/paths that lenient
// viewers ignore), and real ntsvg rasterization, returning sanitized metadata.
func Validate(data []byte) ValidationResult {
	res := ValidationResult{ByteLen: len(data)}
	if len(data) == 0 {
		res.Status = "empty SVG document"
		res.Issues = []string{"Empty SVG document."}
		return res
	}
	if len(data) > MaxSVGBytes {
		res.Status = fmt.Sprintf("SVG exceeds %d byte limit", MaxSVGBytes)
		res.Issues = []string{fmt.Sprintf("SVG size (%d bytes) exceeds maximum %d bytes.", len(data), MaxSVGBytes)}
		return res
	}

	svgStr := strings.TrimSpace(string(data))
	if svgStr == "" {
		res.Status = "empty SVG document"
		res.Issues = []string{"Empty SVG document."}
		return res
	}

	if !hasSVGRootDocument(svgStr) {
		res.Issues = append(res.Issues, "Missing <svg> root element. The document must have <svg> as its root element.")
	}
	if !strings.Contains(svgStr, `xmlns="http://www.w3.org/2000/svg"`) && !strings.Contains(svgStr, `xmlns='http://www.w3.org/2000/svg'`) {
		res.Issues = append(res.Issues, `Missing xmlns="http://www.w3.org/2000/svg" attribute on the root <svg> element.`)
	}

	dec := xml.NewDecoder(strings.NewReader(svgStr))
	dec.Strict = true
	var depth int
	var rootSeen bool

	for {
		tok, err := dec.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			line := ErrorLine(err.Error())
			if line == 0 {
				line = lineOfOffset(svgStr, int(dec.InputOffset()))
			}
			if res.Line == 0 {
				res.Line = line
			}
			res.Issues = append(res.Issues, fmt.Sprintf(
				"XML parse error at line %d: %v\n%s",
				line, err, NumberedSnippet(svgStr, line),
			))
			break
		}
		switch t := tok.(type) {
		case xml.Directive:
			dirUpper := strings.ToUpper(string(t))
			if strings.Contains(dirUpper, "DOCTYPE") || strings.Contains(dirUpper, "ENTITY") {
				line := lineOfOffset(svgStr, int(dec.InputOffset()))
				if res.Line == 0 {
					res.Line = line
				}
				res.Issues = append(res.Issues, fmt.Sprintf("Forbidden XML directive (DOCTYPE/ENTITY) at line %d.", line))
			}
		case xml.StartElement:
			if depth == 0 {
				if rootSeen {
					line := lineOfOffset(svgStr, int(dec.InputOffset()))
					if res.Line == 0 {
						res.Line = line
					}
					res.Issues = append(res.Issues, fmt.Sprintf("Multiple root elements at line %d.", line))
				}
				if !strings.EqualFold(t.Name.Local, "svg") {
					line := lineOfOffset(svgStr, int(dec.InputOffset()))
					if res.Line == 0 {
						res.Line = line
					}
					res.Issues = append(res.Issues, fmt.Sprintf("Root element must be <svg>, got <%s> at line %d.", t.Name.Local, line))
				}
				rootSeen = true
			}
			if strings.EqualFold(t.Name.Local, "script") || strings.EqualFold(t.Name.Local, "foreignObject") {
				line := lineOfOffset(svgStr, int(dec.InputOffset()))
				if res.Line == 0 {
					res.Line = line
				}
				res.Issues = append(res.Issues, fmt.Sprintf("Unsupported/forbidden <%s> element at line %d; use pure static SVG shapes.", t.Name.Local, line))
			}
			for _, attr := range t.Attr {
				if strings.Contains(strings.ToLower(attr.Value), "rgba(") {
					line := locateLiteralLine(svgStr, attr.Value)
					if line == 0 {
						line = lineOfOffset(svgStr, int(dec.InputOffset()))
					}
					if res.Line == 0 {
						res.Line = line
					}
					res.Issues = append(res.Issues, fmt.Sprintf(
						"Unsupported rgba() color %q near line %d; use hex (#rrggbb) or rgb(r,g,b) with fill-opacity/stroke-opacity.\n%s",
						attr.Value, line, NumberedSnippet(svgStr, line),
					))
				}
			}
			depth++
		case xml.EndElement:
			depth--
			if depth < 0 {
				line := lineOfOffset(svgStr, int(dec.InputOffset()))
				if res.Line == 0 {
					res.Line = line
				}
				res.Issues = append(res.Issues, fmt.Sprintf(
					"Unexpected closing tag </%s> at line %d\n%s",
					t.Name.Local, line, NumberedSnippet(svgStr, line),
				))
			}
		}
	}
	if depth > 0 && len(res.Issues) == 0 {
		res.Issues = append(res.Issues, fmt.Sprintf("Unclosed XML tags: depth=%d at end of document.", depth))
	}

	// Run strict oksvg check + ntsvg rasterization once XML structure is sound.
	if len(res.Issues) == 0 {
		if err := strictParseOKSVG([]byte(svgStr)); err != nil {
			line := ErrorLine(err.Error())
			if line == 0 {
				line = locateRenderErrorLine(svgStr, err.Error())
			}
			if res.Line == 0 {
				res.Line = line
			}
			msg := fmt.Sprintf("SVG attribute/path error: %v", err)
			if line > 0 {
				msg += fmt.Sprintf(" (near line %d)\n%s", line, NumberedSnippet(svgStr, line))
			}
			res.Issues = append(res.Issues, msg)
		}
	}

	if len(res.Issues) == 0 {
		_, meta, err := RasterizeRGBA([]byte(svgStr), validationRenderEdge, validationRenderEdge)
		if err != nil {
			line := locateRenderErrorLine(svgStr, err.Error())
			if res.Line == 0 {
				res.Line = line
			}
			msg := fmt.Sprintf("Rasterizer error: %v", err)
			if line > 0 {
				msg += fmt.Sprintf(" (near line %d)\n%s", line, NumberedSnippet(svgStr, line))
			}
			res.Issues = append(res.Issues, msg)
		} else {
			res.Metadata = sanitizeMetadata(meta)
		}
	}

	if len(res.Issues) == 0 {
		res.Valid = true
		res.Status = "valid"
		return res
	}
	res.Status = firstLine(res.Issues[0])
	return res
}

// ValidateDetailed returns a human- and LLM-readable report matching the line
// numbering used by Draft.Read and Draft.ReplaceLines.
func ValidateDetailed(svgStr string) string {
	if strings.TrimSpace(svgStr) == "" {
		return "Error: empty SVG string"
	}
	res := Validate([]byte(svgStr))
	if res.Valid {
		return fmt.Sprintf(
			"Valid: well-formed XML with SVG namespace; renders cleanly (viewBox %g×%g, %d elements).",
			res.Metadata.ViewBox[2], res.Metadata.ViewBox[3], res.Metadata.TotalElements,
		)
	}
	return "Invalid:\n" + strings.Join(res.Issues, "\n")
}

// RepairFeedback formats a bounded retry message for either:
//   - toolMode=false (small-model Nebula feedback edge: requests a corrected
//     standalone <svg>...</svg> document), or
//   - toolMode=true (tool-assisted mode: requests minimal surgical edits via
//     svg_replace / svg_replace_lines).
func RepairFeedback(res ValidationResult, svgData []byte, toolMode bool) string {
	if res.Valid {
		return ""
	}
	var b strings.Builder
	b.WriteString("Your SVG failed validation:\n")
	b.WriteString(strings.Join(res.Issues, "\n"))

	if len(svgData) == 0 {
		if toolMode {
			b.WriteString("\n\nThe draft is empty. Build the SVG with svg_append and verify with svg_validate.")
		} else {
			b.WriteString("\n\nOutput a complete, valid <svg xmlns=\"http://www.w3.org/2000/svg\" ...>...</svg> document.")
		}
		return b.String()
	}

	if toolMode {
		b.WriteString("\n\nApply a minimal fix using svg_replace or svg_replace_lines (do NOT call svg_clear), then call svg_validate.")
	} else {
		b.WriteString("\n\nReturn ONLY the corrected, complete <svg xmlns=\"http://www.w3.org/2000/svg\" ...>...</svg> document with no extra prose.")
	}
	return b.String()
}

func strictParseOKSVG(data []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("svg parser panic: %v", r)
		}
	}()
	_, err = oksvg.ReadIconStream(bytes.NewReader(data), oksvg.StrictErrorMode)
	return err
}

func sanitizeMetadata(m ntsvg.Metadata) ntsvg.Metadata {
	m.Title = ntsvg.SanitizeForTerminal(m.Title)
	m.Description = ntsvg.SanitizeForTerminal(m.Description)
	m.Width = ntsvg.SanitizeForTerminal(m.Width)
	m.Height = ntsvg.SanitizeForTerminal(m.Height)
	if len(m.ElementCounts) > 0 {
		clean := make(map[string]int, len(m.ElementCounts))
		for k, v := range m.ElementCounts {
			clean[ntsvg.SanitizeForTerminal(k)] += v
		}
		m.ElementCounts = clean
	}
	return m
}

// NumberedLines renders 1-indexed inclusive lines [start, end] with "NNN | " prefixes.
func NumberedLines(content string, start, end int) string {
	lines := strings.Split(content, "\n")
	if start < 1 {
		start = 1
	}
	if end < 1 || end > len(lines) {
		end = len(lines)
	}
	if start > end {
		start = end
	}
	var b strings.Builder
	for i := start; i <= end; i++ {
		if i > start {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%3d | %s", i, lines[i-1])
	}
	return b.String()
}

// NumberedSnippet renders +/- 2 lines of numbered context around 1-indexed line.
func NumberedSnippet(content string, line int) string {
	return NumberedLines(content, line-snippetContextLines, line+snippetContextLines)
}

var reErrorLine = regexp.MustCompile(`(?:on|at) line (\d+)`)

// ErrorLine extracts a 1-indexed line number from an XML/parser error string, or 0.
func ErrorLine(msg string) int {
	m := reErrorLine.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	var n int
	_, _ = fmt.Sscanf(m[1], "%d", &n)
	return n
}

func lineOfOffset(s string, off int) int {
	if off > len(s) {
		off = len(s)
	}
	if off < 0 {
		off = 0
	}
	return 1 + strings.Count(s[:off], "\n")
}

func locateLiteralLine(content, literal string) int {
	if literal == "" {
		return 0
	}
	for i, line := range strings.Split(content, "\n") {
		if strings.Contains(line, literal) {
			return i + 1
		}
	}
	return 0
}

func locateRenderErrorLine(content, errMsg string) int {
	tokens := strings.Fields(errMsg)
	var candidates []string
	for _, t := range tokens {
		t = strings.Trim(t, `"'(),:;`)
		if len(t) < 3 {
			continue
		}
		if strings.IndexFunc(t, func(r rune) bool {
			return (r >= '0' && r <= '9') || r == '.' || r == '#' || r == '%' || r == '('
		}) >= 0 {
			candidates = append(candidates, t)
		}
	}
	slices.SortStableFunc(candidates, func(a, b string) int {
		return len(b) - len(a)
	})
	lines := strings.Split(content, "\n")
	for _, c := range candidates {
		for i, line := range lines {
			if strings.Contains(line, c) {
				return i + 1
			}
		}
	}
	return 0
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}

func hasSVGRootDocument(s string) bool {
	rest := strings.TrimSpace(s)
	for {
		switch {
		case strings.HasPrefix(rest, "<?"):
			end := strings.Index(rest, "?>")
			if end < 0 {
				return false
			}
			rest = strings.TrimSpace(rest[end+2:])
		case strings.HasPrefix(rest, "<!--"):
			end := strings.Index(rest, "-->")
			if end < 0 {
				return false
			}
			rest = strings.TrimSpace(rest[end+3:])
		default:
			return hasSVGTagPrefix(rest)
		}
	}
}
