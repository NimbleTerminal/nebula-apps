package caddoc

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"nimbleterminal.dev/nebula"
)

func TestEvaluateProceduralAndTranspileWGSL(t *testing.T) {
	ctx := context.Background()
	for _, prompt := range []string{
		"precision flanged mounting bracket",
		"14-tooth spur gear with lightening holes",
		"vented sensor enclosure with standoffs",
		"orbital rocket lander with fins",
	} {
		script := ProceduralLua(prompt)
		doc, err := EvaluateLua(ctx, script)
		if err != nil {
			t.Fatalf("EvaluateLua(%q): %v", prompt, err)
		}
		if len(doc.Parts) == 0 {
			t.Fatalf("expected >=1 parts for %q", prompt)
		}
		wgsl, err := BuildRaymarchWGSL(doc.VisibleParts("*"))
		if err != nil {
			t.Fatalf("BuildRaymarchWGSL(%q): %v", prompt, err)
		}
		if err := nebula.ValidateWGSL(wgsl); err != nil {
			t.Fatalf("ValidateWGSL(%q): %v\nWGSL:\n%s", prompt, err, wgsl)
		}
	}
}

func TestContactSheetAndSTLExport(t *testing.T) {
	ctx := context.Background()
	doc, err := EvaluateLua(ctx, ProceduralLua("vented enclosure"))
	if err != nil {
		t.Fatalf("EvaluateLua: %v", err)
	}
	sheet, err := RenderContactSheet(doc, 320, 240)
	if err != nil {
		t.Fatalf("RenderContactSheet: %v", err)
	}
	if sheet.Bounds().Dx() != 320 || sheet.Bounds().Dy() != 240 {
		t.Fatalf("unexpected sheet bounds %v", sheet.Bounds())
	}

	var stlBuf bytes.Buffer
	tris, err := ExportSTL(&stlBuf, doc, "", 64)
	if err != nil {
		t.Fatalf("ExportSTL: %v", err)
	}
	if tris <= 0 || stlBuf.Len() != 84+tris*50 {
		t.Fatalf("unexpected STL output: tris=%d bytes=%d", tris, stlBuf.Len())
	}
}

func TestLuaSandboxRejectsUnsafeAndInvalidScripts(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		code string
		want string
	}{
		{"no_register", `local sdf = require("sdf"); local s = sdf.sphere(4)`, "sdf.register"},
		{"bad_require", `local os = require("os")`, "not available"},
		{"nil_io", `io.open("/etc/passwd")`, "attempt to index a non-table object"},
		{"negative_radius", `local sdf = require("sdf"); sdf.register("bad", sdf.sphere(-2))`, "zero or negative"},
	}
	for _, tc := range cases {
		_, err := EvaluateLua(ctx, tc.code)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got err=%v, want substring %q", tc.name, err, tc.want)
		}
	}
}
