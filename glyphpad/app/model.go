// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package app implements the interactive ntlayout-driven GlyphPad Experience Mode
// layered over a live Nebula Engine (with native 24-bit Unicode/Braille cell rendering,
// stroke-by-stroke step debugging, tuiffects/CRT/matrix terminal shaders, coordinate-ruled
// bitmap vision previews, and .glyph.json/.ans/.png export) paired with instant Ctrl+G
// switching into the Nebula Studio patchbay.
package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/glyphpad/glyphdoc"
	"nimbleterminal.dev/nebula-apps/glyphpad/nodes"
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
	"nimbleterminal.dev/nebula/studio"
	"nimbleterminal.dev/ntlayout"
	"nimbleterminal.dev/ntlayout/spec"
	"nimbleterminal.dev/ntlayout/term"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

//go:embed experience.ntlayout.json
var experienceLayoutJSON []byte

const stepReplayInterval = 65 * time.Millisecond

// ViewMode selects how the main stage presents the glyph artwork.
type ViewMode uint8

const (
	// ViewCanvas renders crisp native 24-bit Unicode & Braille cells directly in the terminal.
	ViewCanvas ViewMode = iota
	// ViewRaster renders the JetBrains Mono + coordinate-ruler RGBA8 bitmap via ntpicture.
	ViewRaster
	// ViewSource shows the syntax-highlighted .glyph command debugger full-stage.
	ViewSource
	// ViewSplit shows the native Unicode canvas and .glyph command debugger side-by-side.
	ViewSplit
)

// String returns a human-readable label for v.
func (v ViewMode) String() string {
	switch v {
	case ViewRaster:
		return "Bitmap"
	case ViewSource:
		return "Ops"
	case ViewSplit:
		return "Split"
	default:
		return "Canvas"
	}
}

// Config configures an interactive GlyphPad Experience + Studio session.
type Config struct {
	Studio       *studio.Model
	StartStudio  bool
	ExportPrefix string
	Width        int
	Height       int
}

type expTapPump struct {
	mu     sync.Mutex
	events []nebula.OutletTapEvent
	notify chan struct{}
}

func newExpTapPump() *expTapPump {
	return &expTapPump{notify: make(chan struct{}, 1)}
}

func (p *expTapPump) push(ev nebula.OutletTapEvent) {
	p.mu.Lock()
	if len(p.events) >= 256 {
		p.events = p.events[len(p.events)-255:]
	}
	p.events = append(p.events, ev)
	p.mu.Unlock()
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

func (p *expTapPump) drain() []nebula.OutletTapEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.events) == 0 {
		return nil
	}
	out := append([]nebula.OutletTapEvent(nil), p.events...)
	p.events = p.events[:0]
	return out
}

type expTapWakeMsg struct{}

type stepReplayTickMsg struct {
	epoch uint64
}

type topPill struct {
	id       string
	startCol int
	endCol   int
}

type graphTopology struct {
	patchName     string
	modelSummary  string
	promptNodeID  string
	docNodeIDs    []string
	fxNodeIDs     []string
	ttySourceIDs  []string
	playGateIDs   []string
	stageImageIDs []string
	coderIDs      []string
	visionIDs     []string
	criticGateID  string
}

// Model is the root Bubble Tea v2 model combining GlyphPad's ntlayout Experience
// UI with live Ctrl+G switching into Nebula Studio.
type Model struct {
	ctx          context.Context
	studio       *studio.Model
	inStudio     bool
	exportPrefix string

	ctr             *term.Container
	viewportSlot    *viewportSlotModel
	promptSlot      *promptSlotModel
	shellNodeID     ntlayout.NodeID
	topbarNodeID    ntlayout.NodeID
	workspaceNodeID ntlayout.NodeID
	stageNodeID     ntlayout.NodeID
	canvasNodeID    ntlayout.NodeID
	imageNodeID     ntlayout.NodeID
	sourceNodeID    ntlayout.NodeID
	sidebarNodeID   ntlayout.NodeID
	inspectorNodeID ntlayout.NodeID
	streamNodeID    ntlayout.NodeID
	promptNodeID    ntlayout.NodeID
	footerNodeID    ntlayout.NodeID
	helpNodeID      ntlayout.NodeID

	origShellStyle     ntlayout.Style
	origTopbarStyle    ntlayout.Style
	origWorkspaceStyle ntlayout.Style
	origSidebarStyle   ntlayout.Style
	origPromptStyle    ntlayout.Style
	origFooterStyle    ntlayout.Style
	singleColsTpl      ntlayout.GridTemplate
	splitColsTpl       ntlayout.GridTemplate
	fullRowsTpl        ntlayout.GridTemplate

	cols           int
	rows           int
	viewMode       ViewMode
	fullscreen     bool
	showHelp       bool
	focusInspector bool
	topPills       []topPill
	sourceScrl     int
	streamScrl     int
	autoScroll     bool

	pump          *expTapPump
	topo          graphTopology
	lastReloadSeq uint64

	playing       bool
	stepCursor    int // -1 = full canvas; 0..N = stepped prefix
	stepRunning   bool
	replayEpoch   uint64
	fxModeIdx     int
	activeFXBadge string
	starterIdx    int

	currentPreset glyphdoc.Preset
	currentScript string
	docMeta       nodes.GlyphDocMetaPayload
	lastLoggedRv  uint64
	ttyByNode     map[string]string
	framesByNode  map[string]*image.RGBA
	compositeImg  *image.RGBA

	canvasOriginX int
	canvasOriginY int
	hoverCellX    int
	hoverCellY    int

	activityLog   []string
	liveStreams   map[string]string
	activeWorkers map[string]bool
	promptHistory []string
	historyIdx    int
	statusNotice  string
}

// New constructs a new GlyphPad Experience + Studio root Model.
func New(ctx context.Context, cfg Config) (*Model, error) {
	if cfg.Studio == nil {
		return nil, fmt.Errorf("glyphpad/app: Studio model is required")
	}
	doc, err := spec.ParseJSON(experienceLayoutJSON)
	if err != nil {
		return nil, fmt.Errorf("glyphpad/app: parse layout spec: %w", err)
	}
	ctr, err := term.NewContainerFromSpec(doc, term.DefaultUnitPolicy())
	if err != nil {
		return nil, fmt.Errorf("glyphpad/app: build layout container: %w", err)
	}
	ctr.SetViewOptions(true, tea.MouseModeCellMotion)

	singleTpl, err := ntlayout.ParseGridTemplate("1fr", nil)
	if err != nil {
		return nil, err
	}
	splitTpl, err := ntlayout.ParseGridTemplate("repeat(2, minmax(0, 1fr))", nil)
	if err != nil {
		return nil, err
	}
	fullRowsTpl, err := ntlayout.ParseGridTemplate("1fr", nil)
	if err != nil {
		return nil, err
	}

	cols := cfg.Width
	if cols <= 0 {
		cols = 128
	}
	rows := cfg.Height
	if rows <= 0 {
		rows = 38
	}

	topo := inspectGraphTopology(cfg.Studio.Engine().Spec())
	initialPrompt := initialPromptFromSpec(cfg.Studio.Engine().Spec(), topo.promptNodeID)

	vpSlot := newViewportSlotModel()
	prSlot := newPromptSlotModel(initialPrompt)
	prSlot.hint = "Enter ⏎"

	fxBadge := "UNICODE"
	if len(topo.fxNodeIDs) > 0 {
		fxBadge = "TUIFFECTS"
	} else if len(topo.docNodeIDs) > 1 {
		fxBadge = "A/B·DUEL"
	}

	m := &Model{
		ctx:           ctx,
		studio:        cfg.Studio,
		inStudio:      cfg.StartStudio,
		exportPrefix:  strings.TrimSpace(cfg.ExportPrefix),
		ctr:           ctr,
		viewportSlot:  vpSlot,
		promptSlot:    prSlot,
		singleColsTpl: singleTpl,
		splitColsTpl:  splitTpl,
		fullRowsTpl:   fullRowsTpl,
		cols:          cols,
		rows:          rows,
		viewMode:      ViewCanvas,
		autoScroll:    true,
		pump:          newExpTapPump(),
		topo:          topo,
		playing:       true,
		stepCursor:    -1,
		activeFXBadge: fxBadge,
		ttyByNode:     make(map[string]string),
		framesByNode:  make(map[string]*image.RGBA),
		hoverCellX:    -1,
		hoverCellY:    -1,
		liveStreams:   make(map[string]string),
		activeWorkers: make(map[string]bool),
		historyIdx:    -1,
	}
	if initialPrompt != "" {
		m.promptHistory = []string{initialPrompt}
		m.appendActivity("▸ Initial prompt: " + initialPrompt)
	}

	tree := ctr.Tree()
	for i := range tree.Len() {
		id := ntlayout.NodeID(i)
		switch tree.Meta(id).ID {
		case "shell":
			m.shellNodeID = id
			m.origShellStyle = tree.BaseStyle(id)
		case "topbar":
			m.topbarNodeID = id
			m.origTopbarStyle = tree.BaseStyle(id)
		case "workspace":
			m.workspaceNodeID = id
			m.origWorkspaceStyle = tree.BaseStyle(id)
		case "stage":
			m.stageNodeID = id
		case "glyph-canvas":
			m.canvasNodeID = id
		case "glyph-image":
			m.imageNodeID = id
		case "glyph-source":
			m.sourceNodeID = id
		case "sidebar":
			m.sidebarNodeID = id
			m.origSidebarStyle = tree.BaseStyle(id)
		case "inspector":
			m.inspectorNodeID = id
		case "stream":
			m.streamNodeID = id
		case "prompt":
			m.promptNodeID = id
			m.origPromptStyle = tree.BaseStyle(id)
		case "footer":
			m.footerNodeID = id
			m.origFooterStyle = tree.BaseStyle(id)
		case "help-modal":
			m.helpNodeID = id
		}
	}

	ctr.SetSlotModel("glyph-image", vpSlot)
	ctr.SetSlotModel("prompt-input", prSlot)
	ctr.SetSlotRenderer("topbar", m.renderTopBar)
	ctr.SetSlotRenderer("glyph-canvas", m.renderGlyphCanvasSlot)
	ctr.SetSlotRenderer("glyph-source", m.renderGlyphSourceSlot)
	ctr.SetSlotRenderer("glyph-inspector", m.renderInspectorSlot)
	ctr.SetSlotRenderer("agent-stream", m.renderStreamSlot)
	ctr.SetSlotRenderer("footer", m.renderFooterSlot)
	ctr.SetSlotRenderer("help-overlay", m.renderHelpModalSlot)
	ctr.SetFocus("prompt-input")

	m.syncBorderStyle()
	_ = ctr.Resize(cols, rows)

	if !m.inStudio {
		m.installExperienceTap()
	} else {
		m.studio.SetStatusBanner("Patchbay Mode · Unicode/Braille Glyph Graph · Ctrl+G returns to GlyphPad")
	}
	return m, nil
}

