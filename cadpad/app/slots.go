// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package app

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/ntlayout/term"
	"nimbleterminal.dev/ntpicture"
)

type viewportSlotModel struct {
	session       *ntpicture.TerminalSession
	pic           *ntpicture.Picture
	img           *image.RGBA
	bounds        term.BoundsMsg
	visible       bool
	cols          int
	rows          int
	appliedMode   string
	presentedOnce bool
	dirty         bool
	busyLabel     string
}

func newViewportSlotModel() *viewportSlotModel {
	sess := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{})
	pic := ntpicture.New(ntpicture.Options{
		Session:     sess,
		AutoMode:    true,
		StableID:    true,
		RetireDelay: -1,
		Render: ntpicture.Config{
			Transient:   true,
			Fit:         ntpicture.FitContain,
			Background:  color.NRGBA{R: 11, G: 15, B: 25, A: 255},
			KittyFormat: ntpicture.KittyFormatZlib,
		},
	})
	return &viewportSlotModel{
		session: sess,
		pic:     pic,
	}
}

func (m *viewportSlotModel) Init() tea.Cmd {
	return tea.Batch(m.session.Init(), m.pic.Init())
}

func (m *viewportSlotModel) Close() tea.Cmd {
	if m.pic == nil {
		return nil
	}
	return m.pic.Close()
}

func (m *viewportSlotModel) Hide() tea.Cmd {
	if m.pic == nil || !m.visible {
		return nil
	}
	m.visible = false
	m.cols = 0
	m.rows = 0
	return m.pic.SetVisible(false)
}

func (m *viewportSlotModel) SetImage(img *image.RGBA) tea.Cmd {
	m.img = img
	return m.refresh()
}

