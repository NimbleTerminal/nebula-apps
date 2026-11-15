// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package svgdoc

import (
	"hash/fnv"
	"math"
	"strings"

	"nimbleterminal.dev/ntsvg/stage"
)

// ProceduralSVG synthesizes a deterministic, self-contained SVG composition
// using nimbleterminal.dev/ntsvg/stage. Used for --no-engine runs, initial
// Studio canvas boot frames, and deterministic node tests.
func ProceduralSVG(prompt string, width, height float64) string {
	if width <= 0 {
		width = 640
	}
	if height <= 0 {
		height = 400
	}
	lower := strings.ToLower(prompt)
	if strings.Contains(lower, "chart") || strings.Contains(lower, "bar") || strings.Contains(lower, "revenue") {
		return stage.NewChart(width, height).
			SetTitle("Nebula SVGPad — Vector Telemetry").
			SetBackground("#0f172a").
			SetLabels("Q1", "Q2", "Q3", "Q4").
			AddSeries("Small Local", "#38bdf8", 16, 24, 29, 38).
			AddSeries("Hosted Critic", "#f472b6", 12, 19, 27, 35).
			BarStage().
			ToSVG()
	}
	if strings.Contains(lower, "line") || strings.Contains(lower, "wave") || strings.Contains(lower, "signal") {
		return stage.NewChart(width, height).
			SetTitle("Nebula Signal Bus").
			SetBackground("#0b1021").
			SetLabels("f0", "f1", "f2", "f3", "f4", "f5").
			AddSeries("Hot Inlet", "#34d399", 10, 28, 19, 36, 25, 42).
			AddSeries("Cold Latch", "#60a5fa", 8, 14, 14, 22, 22, 31).
			LineStage().
			ToSVG()
	}

	h := fnv.New32a()
	_, _ = h.Write([]byte(prompt))
	seed := h.Sum32()

	palettes := [][5]string{
		{"#090d16", "#1e293b", "#38bdf8", "#f472b6", "#facc15"},
		{"#0c141d", "#1f2937", "#34d399", "#818cf8", "#fbbf24"},
		{"#161026", "#2e1065", "#a78bfa", "#fb7185", "#2dd4bf"},
	}
	pal := palettes[int(seed)%len(palettes)]
	spokes := 8 + int(seed%9)

	st := stage.New(width, height).
		Background(pal[0]).
		SetTitle("Nebula SVGPad — Procedural Stage")

	cx, cy := width/2, height*0.47
	radius := math.Min(width, height) * 0.34

	// Subtle framing card.
	st.RoundRect(16, 16, width-32, height-32, 12, 12, stage.Fill(pal[1]).WithOpacity(0.45).WithStroke(pal[2], 1))
	st.Circle(cx, cy, radius*1.08, stage.Stroke(pal[2], 1.5).WithOpacity(0.35))
	st.Circle(cx, cy, radius*0.72, stage.Stroke(pal[3], 1.5).WithDash("6 4").WithOpacity(0.55))

	for i := 0; i < spokes; i++ {
		theta := (2 * math.Pi * float64(i)) / float64(spokes)
		px := cx + radius*0.62*math.Cos(theta)
		py := cy + radius*0.62*math.Sin(theta)
		accent := pal[2+(i%2)]
		st.Circle(px, py, radius*0.28, stage.Fill(accent).WithOpacity(0.24).WithStroke(accent, 2))
		st.Line(cx, cy, px, py, stage.Stroke(pal[4], 1.4).WithOpacity(0.7))
	}
	st.Circle(cx, cy, radius*0.14, stage.Fill(pal[4]))

	caption := strings.TrimSpace(prompt)
	if caption == "" {
		caption = "nebula svgpad · pure-go vector patchbay"
	}
	if len(caption) > 56 {
		caption = caption[:53] + "..."
	}
	st.Text(cx, height-28, caption, stage.Fill("#e2e8f0").WithFont("sans-serif", 14).WithAnchor("middle"))
	return st.ToSVG()
}