// InStudio reports whether the UI is currently showing the Nebula Studio patchbay.
func (m *Model) InStudio() bool { return m.inStudio }

// ActiveViewMode returns the active stage ViewMode in Experience Mode.
func (m *Model) ActiveViewMode() ViewMode { return m.viewMode }

// Fullscreen reports whether the stage is currently expanded fullscreen (Ctrl+F).
func (m *Model) Fullscreen() bool { return m.fullscreen }

// StepCursor returns the active stroke step index (-1 = live full canvas).
func (m *Model) StepCursor() int { return m.stepCursor }

// CurrentScript returns the latest validated `.glyph` command script.
func (m *Model) CurrentScript() string { return m.currentScript }

// CurrentPreset returns the latest validated `.glyph.json` Preset.
func (m *Model) CurrentPreset() glyphdoc.Preset { return m.currentPreset }

// Container returns the underlying ntlayout terminal Container.
func (m *Model) Container() *term.Container { return m.ctr }

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(
		m.studio.Init(),
		m.ctr.Init(),
		m.waitNextTapEvent(),
	)
}

func (m *Model) waitNextTapEvent() tea.Cmd {
	ctx := m.ctx
	notify := m.pump.notify
	return func() tea.Msg {
		if runtime.GOOS == "js" {
			if err := nebula.SleepYield(ctx, 16*time.Millisecond); err != nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return nil
			case <-notify:
				return expTapWakeMsg{}
			default:
			}
			if err := nebula.SleepYield(ctx, 100*time.Millisecond); err != nil {
				return nil
			}
			return expTapWakeMsg{}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-notify:
			return expTapWakeMsg{}
		}
	}
}

func (m *Model) scheduleStepTick() tea.Cmd {
	m.replayEpoch++
	ep := m.replayEpoch
	ctx := m.ctx
	if runtime.GOOS == "js" {
		return func() tea.Msg {
			if err := nebula.SleepYield(ctx, stepReplayInterval); err != nil {
				return nil
			}
			return stepReplayTickMsg{epoch: ep}
		}
	}
	return tea.Tick(stepReplayInterval, func(time.Time) tea.Msg {
		return stepReplayTickMsg{epoch: ep}
	})
}

func (m *Model) syncBorderStyle() {
	m.ctr.SetBorderOptions(
		term.BorderRounded,
		lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")),
		!m.showHelp,
	)
}

// SetViewMode switches between native Unicode Canvas, JetBrains Mono Bitmap, .glyph Ops, and Split views.
func (m *Model) SetViewMode(mode ViewMode) tea.Cmd {
	m.viewMode = mode
	tree := m.ctr.Tree()

	stageStyle := tree.BaseStyle(m.stageNodeID)
	canvasStyle := tree.BaseStyle(m.canvasNodeID)
	imgStyle := tree.BaseStyle(m.imageNodeID)
	srcStyle := tree.BaseStyle(m.sourceNodeID)

	var cmds []tea.Cmd
	if mode != ViewRaster {
		if hcmd := m.viewportSlot.Hide(); hcmd != nil {
			cmds = append(cmds, hcmd)
		}
	}

	switch mode {
	case ViewRaster:
		stageStyle.GridTemplateColumns = m.singleColsTpl
		canvasStyle.Display = ntlayout.DisplayNone
		imgStyle.Display = ntlayout.DisplayBlock
		srcStyle.Display = ntlayout.DisplayNone
	case ViewSource:
		stageStyle.GridTemplateColumns = m.singleColsTpl
		canvasStyle.Display = ntlayout.DisplayNone
		imgStyle.Display = ntlayout.DisplayNone
		srcStyle.Display = ntlayout.DisplayBlock
	case ViewSplit:
		stageStyle.GridTemplateColumns = m.splitColsTpl
		canvasStyle.Display = ntlayout.DisplayBlock
		imgStyle.Display = ntlayout.DisplayNone
		srcStyle.Display = ntlayout.DisplayBlock
	default:
		stageStyle.GridTemplateColumns = m.singleColsTpl
		canvasStyle.Display = ntlayout.DisplayBlock
		imgStyle.Display = ntlayout.DisplayNone
		srcStyle.Display = ntlayout.DisplayNone
	}

	cmds = append(cmds,
		m.ctr.SetNodeBaseStyle(m.stageNodeID, stageStyle),
		m.ctr.SetNodeBaseStyle(m.canvasNodeID, canvasStyle),
		m.ctr.SetNodeBaseStyle(m.imageNodeID, imgStyle),
		m.ctr.SetNodeBaseStyle(m.sourceNodeID, srcStyle),
	)

	if mode == ViewRaster {
		m.compositeImg = m.buildStageImage()
		if m.compositeImg != nil {
			if icmd := m.viewportSlot.SetImage(m.compositeImg); icmd != nil {
				cmds = append(cmds, icmd)
			}
		}
	}
	m.statusNotice = "Stage view: " + mode.String()
	return tea.Batch(cmds...)
}

// ToggleFullscreen expands the glyph stage across the full terminal (Ctrl+F) or restores chrome.
func (m *Model) ToggleFullscreen() tea.Cmd {
	m.fullscreen = !m.fullscreen
	var cmds []tea.Cmd

	if m.fullscreen {
		m.promptSlot.Blur()
		m.focusInspector = false

		sh := m.origShellStyle
		sh.GridTemplateRows = m.fullRowsTpl
		ws := m.origWorkspaceStyle
		ws.GridTemplateColumns = m.singleColsTpl
		ws.GridTemplateRows = m.fullRowsTpl

		tb := m.origTopbarStyle
		tb.Display = ntlayout.DisplayNone
		sb := m.origSidebarStyle
		sb.Display = ntlayout.DisplayNone
		pr := m.origPromptStyle
		pr.Display = ntlayout.DisplayNone
		ft := m.origFooterStyle
		ft.Display = ntlayout.DisplayNone

		cmds = append(cmds,
			m.ctr.SetNodeBaseStyle(m.shellNodeID, sh),
			m.ctr.SetNodeBaseStyle(m.topbarNodeID, tb),
			m.ctr.SetNodeBaseStyle(m.workspaceNodeID, ws),
			m.ctr.SetNodeBaseStyle(m.sidebarNodeID, sb),
			m.ctr.SetNodeBaseStyle(m.promptNodeID, pr),
			m.ctr.SetNodeBaseStyle(m.footerNodeID, ft),
			m.ctr.Resize(m.cols, m.rows),
		)
		m.statusNotice = "Fullscreen canvas — press Ctrl+F or Esc to restore controls"
		return tea.Batch(cmds...)
	}

	cmds = append(cmds,
		m.ctr.SetNodeBaseStyle(m.shellNodeID, m.origShellStyle),
		m.ctr.SetNodeBaseStyle(m.topbarNodeID, m.origTopbarStyle),
		m.ctr.SetNodeBaseStyle(m.workspaceNodeID, m.origWorkspaceStyle),
		m.ctr.SetNodeBaseStyle(m.sidebarNodeID, m.origSidebarStyle),
		m.ctr.SetNodeBaseStyle(m.promptNodeID, m.origPromptStyle),
		m.ctr.SetNodeBaseStyle(m.footerNodeID, m.origFooterStyle),
		m.ctr.Resize(m.cols, m.rows),
	)
	m.statusNotice = "Restored GlyphPad workspace"
	return tea.Batch(cmds...)
}