func (m *viewportSlotModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	if m.pic != nil {
		if cmd := m.pic.Update(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}

	switch ev := msg.(type) {
	case term.BoundsMsg:
		m.bounds = ev
		cmds = append(cmds, m.syncGeometry(), m.refresh())
		return m, tea.Batch(cmds...)

	case ntpicture.PresentedMsg:
		if m.pic != nil && ev.Owner == m.pic {
			m.presentedOnce = true
			if m.dirty && !m.pic.Status().Busy {
				cmds = append(cmds, m.refresh())
			}
			return m, tea.Batch(cmds...)
		}

	case ntpicture.ErrorMsg:
		if m.pic != nil && ev.Owner == m.pic {
			if m.dirty && !m.pic.Status().Busy {
				cmds = append(cmds, m.refresh())
			}
			return m, tea.Batch(cmds...)
		}
	}
	return m, tea.Batch(cmds...)
}

func (m *viewportSlotModel) syncGeometry() tea.Cmd {
	if m.pic == nil {
		return nil
	}
	wantVis := m.bounds.Visible && !m.bounds.Content.Empty() && m.img != nil
	if !wantVis {
		if !m.visible {
			return nil
		}
		m.visible = false
		m.cols = 0
		m.rows = 0
		return m.pic.SetVisible(false)
	}

	var cmds []tea.Cmd
	if !m.visible {
		m.visible = true
		cmds = append(cmds, m.pic.SetVisible(true))
	}

	w := max(4, m.bounds.Content.Width)
	h := max(2, m.bounds.Content.Height)
	oversized := w > 297 || h > 297
	wantMode := "auto"
	if oversized {
		wantMode = "glyph"
	}

	applyMode := func() {
		if wantMode != m.appliedMode {
			m.appliedMode = wantMode
			if wantMode == "glyph" {
				cmds = append(cmds, m.pic.SetMode(ntpicture.PictureGlyph))
			} else {
				cmds = append(cmds, m.pic.SetMode(ntpicture.PictureAuto))
			}
		}
	}
	if oversized {
		applyMode()
	}
	if w != m.cols || h != m.rows {
		m.cols = w
		m.rows = h
		cmds = append(cmds, m.pic.SetSize(w, h))
	}
	if !oversized {
		applyMode()
	}
	return tea.Batch(cmds...)
}

func (m *viewportSlotModel) refresh() tea.Cmd {
	var cmds []tea.Cmd
	if gcmd := m.syncGeometry(); gcmd != nil {
		cmds = append(cmds, gcmd)
	}
	if m.pic == nil || !m.visible || m.img == nil {
		m.dirty = false
		return tea.Batch(cmds...)
	}
	if m.pic.Status().Busy && m.presentedOnce {
		m.dirty = true
		return tea.Batch(cmds...)
	}
	m.dirty = false
	cmds = append(cmds, m.pic.SetImageImmutable(m.img))
	return tea.Batch(cmds...)
}

func (m *viewportSlotModel) View() tea.View {
	w := max(1, m.bounds.Content.Width)
	h := max(1, m.bounds.Content.Height)

	if m.img != nil && m.pic != nil {
		if pv := m.pic.View(); pv != "" {
			return tea.NewView(pv)
		}
		b := m.img.Bounds()
		msg := fmt.Sprintf("Rendering 3D CAD frame (%dx%d)…", b.Dx(), b.Dy())
		return tea.NewView(centerMutedMessage(w, h, msg))
	}
	msg := "Ready — describe a 3D part below and press Enter (drag stage to orbit)"
	if m.busyLabel != "" {
		msg = "⟳ " + m.busyLabel
	}
	return tea.NewView(centerMutedMessage(w, h, msg))
}

func centerMutedMessage(w, h int, text string) string {
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	line := ansi.Truncate(text, max(1, w), "…")
	padLeft := max(0, (w-ansi.StringWidth(line))/2)
	rowIdx := max(0, h/2)
	rows := make([]string, h)
	for i := range rows {
		if i == rowIdx {
			rows[i] = strings.Repeat(" ", padLeft) + muted.Render(line)
		}
	}
	return strings.Join(rows, "\n")
}

type promptSlotModel struct {
	runes       []rune
	cursor      int
	focused     bool
	placeholder string
	charLimit   int
	bounds      term.BoundsMsg
	hint        string
}

func newPromptSlotModel(initialPrompt string) *promptSlotModel {
	m := &promptSlotModel{
		focused:     true,
		placeholder: "Describe a 3D CAD part or assembly (e.g. 'flanged spur gear with keyway') and press Enter…",
		charLimit:   2000,
	}
	if strings.TrimSpace(initialPrompt) != "" {
		m.SetValue(initialPrompt)
	}
	return m
}

func (m *promptSlotModel) Init() tea.Cmd { return nil }

func (m *promptSlotModel) Focus() tea.Cmd {
	m.focused = true
	return nil
}

func (m *promptSlotModel) Blur()          { m.focused = false }
func (m *promptSlotModel) Focused() bool  { return m.focused }
func (m *promptSlotModel) Value() string  { return string(m.runes) }

func (m *promptSlotModel) SetValue(v string) {
	clean := strings.ReplaceAll(strings.ReplaceAll(v, "\r", " "), "\n", " ")
	r := []rune(clean)
	if m.charLimit > 0 && len(r) > m.charLimit {
		r = r[:m.charLimit]
	}
	m.runes = r
	m.cursor = len(r)
}

func (m *promptSlotModel) insertText(s string) {
	if s == "" {
		return
	}
	var add []rune
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			add = append(add, ' ')
		} else if unicode.IsPrint(r) {
			add = append(add, r)
		}
	}
	if len(add) == 0 {
		return
	}
	if m.charLimit > 0 && len(m.runes)+len(add) > m.charLimit {
		rem := m.charLimit - len(m.runes)
		if rem <= 0 {
			return
		}
		add = add[:rem]
	}
	m.cursor = min(max(0, m.cursor), len(m.runes))
	next := make([]rune, 0, len(m.runes)+len(add))
	next = append(next, m.runes[:m.cursor]...)
	next = append(next, add...)
	next = append(next, m.runes[m.cursor:]...)
	m.runes = next
	m.cursor += len(add)
}

