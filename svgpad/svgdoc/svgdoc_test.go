// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import (
	"context"
	"strings"
	"testing"

	"nimbleterminal.dev/nebula-apps/llm"
)

func TestDraftUndoRedoAndLiveCallback(t *testing.T) {
	var snapshots []string
	var revs []uint64
	d := NewDraft(WithMaxHistory(4), WithOnMutate(func(snap string, rev uint64) {
		snapshots = append(snapshots, snap)
		revs = append(revs, rev)
	}))

	d.Append("<svg>\n")
	d.Append("  <circle cx=\"10\" cy=\"10\" r=\"5\"/>\n")
	d.Append("</svg>")

	if err := d.Clear(); err == nil {
		t.Fatal("expected Clear to refuse non-empty draft")
	}

	if err := d.ReplaceLines(2, 2, `  <rect x="0" y="0" width="20" height="20"/>`); err != nil {
		t.Fatalf("ReplaceLines: %v", err)
	}
	if !strings.Contains(d.Snapshot(), "<rect") {
		t.Fatalf("expected <rect in snapshot, got: %s", d.Snapshot())
	}

	prev, ok := d.Undo()
	if !ok || !strings.Contains(prev, "<circle") {
		t.Fatalf("Undo got (%q, %v), expected <circle", prev, ok)
	}
	redone, ok := d.Redo()
	if !ok || !strings.Contains(redone, "<rect") {
		t.Fatalf("Redo got (%q, %v), expected <rect", redone, ok)
	}
	if len(snapshots) != 6 || revs[len(revs)-1] != 6 {
		t.Fatalf("expected 6 live mutation callbacks, got %d (revs=%v)", len(snapshots), revs)
	}
}

func TestExtractSVGFromSmallModelOutputs(t *testing.T) {
	raw := "<think>\nLet's place a cyan circle in the center.\n</think>\nSure! Here is your SVG:\n```xml\n<svg viewBox=\"0 0 100 100\">\n  <circle cx=\"50\" cy=\"50\" r=\"40\" fill=\"#38bdf8\"/>\n</svg>\n```\nEnjoy!"

	svg, ok := ExtractSVG(raw, true)
	if !ok {
		t.Fatal("ExtractSVG failed")
	}
	if !strings.Contains(svg, `xmlns="http://www.w3.org/2000/svg"`) {
		t.Fatalf("expected injected xmlns, got: %s", svg)
	}
	v := Validate([]byte(svg))
	if !v.Valid {
		t.Fatalf("extracted SVG failed validation: %+v", v)
	}
}

func TestValidateCatchesMalformedXMLForbiddenTagsAndRGBA(t *testing.T) {
	cases := []struct {
		name string
		svg  string
		want string
	}{
		{
			name: "missing namespace",
			svg:  `<svg viewBox="0 0 10 10"><rect width="10" height="10"/></svg>`,
			want: "Missing xmlns",
		},
		{
			name: "rgba color",
			svg:  "<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 10 10\">\n<rect width=\"10\" height=\"10\" fill=\"rgba(255,0,0,0.5)\"/>\n</svg>",
			want: "rgba()",
		},
		{
			name: "forbidden script",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><script>alert(1)</script></svg>`,
			want: "<script>",
		},
		{
			name: "strict oksvg bad hex color",
			svg:  "<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 10 10\">\n<circle cx=\"5\" cy=\"5\" r=\"4\" fill=\"#12345\"/>\n</svg>",
			want: "line 2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := Validate([]byte(tc.svg))
			if res.Valid {
				t.Fatalf("expected invalid for %s", tc.name)
			}
			joined := strings.Join(res.Issues, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("issues = %q, want substring %q", joined, tc.want)
			}
		})
	}
}

func TestProceduralSVGRasterizesAndEncodesPNG(t *testing.T) {
	svg := ProceduralSVG("cosmic synthwave rosette", 480, 320)
	res := Validate([]byte(svg))
	if !res.Valid {
		t.Fatalf("ProceduralSVG invalid: %+v", res)
	}
	rgba, meta, err := RasterizeRGBA([]byte(svg), 320, 240)
	if err != nil {
		t.Fatalf("RasterizeRGBA: %v", err)
	}
	if rgba.Bounds().Dx() <= 0 || rgba.Bounds().Dy() <= 0 {
		t.Fatalf("unexpected bounds: %v", rgba.Bounds())
	}
	if meta.ViewBox[2] != 480 || meta.ViewBox[3] != 320 {
		t.Fatalf("unexpected viewBox: %+v", meta.ViewBox)
	}
	pngBytes, err := EncodePNG(rgba)
	if err != nil || len(pngBytes) < 64 {
		t.Fatalf("EncodePNG: len=%d err=%v", len(pngBytes), err)
	}
}

func TestToolsEndToEndWithMockLLM(t *testing.T) {
	ctx := context.Background()
	var liveValidFrames int
	d := NewDraft(WithOnMutate(func(snap string, _ uint64) {
		if Validate([]byte(snap)).Valid {
			liveValidFrames++
		}
	}))
	tools := BuildTools(d, ToolOptions{EnablePreview: true})

	client, err := llm.New(ctx, llm.Config{Provider: "mock"}, tools...)
	if err != nil {
		t.Fatalf("llm.New: %v", err)
	}
	err = client.Stream(ctx, llm.Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: ToolModeSystemPrompt},
			{Role: llm.RoleUser, Content: "draw a quarterly revenue bar chart"},
		},
	}, llm.Handlers{})
	if err != nil {
		t.Fatalf("client.Stream: %v", err)
	}
	if liveValidFrames == 0 {
		t.Fatal("expected OnMutate to emit at least one valid SVG snapshot during tool run")
	}
	if !Validate(d.Bytes()).Valid {
		t.Fatalf("final draft invalid: %s", ValidateDetailed(d.Snapshot()))
	}
}

func TestParseCritiqueVerdict(t *testing.T) {
	ok, msg := ParseCritiqueVerdict("<think>checking</think>\n```json\n{\"approved\": false, \"critique\": \"Circle clipped on right edge\"}\n```")
	if ok || msg != "Circle clipped on right edge" {
		t.Fatalf("got (%v, %q)", ok, msg)
	}
	ok2, _ := ParseCritiqueVerdict("APPROVED: balanced geometry.")
	if !ok2 {
		t.Fatal("expected plain-text APPROVED prefix to parse as approved=true")
	}
}

func FuzzExtractAndValidateSVG(f *testing.F) {
	f.Add(ProceduralSVG("seed rosette", 200, 120))
	f.Add("```svg\n<svg viewBox=\"0 0 20 20\"><circle cx=\"10\" cy=\"10\" r=\"5\"/></svg>\n```")
	f.Add("<think>plan</think><svg xmlns=\"http://www.w3.org/2000/svg\"><path d=\"M0 0 L10 10 Z\"/></svg>")
	f.Add("<svg \x8f</svg>")
	f.Add("<THINK>\x8f</THINK><SVG viewBox=\"0 0 10 10\"/>")
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 64<<10 {
			return
		}
		svg, ok := ExtractSVG(raw, true)
		if !ok {
			return
		}
		_ = Validate([]byte(svg))
	})
}