// SetStep sets the stroke-by-stroke step debugger (-1 = live full canvas, 0..N = prefix).
func (m *Model) SetStep(step int) {
	total := m.docMeta.Metadata.CommandCount
	if total <= 0 {
		m.stepCursor = -1
		return
	}
	if step < 0 || step >= total {
		m.stepCursor = -1
	} else {
		m.stepCursor = step
	}
	eng := m.studio.Engine()
	if eng == nil {
		return
	}
	s := m.stepCursor
	raw, err := json.Marshal(nodes.GlyphControlsCommand{Step: &s})
	if err != nil {
		return
	}
	jv, err := nebula.JSONValue(raw)
	if err != nil {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "controls", jv)
	}
	if m.stepCursor < 0 {
		m.statusNotice = fmt.Sprintf("Step: LIVE (%d/%d ops)", total, total)
	} else {
		m.statusNotice = fmt.Sprintf("Step: %d/%d ops", m.stepCursor, total)
	}
}

// StepBy increments or decrements the stroke step cursor (matching `f` / `b` in original glyphpad).
func (m *Model) StepBy(delta int) {
	m.stepRunning = false
	total := m.docMeta.Metadata.CommandCount
	if total <= 0 {
		return
	}
	cur := m.stepCursor
	if cur < 0 {
		if delta < 0 {
			m.SetStep(max(0, total+delta))
		} else {
			m.SetStep(1)
		}
		return
	}
	next := cur + delta
	if next >= total {
		m.SetStep(-1)
	} else {
		m.SetStep(max(0, next))
	}
}

// StartStepReplay animates stroke-by-stroke construction from step 1 to CommandCount.
func (m *Model) StartStepReplay() tea.Cmd {
	if m.docMeta.Metadata.CommandCount <= 0 {
		return nil
	}
	if m.stepRunning {
		m.stepRunning = false
		m.statusNotice = "Paused stroke replay"
		return nil
	}
	m.stepRunning = true
	m.SetStep(1)
	m.statusNotice = "Replaying strokes…"
	return m.scheduleStepTick()
}

// SetFXMode switches the live terminal cell shader mode (on `transform/glyph-fx@1` if present,
// or applies locally on the Experience stage).
func (m *Model) SetFXMode(mode string) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	idx := slices.Index(glyphdoc.FXModes, mode)
	if idx < 0 {
		m.statusNotice = "Unknown FX mode " + mode + " (try " + strings.Join(glyphdoc.FXModes, ", ") + ")"
		return
	}
	m.fxModeIdx = idx
	m.activeFXBadge = strings.ToUpper(mode)

	eng := m.studio.Engine()
	if eng != nil && len(m.topo.fxNodeIDs) > 0 {
		raw, err := json.Marshal(nodes.GlyphFXControl{Mode: mode, Replay: true})
		if err == nil {
			if jv, jErr := nebula.JSONValue(raw); jErr == nil {
				for _, fid := range m.topo.fxNodeIDs {
					_ = eng.SendInput(m.ctx, fid, "controls", jv)
				}
			}
		}
	}
	m.statusNotice = "Cell FX: " + mode
}

// CycleFXMode cycles through `glyphdoc.FXModes`.
func (m *Model) CycleFXMode(delta int) {
	n := len(glyphdoc.FXModes)
	m.fxModeIdx = (m.fxModeIdx + delta + n) % n
	m.SetFXMode(glyphdoc.FXModes[m.fxModeIdx])
}

// CycleStarter cycles through built-in starter glyph presets (`solar-orrery`, `cyber-owl`, `synth-citadel`, `circuit-mandala`).
func (m *Model) CycleStarter(delta int) {
	starters := glyphdoc.Starters()
	if len(starters) == 0 {
		return
	}
	m.starterIdx = (m.starterIdx + delta + len(starters)) % len(starters)
	m.InstallPreset(starters[m.starterIdx])
}

// InstallPreset validates and sends p directly into transform/glyph-doc@1.glyph.
func (m *Model) InstallPreset(p glyphdoc.Preset) {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return
	}
	sv, err := nebula.StringValue(string(raw))
	if err != nil {
		return
	}
	m.stepRunning = false
	m.stepCursor = -1
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "glyph", sv)
	}
	m.appendActivity("✦ Loaded glyph preset: " + p.Name)
	m.statusNotice = "Loaded preset: " + p.Name
}

// SetPlaying opens or closes any `play_gate` animation clock valves in the patch.
func (m *Model) SetPlaying(play bool) {
	m.playing = play
	eng := m.studio.Engine()
	if eng != nil {
		for _, gid := range m.topo.playGateIDs {
			_ = eng.SendInput(m.ctx, gid, "open", nebula.BoolValue(play))
		}
	}
	if play {
		m.statusNotice = "Animation: ▶ LIVE"
	} else {
		m.statusNotice = "Animation: ⏸ PAUSED"
	}
}

// ToggleHelp shows or hides the ? Help modal overlay.
func (m *Model) ToggleHelp() tea.Cmd {
	m.showHelp = !m.showHelp
	m.syncBorderStyle()
	helpStyle := m.ctr.Tree().BaseStyle(m.helpNodeID)
	if m.showHelp {
		helpStyle.Display = ntlayout.DisplayBlock
	} else {
		helpStyle.Display = ntlayout.DisplayNone
	}
	return m.ctr.SetNodeBaseStyle(m.helpNodeID, helpStyle)
}

// ToggleStudio switches live between GlyphPad Experience Mode and Nebula Studio Patchbay.
func (m *Model) ToggleStudio() tea.Cmd {
	var cmds []tea.Cmd
	if !m.inStudio {
		m.inStudio = true
		if hcmd := m.viewportSlot.Hide(); hcmd != nil {
			cmds = append(cmds, hcmd)
		}
		_, scmd := m.studio.Update(tea.WindowSizeMsg{Width: m.cols, Height: m.rows})
		if scmd != nil {
			cmds = append(cmds, scmd)
		}
		if ed := m.studio.Editor(); ed != nil && m.topo.promptNodeID != "" {
			ed.SelectNode(m.topo.promptNodeID)
		}
		m.studio.SetStatusBanner("Patchbay Mode · Unicode/Braille Glyph Graph · Ctrl+G returns to GlyphPad")
		return tea.Batch(cmds...)
	}

	m.inStudio = false
	_, scmd := m.studio.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	if scmd != nil {
		cmds = append(cmds, scmd)
	}
	if ed := m.studio.Editor(); ed != nil && ed.Picture() != nil {
		if pcmd := ed.Picture().SetVisible(false); pcmd != nil {
			cmds = append(cmds, pcmd)
		}
	}

	m.topo = inspectGraphTopology(m.studio.Engine().Spec())
	if curPrompt := initialPromptFromSpec(m.studio.Engine().Spec(), m.topo.promptNodeID); curPrompt != "" && strings.TrimSpace(m.promptSlot.Value()) == "" {
		m.promptSlot.SetValue(curPrompt)
	}
	m.installExperienceTap()
	m.focusInspector = false
	m.ctr.SetFocus("prompt-input")
	if fcmd := m.promptSlot.Focus(); fcmd != nil {
		cmds = append(cmds, fcmd)
	}
	if rcmd := m.ctr.Resize(m.cols, m.rows); rcmd != nil {
		cmds = append(cmds, rcmd)
	}
	if m.viewMode == ViewRaster {
		if vcmd := m.viewportSlot.refresh(); vcmd != nil {
			cmds = append(cmds, vcmd)
		}
	}
	m.statusNotice = "Returned to GlyphPad Experience Mode"
	return tea.Batch(cmds...)
}

func (m *Model) installExperienceTap() {
	eng := m.studio.Engine()
	if eng == nil {
		return
	}
	sp := eng.Spec()
	m.topo = inspectGraphTopology(sp)

	fullRes := make(map[string]bool)
	for _, id := range m.topo.stageImageIDs {
		fullRes[id] = true
	}
	eng.SetTap(nebula.TapConfig{
		AllNodes:         true,
		FullResNodes:     fullRes,
		MaxPreviewWidth:  1024,
		MaxPreviewHeight: 1024,
		MaxTTYCols:       240,
		MaxTTYRows:       128,
		MinInterval:      0,
		ReplayCached:     true,
	}, m.pump.push)
}