func (m *promptSlotModel) deleteWordBackward() {
	if m.cursor <= 0 {
		return
	}
	i := min(m.cursor, len(m.runes))
	for i > 0 && unicode.IsSpace(m.runes[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(m.runes[i-1]) {
		i--
	}
	m.runes = append(m.runes[:i], m.runes[m.cursor:]...)
	m.cursor = i
}

func (m *promptSlotModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case term.BoundsMsg:
		m.bounds = ev
		return m, nil
	case tea.MouseClickMsg:
		m.focused = true
		col := max(0, ev.Mouse().X-2)
		m.cursor = min(len(m.runes), col)
		return m, nil
	case tea.PasteMsg:
		if m.focused {
			m.insertText(ev.Content)
		}
		return m, nil
	case tea.KeyPressMsg:
		if !m.focused {
			return m, nil
		}
		switch ev.String() {
		case "left", "ctrl+b":
			m.cursor = max(0, m.cursor-1)
		case "right", "ctrl+f":
			m.cursor = min(len(m.runes), m.cursor+1)
		case "home", "ctrl+a":
			m.cursor = 0
		case "end", "ctrl+e":
			m.cursor = len(m.runes)
		case "backspace", "ctrl+h":
			if m.cursor > 0 && len(m.runes) > 0 {
				m.runes = append(m.runes[:m.cursor-1], m.runes[m.cursor:]...)
				m.cursor--
			}
		case "delete", "ctrl+d":
			if m.cursor < len(m.runes) {
				m.runes = append(m.runes[:m.cursor], m.runes[m.cursor+1:]...)
			}
		case "ctrl+u":
			if m.cursor > 0 {
				m.runes = append([]rune(nil), m.runes[m.cursor:]...)
				m.cursor = 0
			} else {
				m.runes = nil
			}
		case "ctrl+k":
			if m.cursor < len(m.runes) {
				m.runes = m.runes[:m.cursor]
			} else {
				m.runes = nil
				m.cursor = 0
			}
		case "ctrl+w", "alt+backspace":
			m.deleteWordBackward()
		case "space", " ":
			m.insertText(" ")
		default:
			if ev.Text != "" {
				m.insertText(ev.Text)
			}
		}
	}
	return m, nil
}

func (m *promptSlotModel) renderField(maxWidth int) string {
	promptGlyph := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("❯ ")
	if m.focused {
		promptGlyph = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("❯ ")
	}
	avail := max(4, maxWidth-2)

	if len(m.runes) == 0 {
		phStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
		if !m.focused {
			return promptGlyph + phStyle.Render(ansi.Truncate(m.placeholder, avail, "…"))
		}
		first := " "
		rest := ""
		phRunes := []rune(m.placeholder)
		if len(phRunes) > 0 {
			first = string(phRunes[0])
			rest = string(phRunes[1:])
		}
		cur := lipgloss.NewStyle().Foreground(lipgloss.Color("#020617")).Background(lipgloss.Color("#38BDF8")).Render(first)
		return promptGlyph + cur + phStyle.Render(ansi.Truncate(rest, max(0, avail-1), "…"))
	}

	curIdx := min(max(0, m.cursor), len(m.runes))
	start := 0
	if curIdx >= avail {
		start = curIdx - avail + 1
	}
	end := min(len(m.runes), start+avail)

	txtStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))
	if m.focused {
		txtStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC"))
	}
	if !m.focused {
		return promptGlyph + txtStyle.Render(string(m.runes[start:end]))
	}

	curStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#020617")).Background(lipgloss.Color("#38BDF8"))
	before := txtStyle.Render(string(m.runes[start:min(curIdx, end)]))
	if curIdx < end {
		at := curStyle.Render(string(m.runes[curIdx : curIdx+1]))
		after := ""
		if curIdx+1 < end {
			after = txtStyle.Render(string(m.runes[curIdx+1 : end]))
		}
		return promptGlyph + before + at + after
	}
	return promptGlyph + before + curStyle.Render(" ")
}

func (m *promptSlotModel) View() tea.View {
	w := max(1, m.bounds.Content.Width)
	if m.hint == "" || w < 44 {
		return tea.NewView(ansi.Truncate(m.renderField(w), w, ""))
	}
	badge := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#020617")).
		Background(lipgloss.Color("#38BDF8")).
		Padding(0, 1).
		Render(m.hint)
	bw := ansi.StringWidth(badge)
	left := m.renderField(max(6, w-bw-1))
	lw := ansi.StringWidth(left)
	if lw+1+bw > w {
		left = ansi.Truncate(left, max(1, w-bw-1), "")
		lw = ansi.StringWidth(left)
	}
	gap := strings.Repeat(" ", max(1, w-lw-bw))
	return tea.NewView(left + gap + badge)
}