// DrainEvents synchronously processes any queued tap events into Experience state.
func (m *Model) DrainEvents() tea.Cmd {
	var cmds []tea.Cmd

	if !m.inStudio && m.studio != nil && m.studio.Engine() != nil {
		reloads := m.studio.Engine().Stats().Reloads
		if reloads != m.lastReloadSeq {
			m.lastReloadSeq = reloads
			m.installExperienceTap()
		}
	}

	events := m.pump.drain()
	if len(events) == 0 {
		return nil
	}

	frameChanged := false
	for _, ev := range events {
		if ev.Frame != nil && slices.Contains(m.topo.stageImageIDs, ev.NodeID) {
			m.framesByNode[ev.NodeID] = ev.Frame.RGBA()
			frameChanged = true
		}

		if slices.Contains(m.topo.fxNodeIDs, ev.NodeID) {
			switch ev.Outlet {
			case "tty":
				if s, ok := ev.Value.StringVal(); ok && s != "" {
					m.ttyByNode[ev.NodeID] = s
				}
			case "mode":
				if s, ok := ev.Value.StringVal(); ok && s != "" {
					m.activeFXBadge = strings.ToUpper(s)
				}
			}
		}

		if slices.Contains(m.topo.docNodeIDs, ev.NodeID) {
			switch ev.Outlet {
			case "tty":
				if s, ok := ev.Value.StringVal(); ok && s != "" {
					m.ttyByNode[ev.NodeID] = s
				}
			case "script":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					m.currentScript = s
				}
			case "spec":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					var p glyphdoc.Preset
					if json.Unmarshal([]byte(s), &p) == nil {
						m.currentPreset = p
					}
				}
			case "error":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					firstLine := strings.SplitN(strings.TrimSpace(s), "\n", 2)[0]
					m.appendActivity("⚠ Glyph repair: " + firstLine)
				}
			case "meta":
				if raw, ok := ev.Value.JSON(); ok {
					var meta nodes.GlyphDocMetaPayload
					if json.Unmarshal(raw, &meta) == nil {
						m.docMeta = meta
						m.stepCursor = meta.Step
						if meta.Valid && meta.Revision > 0 && meta.Revision != m.lastLoggedRv {
							m.lastLoggedRv = meta.Revision
							m.appendActivity(fmt.Sprintf("✓ %s rev #%d · %d ops · %d cells (%dx%d)",
								ev.NodeID, meta.Revision, meta.Metadata.CommandCount, meta.Metadata.ActiveCells,
								meta.Metadata.Width, meta.Metadata.Height))
						}
					}
				}
			}
		}

		if slices.Contains(m.topo.coderIDs, ev.NodeID) {
			switch ev.Outlet {
			case "stream":
				if delta, ok := ev.Value.StringVal(); ok && delta != "" {
					if strings.HasPrefix(delta, "[error] ") {
						delete(m.activeWorkers, ev.NodeID)
						delete(m.liveStreams, ev.NodeID)
						errMsg := strings.TrimSpace(strings.TrimPrefix(delta, "[error] "))
						m.appendActivity("⚠ " + ev.NodeID + ": " + errMsg)
						m.statusNotice = "LLM error — see stream / --log-file"
						continue
					}
					m.activeWorkers[ev.NodeID] = true
					cur := m.liveStreams[ev.NodeID] + delta
					if len(cur) > 600 {
						cur = "…" + cur[len(cur)-599:]
					}
					m.liveStreams[ev.NodeID] = cur
				}
			case "glyph":
				delete(m.activeWorkers, ev.NodeID)
			case "usage":
				delete(m.activeWorkers, ev.NodeID)
				delete(m.liveStreams, ev.NodeID)
				if raw, ok := ev.Value.JSON(); ok {
					var u struct {
						Mode  string `json:"mode"`
						Usage struct {
							InputTokens  int64 `json:"input_tokens"`
							OutputTokens int64 `json:"output_tokens"`
						} `json:"usage"`
					}
					if json.Unmarshal(raw, &u) == nil {
						m.appendActivity(fmt.Sprintf("⚡ %s (%s): %d→%d tok",
							ev.NodeID, u.Mode, u.Usage.InputTokens, u.Usage.OutputTokens))
					}
				}
			}
		}

		if slices.Contains(m.topo.visionIDs, ev.NodeID) && ev.Outlet == "verdict" {
			delete(m.activeWorkers, ev.NodeID)
			if raw, ok := ev.Value.JSON(); ok {
				var v struct {
					Approved bool   `json:"approved"`
					Critique string `json:"critique"`
				}
				if json.Unmarshal(raw, &v) == nil {
					if v.Approved {
						m.appendActivity("👁 Spatial critic: APPROVED ✓")
					} else if strings.TrimSpace(v.Critique) != "" {
						m.appendActivity("👁 Spatial critique: " + strings.TrimSpace(v.Critique))
					}
				}
			}
		}
	}

	m.syncBusyState()

	if frameChanged {
		m.compositeImg = m.buildStageImage()
		if m.viewMode == ViewRaster && m.compositeImg != nil {
			if cmd := m.viewportSlot.SetImage(m.compositeImg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) syncBusyState() {
	if len(m.activeWorkers) == 0 {
		m.viewportSlot.busyLabel = ""
		m.promptSlot.hint = "Enter ⏎"
		return
	}
	names := make([]string, 0, len(m.activeWorkers))
	for k := range m.activeWorkers {
		names = append(names, k)
	}
	slices.Sort(names)
	m.viewportSlot.busyLabel = "Drawing (" + strings.Join(names, ", ") + ")…"
	m.promptSlot.hint = "⟳ Busy"
}

func (m *Model) buildStageImage() *image.RGBA {
	ordered := make([]*image.RGBA, 0, max(1, len(m.topo.stageImageIDs)))
	for _, id := range m.topo.stageImageIDs {
		if img := m.framesByNode[id]; img != nil {
			ordered = append(ordered, img)
		}
	}
	if len(ordered) == 0 {
		if ansiOut := m.activeTTYString(); ansiOut != "" {
			return glyphdoc.RenderANSIToRGBA(ansiOut, 48, 20, glyphdoc.RasterOptions{ShowRulers: true})
		}
		return nil
	}
	if len(ordered) == 1 {
		return ordered[0]
	}
	return composeSideBySide(ordered)
}

func (m *Model) activeTTYString() string {
	sources := m.topo.ttySourceIDs
	var panels []string
	for _, id := range sources {
		if s := m.ttyByNode[id]; strings.TrimSpace(s) != "" {
			panels = append(panels, s)
		}
	}
	if len(panels) == 0 {
		return ""
	}
	raw := panels[0]
	if len(panels) > 1 {
		raw = joinANSIHorizontally(panels)
	}
	// If no glyph-fx node is in the graph and the user selected a local preview FX mode, apply it!
	if len(m.topo.fxNodeIDs) == 0 && m.fxModeIdx > 0 && m.fxModeIdx < len(glyphdoc.FXModes) {
		mode := glyphdoc.FXModes[m.fxModeIdx]
		g := glyphdoc.ParseANSIToGrid(raw, 16, 6)
		raw = glyphdoc.ApplyCellFX(g, mode, float64(time.Now().UnixMilli()%10000)/1000.0).RenderANSI()
	}
	return raw
}

func joinANSIHorizontally(panels []string) string {
	splitPanels := make([][]string, len(panels))
	widths := make([]int, len(panels))
	maxRows := 0
	for i, p := range panels {
		lines := strings.Split(strings.TrimRight(p, "\n"), "\n")
		splitPanels[i] = lines
		if len(lines) > maxRows {
			maxRows = len(lines)
		}
		for _, ln := range lines {
			widths[i] = max(widths[i], ansi.StringWidth(ln))
		}
	}
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("#475569")).Render(" │ ")
	rows := make([]string, maxRows)
	for r := range maxRows {
		var rowParts []string
		for i, lines := range splitPanels {
			cellLine := ""
			if r < len(lines) {
				cellLine = lines[r]
			}
			pad := max(0, widths[i]-ansi.StringWidth(cellLine))
			rowParts = append(rowParts, cellLine+strings.Repeat(" ", pad))
		}
		rows[r] = strings.Join(rowParts, sep)
	}
	return strings.Join(rows, "\n")
}

// SubmitPrompt handles `/preset`, `/step`, `/replay`, `/fx`, `/pause`, `/play`,
// `/save`, `/load`, `/fullscreen`, `/help`, and `/quit` slash commands, or routes
// natural-language prompts into the graph's `source/prompt@1` node.
func (m *Model) SubmitPrompt(text string) tea.Cmd {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "/") {
		cmd := m.executeSlashCommand(trimmed)
		m.promptSlot.SetValue("")
		return cmd
	}

	eng := m.studio.Engine()
	if eng == nil || m.topo.promptNodeID == "" {
		return nil
	}
	m.stepRunning = false
	m.stepCursor = -1
	if trimmed == "" {
		_ = eng.SendInput(m.ctx, m.topo.promptNodeID, "trigger", nebula.BangValue())
		m.appendActivity("⚡ Re-triggered prompt source")
		m.statusNotice = "Triggered glyph generation"
		return nil
	}
	if len(m.promptHistory) == 0 || m.promptHistory[len(m.promptHistory)-1] != trimmed {
		m.promptHistory = append(m.promptHistory, trimmed)
	}
	m.historyIdx = -1
	for _, cid := range m.topo.coderIDs {
		m.activeWorkers[cid] = true
	}
	m.syncBusyState()
	_ = eng.SendInput(m.ctx, m.topo.promptNodeID, "prompt", nebula.MustStringValue(trimmed))
	m.appendActivity("▸ Prompt: " + trimmed)
	m.statusNotice = "Composing Unicode & Braille art…"
	return nil
}

func (m *Model) executeSlashCommand(line string) tea.Cmd {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return nil
	}
	verb := strings.ToLower(fields[0])
	switch verb {
	case "/preset":
		if len(fields) < 2 {
			starters := glyphdoc.Starters()
			names := make([]string, len(starters))
			for i, s := range starters {
				names[i] = s.Name
			}
			m.statusNotice = "Starters: " + strings.Join(names, ", ")
			return nil
		}
		p, ok := glyphdoc.StarterByName(fields[1])
		if !ok {
			m.statusNotice = fmt.Sprintf("Unknown starter %q (try solar-orrery, cyber-owl, synth-citadel, circuit-mandala)", fields[1])
			return nil
		}
		m.InstallPreset(p)
		return nil

	case "/step":
		if len(fields) < 2 || strings.EqualFold(fields[1], "live") || strings.EqualFold(fields[1], "all") {
			m.stepRunning = false
			m.SetStep(-1)
			return nil
		}
		n, err := strconv.Atoi(fields[1])
		if err != nil {
			m.statusNotice = "Usage: /step <0..N|live>"
			return nil
		}
		m.stepRunning = false
		m.SetStep(n)
		return nil

	case "/replay":
		return m.StartStepReplay()

	case "/fx":
		if len(fields) < 2 {
			m.statusNotice = "FX modes: " + strings.Join(glyphdoc.FXModes, ", ")
			return nil
		}
		m.SetFXMode(fields[1])
		return nil

	case "/pause":
		m.stepRunning = false
		m.SetPlaying(false)
		return nil

	case "/play", "/resume":
		m.SetPlaying(true)
		return nil

	case "/save":
		if len(fields) < 2 {
			m.statusNotice = "Usage: /save <filename.glyph.json|filename.glyph>"
			return nil
		}
		if err := glyphdoc.SavePreset(fields[1], m.currentPreset); err != nil {
			m.statusNotice = "Save failed: " + err.Error()
			return nil
		}
		saved := glyphdoc.GlyphFilename(fields[1])
		m.appendActivity("💾 Saved glyph preset " + saved)
		m.statusNotice = "Saved " + saved
		return nil

	case "/load":
		if len(fields) < 2 {
			m.statusNotice = "Usage: /load <filename.glyph.json|filename.glyph>"
			return nil
		}
		p, err := glyphdoc.LoadPreset(fields[1])
		if err != nil {
			m.statusNotice = "Load failed: " + err.Error()
			return nil
		}
		m.InstallPreset(p)
		return nil

	case "/fullscreen":
		return m.ToggleFullscreen()

	case "/help":
		if !m.showHelp {
			return m.ToggleHelp()
		}
		return nil

	case "/quit", "/exit":
		return m.quitAll(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	default:
		m.statusNotice = "Unknown command " + verb + " (try /preset, /step, /replay, /fx, /save, /load, /help)"
		return nil
	}
}

// UndoDoc sends an undo event to all transform/glyph-doc@1 nodes in the graph.
func (m *Model) UndoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	m.stepRunning = false
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "undo", nebula.BangValue())
	}
	m.statusNotice = "Undo glyph revision"
}

// RedoDoc sends a redo event to all transform/glyph-doc@1 nodes in the graph.
func (m *Model) RedoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	m.stepRunning = false
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "redo", nebula.BangValue())
	}
	m.statusNotice = "Redo glyph revision"
}

// ToggleCriticGate toggles the human-in-the-loop coordinate-ruled spatial vision critic gate.
func (m *Model) ToggleCriticGate() tea.Cmd {
	if m.topo.criticGateID == "" || m.studio.Editor() == nil {
		m.statusNotice = "No vision critic gate in current preset (try --preset glyphpad-vision-loop)"
		return nil
	}
	nextOpen := !m.isCriticGateOpen()
	cmd, err := m.studio.Editor().ApplyEdits(nodegraph.SetParam(m.topo.criticGateID, "open", nextOpen))
	if err != nil {
		m.statusNotice = "Gate toggle error: " + err.Error()
		return nil
	}
	m.installExperienceTap()
	if nextOpen {
		img := m.buildStageImage()
		if img != nil {
			if frm, fErr := nebula.NewRGBAFrame(img); fErr == nil {
				if val, vErr := nebula.FrameValue(frm); vErr == nil {
					_ = m.studio.Engine().SendInput(m.ctx, m.topo.criticGateID, "in", val)
				}
			}
		}
	}
	stateWord := "CLOSED"
	if nextOpen {
		stateWord = "OPEN"
	}
	m.appendActivity(fmt.Sprintf("👁 Spatial glyph critic gate %s (%s)", m.topo.criticGateID, stateWord))
	m.statusNotice = "Vision critic gate: " + stateWord
	return cmd
}

func (m *Model) isCriticGateOpen() bool {
	if m.topo.criticGateID == "" || m.studio.Engine() == nil {
		return false
	}
	sp := m.studio.Engine().Spec()
	if sp == nil {
		return false
	}
	ns, ok := sp.Nodes[m.topo.criticGateID]
	if !ok {
		return false
	}
	b, _ := ns.Params["open"].(bool)
	return b
}

// ExportArtifacts writes <prefix>.glyph.json, <prefix>.ans, and <prefix>.png to disk.
func (m *Model) ExportArtifacts() (glyphPath, ansPath, pngPath string, err error) {
	prefix := m.exportPrefix
	if prefix == "" {
		prefix = m.topo.patchName
		if prefix == "" {
			prefix = "glyphpad-export"
		}
	}
	ansiOut := m.activeTTYString()
	imgOut := m.buildStageImage()
	if strings.TrimSpace(m.currentPreset.Canvas) == "" && ansiOut == "" && imgOut == nil {
		return "", "", "", fmt.Errorf("nothing drawn yet to export")
	}

	var written []string
	if strings.TrimSpace(m.currentPreset.Canvas) != "" {
		glyphPath = glyphdoc.GlyphFilename(prefix)
		if sErr := glyphdoc.SavePreset(glyphPath, m.currentPreset); sErr != nil {
			return "", "", "", sErr
		}
		written = append(written, glyphPath)
	}
	if ansiOut != "" {
		ansPath = prefix + ".ans"
		if wErr := os.WriteFile(ansPath, []byte(ansiOut+"\n"), 0o644); wErr != nil {
			return glyphPath, "", "", wErr
		}
		written = append(written, ansPath)
	}
	if imgOut != nil {
		pngBytes, eErr := glyphdoc.EncodePNG(imgOut)
		if eErr != nil {
			return glyphPath, ansPath, "", eErr
		}
		pngPath = prefix + ".png"
		if wErr := os.WriteFile(pngPath, pngBytes, 0o644); wErr != nil {
			return glyphPath, ansPath, "", wErr
		}
		written = append(written, pngPath)
	}
	summary := strings.Join(written, " ")
	m.appendActivity("💾 Exported " + summary)
	m.statusNotice = "Exported " + summary
	return glyphPath, ansPath, pngPath, nil
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case expTapWakeMsg:
		return m, tea.Batch(m.DrainEvents(), m.waitNextTapEvent())

	case stepReplayTickMsg:
		if !m.stepRunning || ev.epoch != m.replayEpoch || m.inStudio {
			return m, nil
		}
		total := m.docMeta.Metadata.CommandCount
		if total <= 0 || m.stepCursor < 0 {
			m.stepRunning = false
			return m, nil
		}
		next := m.stepCursor + 1
		if next >= total {
			m.stepRunning = false
			m.SetStep(-1)
			return m, nil
		}
		m.SetStep(next)
		return m, m.scheduleStepTick()

	case tea.WindowSizeMsg:
		m.cols = max(24, ev.Width)
		m.rows = max(8, ev.Height)
		if m.inStudio {
			_, cmd := m.studio.Update(ev)
			return m, cmd
		}
		return m, tea.Batch(m.ctr.Resize(m.cols, m.rows), tea.Raw("\x1b[16t"))

	case tea.KeyPressMsg:
		k := ev.String()
		if k == "ctrl+g" {
			return m, m.ToggleStudio()
		}
		if m.inStudio {
			_, cmd := m.studio.Update(ev)
			return m, cmd
		}
		return m, m.handleExperienceKey(ev)

	case tea.MouseMsg:
		if m.inStudio {
			_, cmd := m.studio.Update(ev)
			return m, cmd
		}
		return m, m.handleExperienceMouse(ev)
	}

	var cmds []tea.Cmd
	if _, scmd := m.studio.Update(msg); scmd != nil {
		cmds = append(cmds, scmd)
	}
	if _, ccmd := m.ctr.Update(msg); ccmd != nil {
		cmds = append(cmds, ccmd)
	}
	if dcmd := m.DrainEvents(); dcmd != nil {
		cmds = append(cmds, dcmd)
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) handleExperienceKey(ev tea.KeyPressMsg) tea.Cmd {
	k := ev.String()
	if k == "ctrl+c" {
		return m.quitAll(ev)
	}
	if m.showHelp {
		switch k {
		case "esc", "?", "f1", "q", "enter", " ":
			return m.ToggleHelp()
		}
		return nil
	}
	if m.fullscreen && k == "esc" {
		return m.ToggleFullscreen()
	}

	switch k {
	case "f1":
		return m.ToggleHelp()
	case "f2", "ctrl+t":
		return m.SetViewMode((m.viewMode + 1) % 4)
	case "ctrl+f":
		if !m.promptSlot.Focused() || len(m.promptSlot.Value()) == 0 {
			return m.ToggleFullscreen()
		}
	case "tab":
		if m.fullscreen {
			return m.ToggleFullscreen()
		}
		if m.promptSlot.Focused() {
			m.promptSlot.Blur()
			m.focusInspector = true
			m.statusNotice = "Stepper & FX mode — ←/→ or b/f step ops, g replay, x FX, [/] presets, Tab prompt"
			return nil
		}
		m.focusInspector = false
		m.ctr.SetFocus("prompt-input")
		m.statusNotice = "Prompt focused — describe glyph art or type /preset, /fx, /step"
		return m.promptSlot.Focus()
	case "ctrl+z":
		m.UndoDoc()
		return nil
	case "ctrl+y":
		m.RedoDoc()
		return nil
	case "f3", "alt+k":
		return m.ToggleCriticGate()
	case "ctrl+k":
		if !m.promptSlot.Focused() {
			return m.ToggleCriticGate()
		}
	case "ctrl+e":
		if _, _, _, err := m.ExportArtifacts(); err != nil {
			m.statusNotice = "Export: " + err.Error()
		}
		return nil
	case "ctrl+s":
		if err := m.studio.SaveSpec(); err != nil {
			m.statusNotice = "Save patch failed: " + err.Error()
		} else {
			m.statusNotice = "Saved Nebula YAML patch"
		}
		return nil
	}

	if m.ctr.FocusedSlot() == "prompt-input" && m.promptSlot.Focused() && !m.focusInspector {
		switch k {
		case "esc":
			m.promptSlot.Blur()
			m.focusInspector = true
			m.statusNotice = "Stepper & FX mode — b/f step strokes, g replay, x cell FX, / prompt"
			return nil
		case "enter":
			return m.SubmitPrompt(m.promptSlot.Value())
		case "up":
			m.stepHistory(-1)
			return nil
		case "down":
			m.stepHistory(1)
			return nil
		case "?":
			if m.promptSlot.Value() == "" {
				return m.ToggleHelp()
			}
		}
		_, cmd := m.ctr.Update(ev)
		return cmd
	}

	// Stepper / Command mode when prompt input is blurred.
	switch k {
	case "q":
		return m.quitAll(ev)
	case "?":
		return m.ToggleHelp()
	case "/", "i", "enter":
		if m.fullscreen {
			_ = m.ToggleFullscreen()
		}
		m.focusInspector = false
		m.ctr.SetFocus("prompt-input")
		m.statusNotice = "Editing prompt — press Enter to draw"
		return m.promptSlot.Focus()
	case "1":
		return m.SetViewMode(ViewCanvas)
	case "2":
		return m.SetViewMode(ViewRaster)
	case "3":
		return m.SetViewMode(ViewSource)
	case "4":
		return m.SetViewMode(ViewSplit)
	case "b", "left", "h":
		m.StepBy(-1)
		return nil
	case "f", "right", "l":
		m.StepBy(1)
		return nil
	case "0":
		m.stepRunning = false
		m.SetStep(-1)
		return nil
	case "g":
		return m.StartStepReplay()
	case " ", "space":
		if len(m.topo.playGateIDs) > 0 {
			m.SetPlaying(!m.playing)
			return nil
		}
		return m.StartStepReplay()
	case "x":
		m.CycleFXMode(1)
		return nil
	case "X":
		m.CycleFXMode(-1)
		return nil
	case "[":
		m.CycleStarter(-1)
		return nil
	case "]":
		m.CycleStarter(1)
		return nil
	case "u":
		m.UndoDoc()
		return nil
	case "r":
		m.RedoDoc()
		return nil
	case "c":
		return m.ToggleCriticGate()
	case "e":
		if _, _, _, err := m.ExportArtifacts(); err != nil {
			m.statusNotice = "Export: " + err.Error()
		}
		return nil
	case "j", "down":
		m.scrollActiveText(2)
		return nil
	case "k", "up":
		m.scrollActiveText(-2)
		return nil
	}
	return nil
}

func (m *Model) handleExperienceMouse(msg tea.MouseMsg) tea.Cmd {
	ev := msg.Mouse()
	solved := m.ctr.Solved()

	switch typed := msg.(type) {
	case tea.MouseClickMsg:
		if m.showHelp {
			if hRect, ok := solved.OuterRect(m.helpNodeID); !ok || !hRect.Contains(ev.X, ev.Y) {
				return m.ToggleHelp()
			}
			return nil
		}
		if typed.Button == tea.MouseLeft {
			if !m.fullscreen {
				if tbRect, ok := solved.OuterRect(m.topbarNodeID); ok && tbRect.Contains(ev.X, ev.Y) {
					if len(m.topPills) == 0 {
						if cr, ok := solved.ContentRect(m.topbarNodeID); ok {
							_ = m.renderTopBar(cr)
						}
					}
					for _, p := range m.topPills {
						if ev.X >= p.startCol && ev.X < p.endCol {
							return m.executeTopPill(p.id)
						}
					}
					return nil
				}
				if pRect, ok := solved.OuterRect(m.promptNodeID); ok && pRect.Contains(ev.X, ev.Y) {
					m.focusInspector = false
					m.ctr.SetFocus("prompt-input")
					_, ccmd := m.ctr.Update(msg)
					return tea.Batch(m.promptSlot.Focus(), ccmd)
				}
				if iRect, ok := solved.OuterRect(m.inspectorNodeID); ok && iRect.Contains(ev.X, ev.Y) {
					m.promptSlot.Blur()
					m.focusInspector = true
					return nil
				}
			}
			m.promptSlot.Blur()

			if m.viewMode == ViewCanvas || m.viewMode == ViewSplit {
				if cRect, ok := solved.ContentRect(m.canvasNodeID); ok && cRect.Contains(ev.X, ev.Y) {
					gx := ev.X - m.canvasOriginX
					gy := ev.Y - m.canvasOriginY
					w := max(1, m.docMeta.Metadata.Width)
					h := max(1, m.docMeta.Metadata.Height)
					if gx >= 0 && gx < w && gy >= 0 && gy < h {
						m.hoverCellX = gx
						m.hoverCellY = gy
						m.statusNotice = fmt.Sprintf("Cell cursor: (X=%d, Y=%d)", gx, gy)
					}
					return nil
				}
			}
		}

	case tea.MouseWheelMsg:
		if !m.fullscreen {
			if iRect, ok := solved.OuterRect(m.inspectorNodeID); ok && iRect.Contains(ev.X, ev.Y) {
				switch typed.Button {
				case tea.MouseWheelUp:
					m.StepBy(1)
				case tea.MouseWheelDown:
					m.StepBy(-1)
				}
				return nil
			}
		}
		delta := 0
		switch typed.Button {
		case tea.MouseWheelDown:
			delta = 3
		case tea.MouseWheelUp:
			delta = -3
		}
		if delta != 0 {
			if sRect, ok := solved.OuterRect(m.sourceNodeID); ok && sRect.Contains(ev.X, ev.Y) {
				m.sourceScrl = max(0, m.sourceScrl+delta)
				m.ctr.SetScroll("glyph-source", 0, m.sourceScrl)
				return nil
			}
			if aRect, ok := solved.OuterRect(m.streamNodeID); ok && aRect.Contains(ev.X, ev.Y) {
				m.autoScroll = delta > 0
				m.streamScrl = max(0, m.streamScrl+delta)
				return nil
			}
		}
	}

	_, cmd := m.ctr.Update(msg)
	return cmd
}

func (m *Model) executeTopPill(id string) tea.Cmd {
	switch id {
	case "canvas":
		return m.SetViewMode(ViewCanvas)
	case "bitmap":
		return m.SetViewMode(ViewRaster)
	case "ops":
		return m.SetViewMode(ViewSource)
	case "split":
		return m.SetViewMode(ViewSplit)
	case "replay":
		return m.StartStepReplay()
	case "fx":
		m.CycleFXMode(1)
	case "starter":
		m.CycleStarter(1)
	case "undo":
		m.UndoDoc()
	case "redo":
		m.RedoDoc()
	case "critique":
		return m.ToggleCriticGate()
	case "export":
		if _, _, _, err := m.ExportArtifacts(); err != nil {
			m.statusNotice = "Export: " + err.Error()
		}
	case "studio":
		return m.ToggleStudio()
	case "help":
		return m.ToggleHelp()
	}
	return nil
}

func (m *Model) scrollActiveText(delta int) {
	if m.viewMode == ViewSource || m.viewMode == ViewSplit {
		m.sourceScrl = max(0, m.sourceScrl+delta)
		m.ctr.SetScroll("glyph-source", 0, m.sourceScrl)
		return
	}
	m.autoScroll = false
	m.streamScrl = max(0, m.streamScrl+delta)
}

func (m *Model) stepHistory(dir int) {
	if len(m.promptHistory) == 0 {
		return
	}
	if m.historyIdx < 0 {
		if dir > 0 {
			return
		}
		m.historyIdx = len(m.promptHistory) - 1
	} else {
		m.historyIdx += dir
		if m.historyIdx < 0 {
			m.historyIdx = 0
		} else if m.historyIdx >= len(m.promptHistory) {
			m.historyIdx = -1
			m.promptSlot.SetValue("")
			return
		}
	}
	m.promptSlot.SetValue(m.promptHistory[m.historyIdx])
}

func (m *Model) quitAll(ev tea.KeyPressMsg) tea.Cmd {
	vpClose := m.viewportSlot.Close()
	ctrlC := ev
	if ev.String() != "ctrl+c" {
		ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	_, scmd := m.studio.Update(ctrlC)
	return tea.Batch(vpClose, scmd)
}

// View implements tea.Model.
func (m *Model) View() tea.View {
	if m.inStudio {
		return m.studio.View()
	}
	v := m.ctr.View()
	v.ReportFocus = true
	return v
}

func (m *Model) renderTopBar(r term.CellRect) string {
	w := max(1, r.Width)
	brand := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#020617")).
		Background(lipgloss.Color("#34D399")).
		Padding(0, 1).
		Render("GLYPHPAD")

	type pillSpec struct {
		id     string
		label  string
		active bool
	}
	pills := []pillSpec{
		{id: "canvas", label: "1:Canvas", active: m.viewMode == ViewCanvas},
		{id: "bitmap", label: "2:Bitmap", active: m.viewMode == ViewRaster},
		{id: "ops", label: "3:Ops", active: m.viewMode == ViewSource},
		{id: "split", label: "4:Split", active: m.viewMode == ViewSplit},
		{id: "replay", label: "▶Replay", active: m.stepRunning},
		{id: "fx", label: "✨FX:" + strings.ToLower(m.activeFXBadge), active: m.fxModeIdx > 0 || len(m.topo.fxNodeIDs) > 0},
		{id: "starter", label: "✦Preset"},
		{id: "undo", label: fmt.Sprintf("↶Undo(%d)", m.docMeta.UndoDepth)},
		{id: "redo", label: "↷Redo"},
	}
	if m.topo.criticGateID != "" {
		open := m.isCriticGateOpen()
		lbl := "👁Critic:OFF"
		if open {
			lbl = "👁Critic:ON"
		}
		pills = append(pills, pillSpec{id: "critique", label: lbl, active: open})
	}
	pills = append(pills,
		pillSpec{id: "export", label: "💾Export"},
		pillSpec{id: "studio", label: "🎛Patchbay ^G"},
		pillSpec{id: "help", label: "?Help", active: m.showHelp},
	)

	curCol := ansi.StringWidth(brand)
	m.topPills = m.topPills[:0]
	parts := []string{brand}
	bgStyle := lipgloss.NewStyle().Background(lipgloss.Color("#020617"))

	for _, p := range pills {
		txt := " " + p.label + " "
		pw := ansi.StringWidth(txt)
		if curCol+1+pw > w {
			break
		}
		bg := "#1E293B"
		fg := "#CBD5E1"
		bold := false
		if p.active {
			bg = "#047857"
			fg = "#F8FAFC"
			bold = true
		}
		pill := lipgloss.NewStyle().Bold(bold).Foreground(lipgloss.Color(fg)).Background(lipgloss.Color(bg)).Render(txt)
		parts = append(parts, bgStyle.Render(" "), pill)
		curCol++
		m.topPills = append(m.topPills, topPill{
			id:       p.id,
			startCol: r.X + curCol,
			endCol:   r.X + curCol + pw,
		})
		curCol += pw
	}

	if rem := w - curCol; rem > 8 {
		meta := fmt.Sprintf("  %s · %s", m.topo.patchName, m.topo.modelSummary)
		meta = ansi.Truncate(meta, rem, "…")
		parts = append(parts, lipgloss.NewStyle().
			Foreground(lipgloss.Color("#94A3B8")).
			Background(lipgloss.Color("#020617")).
			Render(meta))
	}

	row := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	return lipgloss.NewStyle().Width(w).MaxWidth(w).Background(lipgloss.Color("#020617")).Render(ansi.Truncate(row, w, ""))
}

func (m *Model) renderGlyphCanvasSlot(r term.CellRect) string {
	w := max(1, r.Width)
	h := max(1, r.Height)
	ansiArt := m.activeTTYString()
	if strings.TrimSpace(ansiArt) == "" {
		msg := "Ready — describe Unicode/Braille art below or press ] for starters"
		if m.viewportSlot.busyLabel != "" {
			msg = "⟳ " + m.viewportSlot.busyLabel
		}
		return centerMutedMessage(w, h, msg)
	}

	artLines := strings.Split(strings.TrimRight(ansiArt, "\n"), "\n")
	artW := 0
	for _, ln := range artLines {
		artW = max(artW, ansi.StringWidth(ln))
	}
	artH := len(artLines)

	padLeft := max(0, (w-artW)/2)
	padTop := max(0, (h-artH)/2)
	m.canvasOriginX = r.X + padLeft
	m.canvasOriginY = r.Y + padTop

	leftPadStr := strings.Repeat(" ", padLeft)
	rows := make([]string, h)
	for rowIdx := range h {
		artIdx := rowIdx - padTop
		if artIdx < 0 || artIdx >= artH {
			continue
		}
		ln := artLines[artIdx]
		if padLeft+ansi.StringWidth(ln) > w {
			ln = ansi.Truncate(ln, max(1, w-padLeft), "")
		}
		rows[rowIdx] = leftPadStr + ln
	}
	return strings.Join(rows, "\n")
}

func (m *Model) renderInspectorSlot(r term.CellRect) string {
	w := max(12, r.Width)
	hdrColor := "#34D399"
	if m.focusInspector {
		hdrColor = "#6EE7B7"
	}
	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(hdrColor)).Render("GLYPH STEPPER & INFO")

	meta := m.docMeta.Metadata
	totalOps := meta.CommandCount
	stepLabel := fmt.Sprintf("LIVE (%d/%d ops)", totalOps, totalOps)
	frac := 1.0
	if m.stepCursor >= 0 && totalOps > 0 {
		stepLabel = fmt.Sprintf("STEP %d / %d", m.stepCursor, totalOps)
		frac = float64(m.stepCursor) / float64(totalOps)
	}

	barWidth := max(8, w-4)
	filled := int(math.Round(frac * float64(barWidth)))
	filled = min(barWidth, max(0, filled))
	bar := lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Render(strings.Repeat("━", filled)) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")).Render(strings.Repeat("─", max(0, barWidth-filled)))

	lblStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC"))
	descStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))

	lines := []string{
		hdr,
		fmt.Sprintf("%s %s", lblStyle.Render("Canvas:"), valStyle.Render(fmt.Sprintf("%d×%d · %d active cells", meta.Width, meta.Height, meta.ActiveCells))),
		fmt.Sprintf("%s %s", lblStyle.Render("Stroke:"), valStyle.Render(stepLabel)),
		"  " + bar,
		lblStyle.Render("  [b/←] Back · [f/→] Step · [g] Replay · [x] FX"),
	}
	if strings.TrimSpace(meta.Description) != "" {
		lines = append(lines, "")
		for _, dl := range wrapPlainLines("“"+strings.TrimSpace(meta.Description)+"”", w) {
			lines = append(lines, descStyle.Render(dl))
		}
	}
	if m.hoverCellX >= 0 && m.hoverCellY >= 0 {
		lines = append(lines, lblStyle.Render(fmt.Sprintf("Cursor: (X=%d, Y=%d)", m.hoverCellX, m.hoverCellY)))
	}
	if len(lines) > max(2, r.Height) {
		lines = lines[:max(2, r.Height)]
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderGlyphSourceSlot(r term.CellRect) string {
	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399")).Render("GLYPH DRAWING OPS")
	if strings.TrimSpace(m.currentScript) == "" {
		muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("No glyph commands yet — press Enter in the prompt bar.")
		return hdr + "\n" + muted
	}
	rawLines := strings.Split(strings.TrimRight(m.currentScript, "\n"), "\n")
	meta := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).
		Render(fmt.Sprintf(" · %d ops · %dx%d", len(rawLines), m.docMeta.Metadata.Width, m.docMeta.Metadata.Height))

	numStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#475569"))
	curMark := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399"))
	opStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8"))
	argStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))

	out := make([]string, 0, len(rawLines)+1)
	out = append(out, hdr+meta)
	for i, line := range rawLines {
		active := m.stepCursor < 0 || i < m.stepCursor
		marker := " "
		if m.stepCursor >= 0 && i == m.stepCursor-1 {
			marker = curMark.Render("▸")
		}
		if !active {
			out = append(out, fmt.Sprintf("%s%s %s", marker, numStyle.Render(fmt.Sprintf("%3d│", i+1)), dimStyle.Render(line)))
			continue
		}
		trimmed := strings.TrimSpace(line)
		spIdx := strings.IndexAny(trimmed, " \t")
		var styled string
		if spIdx < 0 {
			styled = opStyle.Render(trimmed)
		} else {
			styled = opStyle.Render(trimmed[:spIdx]) + argStyle.Render(trimmed[spIdx:])
		}
		out = append(out, fmt.Sprintf("%s%s %s", marker, numStyle.Render(fmt.Sprintf("%3d│", i+1)), styled))
	}
	return strings.Join(out, "\n")
}

func (m *Model) renderStreamSlot(r term.CellRect) string {
	w := max(8, r.Width)
	h := max(2, r.Height)

	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("GLYPH GRAPH & AGENT STREAM")
	var all []string

	for _, line := range m.activityLog {
		for _, wrapped := range wrapPlainLines(line, w) {
			all = append(all, styleActivityLine(wrapped))
		}
	}

	keys := make([]string, 0, len(m.liveStreams))
	for k := range m.liveStreams {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	streamStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#FDE68A"))
	for _, k := range keys {
		buf := strings.TrimSpace(m.liveStreams[k])
		if buf == "" {
			continue
		}
		all = append(all, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399")).Render("⟳ "+k+" streaming:"))
		for _, ln := range wrapPlainLines(buf, w) {
			all = append(all, streamStyle.Render(ln))
		}
	}

	if len(all) == 0 {
		all = append(all, lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("Waiting for prompt…"))
	}

	bodyCap := max(1, h-1)
	start := 0
	if m.autoScroll {
		if len(all) > bodyCap {
			start = len(all) - bodyCap
		}
		m.streamScrl = start
	} else {
		start = min(max(0, m.streamScrl), max(0, len(all)-bodyCap))
	}
	visible := all[start:min(len(all), start+bodyCap)]
	return hdr + "\n" + strings.Join(visible, "\n")
}

func (m *Model) renderFooterSlot(r term.CellRect) string {
	w := max(1, r.Width)
	keyStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	okStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80"))

	shortcuts := fmt.Sprintf("%s Step/FX · %s View · %s Full · %s Export · %s Patchbay",
		keyStyle.Render("Tab"),
		keyStyle.Render("F2"),
		keyStyle.Render("^F"),
		keyStyle.Render("^E"),
		keyStyle.Render("^G"),
	)
	if m.statusNotice != "" {
		right := okStyle.Render("│ " + m.statusNotice)
		if ansi.StringWidth(shortcuts)+1+ansi.StringWidth(right) <= w {
			pad := strings.Repeat(" ", max(1, w-ansi.StringWidth(shortcuts)-ansi.StringWidth(right)))
			return shortcuts + pad + right
		}
	}
	return ansi.Truncate(muted.Render(shortcuts), w, "…")
}

func (m *Model) renderHelpModalSlot(r term.CellRect) string {
	w := max(20, r.Width)
	h := max(8, r.Height)

	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#34D399")).Render("GLYPHPAD EXPERIENCE — QUICK HELP")
	sub := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render("Powered by Nebula + Unicode/Braille DSL + tuiffects + ntlayout (Esc or ? to close)")
	k := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC"))
	d := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))

	lines := []string{
		title,
		sub,
		"",
		k.Render("Stroke-by-Stroke Debugger & Cell FX"),
		d.Render("  Tab                  Toggle between Prompt Bar and Stepper/FX Mode"),
		d.Render("  b / f or ← / →       Step backward / forward one drawing op (0 resets to LIVE)"),
		d.Render("  g                    Animate stroke-by-stroke construction replay"),
		d.Render("  x / X                Cycle cell shaders: decrypt, scattered, waves, matrix-rain, neon-pulse…"),
		d.Render("  [ / ]                Cycle built-in starter artworks"),
		"",
		k.Render("Slash Commands (in Prompt Bar)"),
		d.Render("  /preset <name>       Load solar-orrery, cyber-owl, synth-citadel, circuit-mandala"),
		d.Render("  /fx <mode>           Set cell shader   │   /step <n|live>   │   /replay"),
		d.Render("  /save <file>         Save .glyph.json/.glyph  │  /load <file> Load preset"),
		"",
		k.Render("Views, Spatial Vision Critic & Patchbay"),
		d.Render("  F2 / Ctrl+T          Cycle stage: [1:Canvas] → [2:Bitmap+Rulers] → [3:Ops] → [4:Split]"),
		d.Render("  Ctrl+K / Ctrl+U      Clear prompt input line  │  F3 / Alt+K: Spatial Critic Gate"),
		d.Render("  Ctrl+F / Ctrl+E      Toggle Fullscreen canvas │ Export .glyph.json/.ans/.png"),
	}

	return lipgloss.NewStyle().
		Width(w).
		Height(h).
		MaxWidth(w).
		MaxHeight(h).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#34D399")).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

func (m *Model) appendActivity(line string) {
	m.activityLog = append(m.activityLog, line)
	if len(m.activityLog) > 160 {
		m.activityLog = m.activityLog[len(m.activityLog)-160:]
	}
	m.autoScroll = true
}

func inspectGraphTopology(sp *nodegraph.Spec) graphTopology {
	var t graphTopology
	if sp == nil {
		t.patchName = "glyphpad"
		t.modelSummary = "offline"
		return t
	}
	t.patchName = sp.Name
	if t.patchName == "" {
		t.patchName = "glyphpad"
	}

	var coderLabels []string
	var surfaceFeeders []string
	timerIDs := make(map[string]bool)

	for _, id := range sp.SortedNodeIDs() {
		ns := sp.Nodes[id]
		switch ns.Type {
		case svgnodes.PromptSourceID:
			if t.promptNodeID == "" {
				t.promptNodeID = id
			}
		case nebulanodes.TimerSourceID:
			timerIDs[id] = true
		case nodes.GlyphDocID:
			t.docNodeIDs = append(t.docNodeIDs, id)
		case nodes.GlyphFXID:
			t.fxNodeIDs = append(t.fxNodeIDs, id)
		case nodes.GlyphCoderID:
			t.coderIDs = append(t.coderIDs, id)
			prov, _ := ns.Params["provider"].(string)
			mod, _ := ns.Params["model"].(string)
			if prov != "" && mod != "" {
				coderLabels = append(coderLabels, prov+"/"+mod)
			} else if mod != "" {
				coderLabels = append(coderLabels, mod)
			}
		case svgnodes.VisionCriticID:
			t.visionIDs = append(t.visionIDs, id)
		}
	}

	for _, e := range sp.Edges {
		if timerIDs[e.From.Node] {
			if dst, ok := sp.Nodes[e.To.Node]; ok && dst.Type == svgnodes.GateID {
				if !slices.Contains(t.playGateIDs, e.To.Node) {
					t.playGateIDs = append(t.playGateIDs, e.To.Node)
				}
			}
		}
		if dst, ok := sp.Nodes[e.To.Node]; ok && dst.Type.Namespace == nodegraph.NamespaceSurface {
			if !slices.Contains(surfaceFeeders, e.From.Node) {
				surfaceFeeders = append(surfaceFeeders, e.From.Node)
			}
		}
		if slices.Contains(t.visionIDs, e.To.Node) {
			if src, ok := sp.Nodes[e.From.Node]; ok && src.Type == svgnodes.GateID {
				t.criticGateID = e.From.Node
			}
		}
	}

	if len(t.fxNodeIDs) > 0 {
		t.ttySourceIDs = append([]string(nil), t.fxNodeIDs...)
	} else {
		t.ttySourceIDs = append([]string(nil), t.docNodeIDs...)
	}
	t.stageImageIDs = surfaceFeeders

	if len(coderLabels) > 0 {
		t.modelSummary = strings.Join(coderLabels, " vs ")
	} else {
		t.modelSummary = "live patch"
	}
	return t
}

func initialPromptFromSpec(sp *nodegraph.Spec, promptNodeID string) string {
	if sp == nil || promptNodeID == "" {
		return ""
	}
	ns, ok := sp.Nodes[promptNodeID]
	if !ok {
		return ""
	}
	if emit, hasEmit := ns.Params["emit_initial"].(bool); hasEmit && !emit {
		return ""
	}
	s, _ := ns.Params["prompt"].(string)
	return s
}

func wrapPlainLines(text string, width int) []string {
	width = max(8, width)
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, "\r")
		if ansi.StringWidth(line) <= width {
			out = append(out, line)
			continue
		}
		wrapped := ansi.Wordwrap(line, width, "")
		for _, wl := range strings.Split(wrapped, "\n") {
			if ansi.StringWidth(wl) > width {
				out = append(out, strings.Split(ansi.Hardwrap(wl, width, true), "\n")...)
				continue
			}
			out = append(out, wl)
		}
	}
	return out
}

func styleActivityLine(line string) string {
	switch {
	case strings.HasPrefix(line, "✓"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80")).Render(line)
	case strings.HasPrefix(line, "⚠"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).Render(line)
	case strings.HasPrefix(line, "👁") || strings.HasPrefix(line, "✦"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399")).Render(line)
	case strings.HasPrefix(line, "💾"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8")).Render(line)
	case strings.HasPrefix(line, "▸"):
		return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC")).Render(line)
	default:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Render(line)
	}
}

func composeSideBySide(frames []*image.RGBA) *image.RGBA {
	const dividerPx = 4
	totalW := (len(frames) - 1) * dividerPx
	maxH := 1
	for _, f := range frames {
		b := f.Bounds()
		totalW += b.Dx()
		maxH = max(maxH, b.Dy())
	}
	dst := image.NewRGBA(image.Rect(0, 0, max(1, totalW), maxH))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.NRGBA{R: 30, G: 41, B: 59, A: 255}}, image.Point{}, draw.Src)

	x := 0
	for _, f := range frames {
		b := f.Bounds()
		y := (maxH - b.Dy()) / 2
		r := image.Rect(x, y, x+b.Dx(), y+b.Dy())
		draw.Draw(dst, r, f, b.Min, draw.Src)
		x += b.Dx() + dividerPx
	}
	return dst
}
