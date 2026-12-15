// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package app implements the interactive ntlayout-driven TripPad Experience Mode
// layered over a live Nebula Engine (with real-time WebGPU WGSL shader synthesis,
// 16 live parameter sliders, mouse uniform/3D stage routing, 2x2 temporal motion
// contact sheets, slash commands, and .trip.json/WGSL/PNG export) paired with
// instant Ctrl+G switching into the Nebula Studio patchbay.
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
	svgnodes "nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/trippad/nodes"
	"nimbleterminal.dev/nebula-apps/trippad/tripdoc"
	nebulanodes "nimbleterminal.dev/nebula/nodes"
	"nimbleterminal.dev/nebula/studio"
	"nimbleterminal.dev/ntlayout"
	"nimbleterminal.dev/ntlayout/spec"
	"nimbleterminal.dev/ntlayout/term"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

//go:embed experience.ntlayout.json
var experienceLayoutJSON []byte

const stageSettleDelay = 150 * time.Millisecond

// ViewMode selects how the main stage presents the live WGSL shader.
type ViewMode uint8

const (
	// ViewLive shows the live WebGPU shader viewport (or 3D diorama / multi-pass bloom) full-stage.
	ViewLive ViewMode = iota
	// ViewMotion shows the 2x2 temporal motion contact sheet (T=0.0s..2.6s + % motion).
	ViewMotion
	// ViewSource shows the active WGSL shader body + @param metadata full-stage.
	ViewSource
	// ViewSplit shows the live shader viewport and WGSL source side-by-side.
	ViewSplit
)

// String returns a human-readable label for v.
func (v ViewMode) String() string {
	switch v {
	case ViewMotion:
		return "Motion"
	case ViewSource:
		return "WGSL"
	case ViewSplit:
		return "Split"
	default:
		return "Live"
	}
}

// Config configures an interactive TripPad Experience + Studio session.
type Config struct {
	Studio       *studio.Model
	StartStudio  bool
	ExportPrefix string
	Gallery      *tripdoc.GalleryStore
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

type stageCamSettleMsg struct {
	epoch uint64
}

type topPill struct {
	id       string
	startCol int
	endCol   int
}

type sliderRowHit struct {
	paramIdx int
	rowY     int
	barStart int
	barEnd   int
}

type graphTopology struct {
	patchName     string
	modelSummary  string
	promptNodeID  string
	docNodeIDs    []string
	playGateIDs   []string
	shaderIDs     []string
	stageImageIDs []string
	sheetNodeIDs  []string
	cameraNodeIDs []string
	coderIDs      []string
	visionIDs     []string
	criticGateID  string
}

// Model is the root Bubble Tea v2 model combining TripPad's ntlayout Experience
// UI with live Ctrl+G switching into Nebula Studio.
type Model struct {
	ctx          context.Context
	studio       *studio.Model
	inStudio     bool
	exportPrefix string
	gallery      *tripdoc.GalleryStore
	startTime    time.Time

	ctr             *term.Container
	viewportSlot    *viewportSlotModel
	promptSlot      *promptSlotModel
	shellNodeID     ntlayout.NodeID
	topbarNodeID    ntlayout.NodeID
	workspaceNodeID ntlayout.NodeID
	stageNodeID     ntlayout.NodeID
	imageNodeID     ntlayout.NodeID
	sourceNodeID    ntlayout.NodeID
	sidebarNodeID   ntlayout.NodeID
	controlsNodeID  ntlayout.NodeID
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

	cols          int
	rows          int
	viewMode      ViewMode
	fullscreen    bool
	showHelp      bool
	focusControls bool
	topPills      []topPill
	sliderHits    []sliderRowHit
	selectedParam int
	draggingParam int
	sourceScrl    int
	streamScrl    int
	autoScroll    bool

	pump          *expTapPump
	topo          graphTopology
	lastReloadSeq uint64

	playing       bool
	pausedTime    float32
	currentPreset tripdoc.Preset
	currentWGSL   string
	docMeta       nodes.TripDocMetaPayload
	lastLoggedRv  uint64
	lastSavedRv   uint64
	motionPct     float64
	renderBadge   string
	framesByNode  map[string]*image.RGBA
	sheetImg      *image.RGBA
	compositeImg  *image.RGBA
	starterIdx    int

	// Mouse XY uniform + optional 3D diorama camera state
	shaderMouse  [4]float32
	mouseDown    bool
	camYaw       float64
	camPitch     float64
	camZoom      float64
	camPanX      float64
	camPanY      float64
	dragging3D   bool
	panDrag3D    bool
	lastDragX    int
	lastDragY    int
	lastStageClk time.Time
	settleEpoch  uint64

	activityLog   []string
	liveStreams   map[string]string
	activeWorkers map[string]bool
	promptHistory []string
	historyIdx    int
	statusNotice  string
}

// New constructs a new TripPad Experience + Studio root Model.
func New(ctx context.Context, cfg Config) (*Model, error) {
	if cfg.Studio == nil {
		return nil, fmt.Errorf("trippad/app: Studio model is required")
	}
	doc, err := spec.ParseJSON(experienceLayoutJSON)
	if err != nil {
		return nil, fmt.Errorf("trippad/app: parse layout spec: %w", err)
	}
	ctr, err := term.NewContainerFromSpec(doc, term.DefaultUnitPolicy())
	if err != nil {
		return nil, fmt.Errorf("trippad/app: build layout container: %w", err)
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

	badge := "WGSL·GPU"
	if len(topo.cameraNodeIDs) > 0 {
		badge = "3D·WGSL"
	} else if len(topo.shaderIDs) > 1 {
		badge = "2-PASS·WGSL"
	}

	m := &Model{
		ctx:           ctx,
		studio:        cfg.Studio,
		inStudio:      cfg.StartStudio,
		exportPrefix:  strings.TrimSpace(cfg.ExportPrefix),
		gallery:       cfg.Gallery,
		startTime:     time.Now(),
		ctr:           ctr,
		viewportSlot:  vpSlot,
		promptSlot:    prSlot,
		singleColsTpl: singleTpl,
		splitColsTpl:  splitTpl,
		fullRowsTpl:   fullRowsTpl,
		cols:          cols,
		rows:          rows,
		viewMode:      ViewLive,
		autoScroll:    true,
		draggingParam: -1,
		pump:          newExpTapPump(),
		topo:          topo,
		playing:       true,
		renderBadge:   badge,
		framesByNode:  make(map[string]*image.RGBA),
		camYaw:        28.0,
		camPitch:      22.0,
		camZoom:       1.0,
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
		case "trip-image":
			m.imageNodeID = id
		case "trip-source":
			m.sourceNodeID = id
		case "sidebar":
			m.sidebarNodeID = id
			m.origSidebarStyle = tree.BaseStyle(id)
		case "controls":
			m.controlsNodeID = id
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

	ctr.SetSlotModel("trip-image", vpSlot)
	ctr.SetSlotModel("prompt-input", prSlot)
	ctr.SetSlotRenderer("topbar", m.renderTopBar)
	ctr.SetSlotRenderer("trip-source", m.renderShaderSourceSlot)
	ctr.SetSlotRenderer("param-controls", m.renderControlsSlot)
	ctr.SetSlotRenderer("agent-stream", m.renderStreamSlot)
	ctr.SetSlotRenderer("footer", m.renderFooterSlot)
	ctr.SetSlotRenderer("help-overlay", m.renderHelpModalSlot)
	ctr.SetFocus("prompt-input")

	m.syncBorderStyle()
	_ = ctr.Resize(cols, rows)

	if !m.inStudio {
		m.installExperienceTap()
	} else {
		m.studio.SetStatusBanner("Patchbay Mode · Live WGSL + Sliders · Ctrl+G returns to TripPad")
	}
	return m, nil
}

// InStudio reports whether the UI is currently showing the Nebula Studio patchbay.
func (m *Model) InStudio() bool { return m.inStudio }

// ActiveViewMode returns the active stage ViewMode in Experience Mode.
func (m *Model) ActiveViewMode() ViewMode { return m.viewMode }

// Fullscreen reports whether the stage is currently expanded fullscreen (Ctrl+F).
func (m *Model) Fullscreen() bool { return m.fullscreen }

// Playing reports whether the animation timer gate is currently running.
func (m *Model) Playing() bool { return m.playing }

// HelpVisible reports whether the ? Help modal overlay is visible.
func (m *Model) HelpVisible() bool { return m.showHelp }

// CurrentPreset returns the latest validated .trip.json Preset observed from the graph.
func (m *Model) CurrentPreset() tripdoc.Preset { return m.currentPreset }

// CurrentWGSL returns the latest expanded WGSL source observed from transform/trip-doc@1.
func (m *Model) CurrentWGSL() string { return m.currentWGSL }

// MotionPercent returns the latest 2x2 temporal motion percentage observed from transform/trip-sheet@1.
func (m *Model) MotionPercent() float64 { return m.motionPct }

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

func (m *Model) syncBorderStyle() {
	m.ctr.SetBorderOptions(
		term.BorderRounded,
		lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")),
		!m.showHelp,
	)
}

// SetViewMode switches between Live WGSL, 2x2 Temporal Motion Sheet, WGSL Source, and Split views.
func (m *Model) SetViewMode(mode ViewMode) tea.Cmd {
	m.viewMode = mode
	tree := m.ctr.Tree()

	stageStyle := tree.BaseStyle(m.stageNodeID)
	imgStyle := tree.BaseStyle(m.imageNodeID)
	srcStyle := tree.BaseStyle(m.sourceNodeID)

	switch mode {
	case ViewSource:
		stageStyle.GridTemplateColumns = m.singleColsTpl
		imgStyle.Display = ntlayout.DisplayNone
		srcStyle.Display = ntlayout.DisplayBlock
	case ViewSplit:
		stageStyle.GridTemplateColumns = m.splitColsTpl
		imgStyle.Display = ntlayout.DisplayBlock
		srcStyle.Display = ntlayout.DisplayBlock
	default:
		stageStyle.GridTemplateColumns = m.singleColsTpl
		imgStyle.Display = ntlayout.DisplayBlock
		srcStyle.Display = ntlayout.DisplayNone
	}

	var cmds []tea.Cmd
	if cmd := m.ctr.SetNodeBaseStyle(m.stageNodeID, stageStyle); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if cmd := m.ctr.SetNodeBaseStyle(m.imageNodeID, imgStyle); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if cmd := m.ctr.SetNodeBaseStyle(m.sourceNodeID, srcStyle); cmd != nil {
		cmds = append(cmds, cmd)
	}

	if mode == ViewMotion {
		m.refreshSheetNode()
	}

	m.compositeImg = m.buildStageImage()
	if m.compositeImg != nil {
		if icmd := m.viewportSlot.SetImage(m.compositeImg); icmd != nil {
			cmds = append(cmds, icmd)
		}
	}
	m.statusNotice = "Stage view: " + mode.String()
	return tea.Batch(cmds...)
}

// ToggleFullscreen expands the shader stage across the full terminal (Ctrl+F) or restores chrome.
func (m *Model) ToggleFullscreen() tea.Cmd {
	m.fullscreen = !m.fullscreen
	var cmds []tea.Cmd

	if m.fullscreen {
		m.promptSlot.Blur()
		m.focusControls = false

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
		m.statusNotice = "Fullscreen stage — press Ctrl+F or Esc to restore controls"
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
	m.statusNotice = "Restored TripPad workspace"
	return tea.Batch(cmds...)
}

// TogglePlayPause toggles the live animation clock valve (`play_gate.open`).
func (m *Model) TogglePlayPause() {
	m.SetPlaying(!m.playing)
}

// SetPlaying opens or closes all `play_gate` nodes in the active patch.
func (m *Model) SetPlaying(play bool) {
	m.playing = play
	eng := m.studio.Engine()
	if eng == nil {
		return
	}
	for _, gid := range m.topo.playGateIDs {
		_ = eng.SendInput(m.ctx, gid, "open", nebula.BoolValue(play))
	}
	if play {
		m.sendControlsCommand(nodes.ControlsCommand{ClearPause: true})
		m.statusNotice = "Animation: ▶ LIVE"
	} else {
		m.pausedTime = float32(time.Since(m.startTime).Seconds())
		pt := m.pausedTime
		m.sendControlsCommand(nodes.ControlsCommand{PausedTime: &pt})
		m.statusNotice = fmt.Sprintf("Animation: ⏸ PAUSED (T=%.2fs)", pt)
	}
}

func (m *Model) sendControlsCommand(cmd nodes.ControlsCommand) {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	raw, err := json.Marshal(cmd)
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
	// When paused, trigger a single shader pass so slider/mouse tweaks render immediately.
	if !m.playing {
		for _, sid := range m.topo.shaderIDs {
			_ = eng.SendInput(m.ctx, sid, "trigger", nebula.BangValue())
		}
	}
}

// SetParamValue updates a named shader slider in real time without recompiling WGSL.
func (m *Model) SetParamValue(name string, v float32) error {
	params := m.activeParams()
	idx := -1
	for i, p := range params {
		if p.Name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("unknown parameter %q", name)
	}
	def := params[idx]
	if def.Step > 0 {
		steps := math.Round(float64(v-def.Min) / float64(def.Step))
		v = def.Min + float32(steps)*def.Step
	}
	v = max(def.Min, min(def.Max, v))
	if m.docMeta.Metadata.Values == nil {
		m.docMeta.Metadata.Values = make(map[string]float32)
	}
	m.docMeta.Metadata.Values[name] = v
	if m.currentPreset.Values == nil {
		m.currentPreset.Values = make(map[string]float32)
	}
	m.currentPreset.Values[name] = v

	m.sendControlsCommand(nodes.ControlsCommand{
		Set: map[string]float32{name: v},
	})
	m.statusNotice = fmt.Sprintf("Param %s = %.3g", name, v)
	return nil
}

// StepSelectedParam increments or decrements the currently selected slider by deltaSteps * Step.
func (m *Model) StepSelectedParam(deltaSteps float32) {
	params := m.activeParams()
	if len(params) == 0 {
		return
	}
	m.selectedParam = min(max(0, m.selectedParam), len(params)-1)
	def := params[m.selectedParam]
	cur := m.paramValue(def)
	step := def.Step
	if step <= 0 {
		step = (def.Max - def.Min) / 100.0
	}
	_ = m.SetParamValue(def.Name, cur+deltaSteps*step)
}

// RandomizeParams randomizes all active shader sliders within their [min..max] ranges.
func (m *Model) RandomizeParams() {
	params := m.activeParams()
	if len(params) == 0 {
		m.statusNotice = "Current shader defines no @param sliders"
		return
	}
	m.sendControlsCommand(nodes.ControlsCommand{Randomize: true})
	m.appendActivity("🎲 Randomized shader parameters")
	m.statusNotice = "Randomized all shader parameters"
}

// CycleStarter cycles through built-in starter shaders (`plasma`, `kaleidoscope`, `tunnel`, `fbm-warp`, `feedback-vortex`).
func (m *Model) CycleStarter(delta int) {
	starters := tripdoc.Starters()
	if len(starters) == 0 {
		return
	}
	m.starterIdx = (m.starterIdx + delta + len(starters)) % len(starters)
	m.InstallPreset(starters[m.starterIdx])
}

// InstallPreset validates and sends p directly into transform/trip-doc@1.shader.
func (m *Model) InstallPreset(p tripdoc.Preset) {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	raw, err := json.Marshal(p)
	if err != nil {
		m.statusNotice = "Preset error: " + err.Error()
		return
	}
	sv, err := nebula.StringValue(string(raw))
	if err != nil {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "shader", sv)
	}
	m.appendActivity("✦ Loaded preset: " + p.Name)
	m.statusNotice = "Loaded preset: " + p.Name
}

func (m *Model) refreshSheetNode() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.sheetNodeIDs) == 0 || strings.TrimSpace(m.currentWGSL) == "" {
		return
	}
	arr, _ := m.currentPreset.ResolvedValues()
	if uniRaw, err := tripdoc.EncodeUniformsJSON(arr, m.shaderMouse, nil); err == nil {
		if jv, jErr := nebula.JSONValue(uniRaw); jErr == nil {
			for _, sid := range m.topo.sheetNodeIDs {
				_ = eng.SendInput(m.ctx, sid, "uniforms", jv)
			}
		}
	}
	if wv, err := nebula.StringValue(m.currentWGSL); err == nil {
		for _, sid := range m.topo.sheetNodeIDs {
			_ = eng.SendInput(m.ctx, sid, "wgsl", wv)
		}
	}
}

func (m *Model) activeParams() []tripdoc.Param {
	if len(m.docMeta.Metadata.Params) > 0 {
		return m.docMeta.Metadata.Params
	}
	return m.currentPreset.Params
}

func (m *Model) paramValue(def tripdoc.Param) float32 {
	if v, ok := m.docMeta.Metadata.Values[def.Name]; ok {
		return v
	}
	if v, ok := m.currentPreset.Values[def.Name]; ok {
		return v
	}
	return def.Default
}

func (m *Model) sendCameraPose(settled bool) {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.cameraNodeIDs) == 0 {
		return
	}
	yaw, pitch, zoom := m.camYaw, m.camPitch, m.camZoom
	px, py := m.camPanX, m.camPanY
	st := settled
	val, err := nebula.Camera3DValue(nebula.Camera3DPose{
		Yaw:     &yaw,
		Pitch:   &pitch,
		Zoom:    &zoom,
		PanX:    &px,
		PanY:    &py,
		Settled: &st,
	})
	if err != nil {
		return
	}
	for _, id := range m.topo.cameraNodeIDs {
		_ = eng.SendInput(m.ctx, id, "camera", val)
	}
}

func (m *Model) scheduleCamSettle() tea.Cmd {
	m.settleEpoch++
	ep := m.settleEpoch
	ctx := m.ctx
	if runtime.GOOS == "js" {
		return func() tea.Msg {
			if err := nebula.SleepYield(ctx, stageSettleDelay); err != nil {
				return nil
			}
			return stageCamSettleMsg{epoch: ep}
		}
	}
	return tea.Tick(stageSettleDelay, func(time.Time) tea.Msg {
		return stageCamSettleMsg{epoch: ep}
	})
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

// ToggleStudio switches live between TripPad Experience Mode and Nebula Studio Patchbay.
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
		m.studio.SetStatusBanner("Patchbay Mode · Live WGSL + Sliders · Ctrl+G returns to TripPad")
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
	m.focusControls = false
	m.ctr.SetFocus("prompt-input")
	if fcmd := m.promptSlot.Focus(); fcmd != nil {
		cmds = append(cmds, fcmd)
	}
	if rcmd := m.ctr.Resize(m.cols, m.rows); rcmd != nil {
		cmds = append(cmds, rcmd)
	}
	if vcmd := m.viewportSlot.refresh(); vcmd != nil {
		cmds = append(cmds, vcmd)
	}
	m.statusNotice = "Returned to TripPad Experience Mode"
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
	for _, id := range m.topo.sheetNodeIDs {
		fullRes[id] = true
	}
	eng.SetTap(nebula.TapConfig{
		AllNodes:         true,
		FullResNodes:     fullRes,
		MaxPreviewWidth:  1024,
		MaxPreviewHeight: 1024,
		MaxTTYCols:       200,
		MaxTTYRows:       512,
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
		if slices.Contains(m.topo.sheetNodeIDs, ev.NodeID) {
			switch ev.Outlet {
			case "frame":
				if ev.Frame != nil {
					m.sheetImg = ev.Frame.RGBA()
					if m.viewMode == ViewMotion {
						frameChanged = true
					}
				}
			case "motion":
				if pct, ok := ev.Value.Number(); ok {
					m.motionPct = pct
				}
			}
		} else if ev.Frame != nil && slices.Contains(m.topo.stageImageIDs, ev.NodeID) {
			m.framesByNode[ev.NodeID] = ev.Frame.RGBA()
			if m.viewMode != ViewMotion {
				frameChanged = true
			}
		}

		if slices.Contains(m.topo.docNodeIDs, ev.NodeID) {
			switch ev.Outlet {
			case "wgsl":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					m.currentWGSL = s
				}
			case "spec":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					var p tripdoc.Preset
					if json.Unmarshal([]byte(s), &p) == nil {
						m.currentPreset = p
						if m.gallery != nil && m.docMeta.Revision > 0 && m.docMeta.Revision != m.lastSavedRv {
							m.lastSavedRv = m.docMeta.Revision
							_, _ = m.gallery.Save(p)
						}
					}
				}
			case "error":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					firstLine := strings.SplitN(strings.TrimSpace(s), "\n", 2)[0]
					m.appendActivity("⚠ WGSL repair: " + firstLine)
				}
			case "meta":
				if raw, ok := ev.Value.JSON(); ok {
					var meta nodes.TripDocMetaPayload
					if json.Unmarshal(raw, &meta) == nil {
						m.docMeta = meta
						if len(meta.Metadata.Params) > 0 && m.selectedParam >= len(meta.Metadata.Params) {
							m.selectedParam = len(meta.Metadata.Params) - 1
						}
						if meta.Valid && meta.Revision > 0 && meta.Revision != m.lastLoggedRv {
							m.lastLoggedRv = meta.Revision
							m.appendActivity(fmt.Sprintf("✓ %s rev #%d · %q · %d slider(s) · %d lines",
								ev.NodeID, meta.Revision, meta.Metadata.Name, len(meta.Metadata.Params), meta.Metadata.LineCount))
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
			case "shader":
				delete(m.activeWorkers, ev.NodeID)
				delete(m.liveStreams, ev.NodeID)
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
						m.appendActivity(fmt.Sprintf("👁 Motion critic: APPROVED ✓ (%.1f%% Δ)", m.motionPct))
					} else if strings.TrimSpace(v.Critique) != "" {
						m.appendActivity("👁 Motion critique: " + strings.TrimSpace(v.Critique))
					}
				}
			}
		}
	}

	m.syncBusyState()

	if frameChanged {
		m.compositeImg = m.buildStageImage()
		if cmd := m.viewportSlot.SetImage(m.compositeImg); cmd != nil {
			cmds = append(cmds, cmd)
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
	m.viewportSlot.busyLabel = "Synthesizing WGSL (" + strings.Join(names, ", ") + ")…"
	m.promptSlot.hint = "⟳ Busy"
}

func (m *Model) buildStageImage() *image.RGBA {
	if m.viewMode == ViewMotion {
		if m.sheetImg != nil {
			return m.sheetImg
		}
		if len(m.currentPreset.Params) > 0 || strings.TrimSpace(m.currentPreset.Shader) != "" {
			arr, _ := m.currentPreset.ResolvedValues()
			var quads [4]*image.RGBA
			for i, tSec := range tripdoc.DefaultSheetTimes {
				quads[i] = renderSoftwarePreviewQuad(384, 256, tSec, arr)
			}
			sheet, pct := tripdoc.ComposeTemporalSheet(768, 512, tripdoc.DefaultSheetTimes, quads)
			m.sheetImg = sheet
			m.motionPct = pct
			return sheet
		}
	}

	ordered := make([]*image.RGBA, 0, max(1, len(m.topo.stageImageIDs)))
	for _, id := range m.topo.stageImageIDs {
		if img := m.framesByNode[id]; img != nil {
			ordered = append(ordered, img)
		}
	}
	if len(ordered) == 0 {
		return nil
	}
	if len(ordered) == 1 {
		return ordered[0]
	}
	return composeSideBySide(ordered)
}

func renderSoftwarePreviewQuad(w, h int, t float32, params [tripdoc.MaxParams]float32) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	speed := max(0.2, float64(params[0]))
	scale := max(0.5, float64(params[1]))
	phase := float64(t) * speed
	for y := range h {
		ny := (float64(y)/float64(max(1, h)) - 0.5) * 2.0 * scale
		for x := range w {
			nx := (float64(x)/float64(max(1, w)) - 0.5) * 2.0 * scale
			v := math.Sin(nx*2.5+phase) + math.Cos(ny*2.5-phase*0.8)
			r := uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2]))))
			g := uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2])+0.33)))
			bl := uint8(127.5 + 127.5*math.Cos(6.28318*(v*0.18+float64(params[2])+0.67)))
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: bl, A: 255})
		}
	}
	return img
}

// SubmitPrompt handles `/preset`, `/set`, `/randomize`, `/pause`, `/play`, `/save`, `/load`,
// `/fullscreen`, `/help`, and `/quit` slash commands, or routes natural-language prompts
// into the graph's `source/prompt@1` node.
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
	if trimmed == "" {
		_ = eng.SendInput(m.ctx, m.topo.promptNodeID, "trigger", nebula.BangValue())
		m.appendActivity("⚡ Re-triggered prompt source")
		m.statusNotice = "Triggered shader generation"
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
	m.statusNotice = "Synthesizing WGSL shader…"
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
			starters := tripdoc.Starters()
			names := make([]string, len(starters))
			for i, s := range starters {
				names[i] = s.Name
			}
			m.statusNotice = "Starters: " + strings.Join(names, ", ")
			return nil
		}
		p, ok := tripdoc.StarterByName(fields[1])
		if !ok {
			m.statusNotice = fmt.Sprintf("Unknown starter %q (try plasma, kaleidoscope, tunnel, fbm-warp, feedback-vortex)", fields[1])
			return nil
		}
		m.InstallPreset(p)
		return nil

	case "/set":
		if len(fields) < 3 {
			m.statusNotice = "Usage: /set <param> <value>"
			return nil
		}
		val, err := strconv.ParseFloat(fields[2], 32)
		if err != nil {
			m.statusNotice = "Invalid float value: " + fields[2]
			return nil
		}
		if err := m.SetParamValue(fields[1], float32(val)); err != nil {
			m.statusNotice = err.Error()
		}
		return nil

	case "/randomize", "/rand":
		m.RandomizeParams()
		return nil

	case "/pause":
		m.SetPlaying(false)
		return nil

	case "/play", "/resume":
		m.SetPlaying(true)
		return nil

	case "/save":
		if len(fields) < 2 {
			m.statusNotice = "Usage: /save <filename.trip.json>"
			return nil
		}
		if err := tripdoc.SavePreset(fields[1], m.currentPreset); err != nil {
			m.statusNotice = "Save failed: " + err.Error()
			return nil
		}
		saved := tripdoc.TripFilename(fields[1])
		m.appendActivity("💾 Saved preset " + saved)
		m.statusNotice = "Saved " + saved
		return nil

	case "/load":
		if len(fields) < 2 {
			m.statusNotice = "Usage: /load <filename.trip.json>"
			return nil
		}
		p, err := tripdoc.LoadPreset(fields[1])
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
		m.statusNotice = "Unknown command " + verb + " (try /preset, /set, /randomize, /pause, /play, /save, /load, /help)"
		return nil
	}
}

// UndoDoc sends an undo event to all transform/trip-doc@1 nodes in the graph.
func (m *Model) UndoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "undo", nebula.BangValue())
	}
	m.statusNotice = "Undo shader revision"
}

// RedoDoc sends a redo event to all transform/trip-doc@1 nodes in the graph.
func (m *Model) RedoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "redo", nebula.BangValue())
	}
	m.statusNotice = "Redo shader revision"
}

// ToggleCriticGate toggles the human-in-the-loop temporal motion contact-sheet critic gate.
func (m *Model) ToggleCriticGate() tea.Cmd {
	if m.topo.criticGateID == "" || m.studio.Editor() == nil {
		m.statusNotice = "No motion critic gate in current preset (try --preset trippad-vision-loop)"
		return nil
	}
	nextOpen := !m.isCriticGateOpen()
	cmd, err := m.studio.Editor().ApplyEdits(nodegraph.SetParam(m.topo.criticGateID, "open", nextOpen))
	if err != nil {
		m.statusNotice = "Gate toggle error: " + err.Error()
		return nil
	}
	m.installExperienceTap()
	if nextOpen && m.sheetImg != nil {
		if frm, fErr := nebula.NewRGBAFrame(m.sheetImg); fErr == nil {
			if val, vErr := nebula.FrameValue(frm); vErr == nil {
				_ = m.studio.Engine().SendInput(m.ctx, m.topo.criticGateID, "in", val)
			}
		}
	}
	stateWord := "CLOSED"
	if nextOpen {
		stateWord = "OPEN"
	}
	m.appendActivity(fmt.Sprintf("👁 Temporal motion critic gate %s (%s)", m.topo.criticGateID, stateWord))
	m.statusNotice = "Motion critic gate: " + stateWord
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

// ExportArtifacts writes <prefix>.trip.json, <prefix>.wgsl, and <prefix>.png to disk.
func (m *Model) ExportArtifacts() (tripPath, wgslPath, pngPath string, err error) {
	prefix := m.exportPrefix
	if prefix == "" {
		prefix = m.topo.patchName
		if prefix == "" {
			prefix = "trippad-export"
		}
	}
	if strings.TrimSpace(m.currentWGSL) == "" && strings.TrimSpace(m.currentPreset.Shader) == "" && m.compositeImg == nil {
		return "", "", "", fmt.Errorf("nothing rendered yet to export")
	}

	var written []string
	if strings.TrimSpace(m.currentPreset.Shader) != "" {
		if m.currentPreset.Name == "" {
			m.currentPreset.Name = "untitled"
		}
		tripPath = tripdoc.TripFilename(prefix)
		if sErr := tripdoc.SavePreset(tripPath, m.currentPreset); sErr != nil {
			return "", "", "", sErr
		}
		written = append(written, tripPath)
	}
	if strings.TrimSpace(m.currentWGSL) != "" {
		_, fullWGSL := nebulanodes.ExpandShaderSource(m.currentWGSL)
		wgslPath = prefix + ".wgsl"
		if wErr := os.WriteFile(wgslPath, []byte(fullWGSL), 0o644); wErr != nil {
			return tripPath, "", "", wErr
		}
		written = append(written, wgslPath)
	}
	if m.compositeImg != nil {
		pngBytes, eErr := tripdoc.EncodePNG(m.compositeImg)
		if eErr != nil {
			return tripPath, wgslPath, "", eErr
		}
		pngPath = prefix + ".png"
		if wErr := os.WriteFile(pngPath, pngBytes, 0o644); wErr != nil {
			return tripPath, wgslPath, "", wErr
		}
		written = append(written, pngPath)
	}
	summary := strings.Join(written, " ")
	m.appendActivity("💾 Exported " + summary)
	m.statusNotice = "Exported " + summary
	return tripPath, wgslPath, pngPath, nil
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case expTapWakeMsg:
		return m, tea.Batch(m.DrainEvents(), m.waitNextTapEvent())

	case stageCamSettleMsg:
		if ev.epoch == m.settleEpoch && !m.dragging3D && !m.inStudio {
			m.sendCameraPose(true)
		}
		return m, nil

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
			m.focusControls = true
			m.statusNotice = "Sliders focused — ↑/↓ select, ←/→ adjust, r randomize, Space pause, Tab prompt"
			return nil
		}
		m.focusControls = false
		m.ctr.SetFocus("prompt-input")
		m.statusNotice = "Prompt focused — describe a shader or type /preset, /set, /randomize"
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

	if m.ctr.FocusedSlot() == "prompt-input" && m.promptSlot.Focused() && !m.focusControls {
		switch k {
		case "esc":
			m.promptSlot.Blur()
			m.focusControls = true
			m.statusNotice = "Sliders & command mode — ↑/↓/←/→ tune, Space pause, [/] starters, / prompt"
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

	// Controls / Command mode (when prompt input is blurred)
	params := m.activeParams()
	switch k {
	case "q":
		return m.quitAll(ev)
	case "?":
		return m.ToggleHelp()
	case "/", "i", "enter":
		if m.fullscreen {
			_ = m.ToggleFullscreen()
		}
		m.focusControls = false
		m.ctr.SetFocus("prompt-input")
		m.statusNotice = "Editing prompt — press Enter to synthesize WGSL"
		return m.promptSlot.Focus()
	case " ", "space":
		m.TogglePlayPause()
		return nil
	case "f":
		return m.ToggleFullscreen()
	case "1":
		return m.SetViewMode(ViewLive)
	case "2":
		return m.SetViewMode(ViewMotion)
	case "3":
		return m.SetViewMode(ViewSource)
	case "4":
		return m.SetViewMode(ViewSplit)
	case "[":
		m.CycleStarter(-1)
		return nil
	case "]":
		m.CycleStarter(1)
		return nil
	case "up", "k":
		if len(params) > 0 {
			m.selectedParam = max(0, m.selectedParam-1)
			m.statusNotice = "Selected slider: " + params[m.selectedParam].Name
		} else {
			m.scrollActiveText(-2)
		}
		return nil
	case "down", "j":
		if len(params) > 0 {
			m.selectedParam = min(len(params)-1, m.selectedParam+1)
			m.statusNotice = "Selected slider: " + params[m.selectedParam].Name
		} else {
			m.scrollActiveText(2)
		}
		return nil
	case "left", "h":
		m.StepSelectedParam(-1)
		return nil
	case "right", "l":
		m.StepSelectedParam(1)
		return nil
	case "shift+left", "H":
		m.StepSelectedParam(-10)
		return nil
	case "shift+right", "L":
		m.StepSelectedParam(10)
		return nil
	case "r":
		m.RandomizeParams()
		return nil
	case "u":
		m.UndoDoc()
		return nil
	case "c":
		return m.ToggleCriticGate()
	case "e":
		if _, _, _, err := m.ExportArtifacts(); err != nil {
			m.statusNotice = "Export: " + err.Error()
		}
		return nil
	case "pgup":
		m.scrollActiveText(-6)
		return nil
	case "pgdown":
		m.scrollActiveText(6)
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
					m.focusControls = false
					m.ctr.SetFocus("prompt-input")
					_, ccmd := m.ctr.Update(msg)
					return tea.Batch(m.promptSlot.Focus(), ccmd)
				}
				if cRect, ok := solved.OuterRect(m.controlsNodeID); ok && cRect.Contains(ev.X, ev.Y) {
					m.promptSlot.Blur()
					m.focusControls = true
					m.applySliderMouse(ev.X, ev.Y, true)
					return nil
				}
			}
			m.promptSlot.Blur()
		}

		// Stage mouse interaction: 3D orbit when scene3d is present, plus live uni.mouse XY!
		if m.viewMode != ViewSource && m.viewMode != ViewMotion {
			if imgRect, ok := solved.ContentRect(m.imageNodeID); ok && imgRect.Contains(ev.X, ev.Y) {
				m.updateStageShaderMouse(imgRect, ev.X, ev.Y, true)
				if len(m.topo.cameraNodeIDs) > 0 {
					now := time.Now()
					if typed.Button == tea.MouseLeft && !m.lastStageClk.IsZero() && now.Sub(m.lastStageClk) <= 380*time.Millisecond {
						m.lastStageClk = time.Time{}
						m.dragging3D = false
						m.camYaw, m.camPitch, m.camZoom, m.camPanX, m.camPanY = 28, 22, 1, 0, 0
						m.sendCameraPose(true)
						m.statusNotice = "Reset 3D stage camera"
						return nil
					}
					m.lastStageClk = now
					m.dragging3D = true
					m.panDrag3D = typed.Button != tea.MouseLeft || (ev.Mod&tea.ModShift != 0)
					m.lastDragX = ev.X
					m.lastDragY = ev.Y
				}
				return nil
			}
		}

	case tea.MouseMotionMsg:
		if m.draggingParam >= 0 {
			m.applySliderMouse(ev.X, ev.Y, false)
			return nil
		}
		if m.dragging3D {
			dx := ev.X - m.lastDragX
			dy := ev.Y - m.lastDragY
			if dx != 0 || dy != 0 {
				m.lastDragX = ev.X
				m.lastDragY = ev.Y
				if m.panDrag3D {
					step := 0.04 * m.camZoom
					m.camPanX = math.Max(-20, math.Min(20, m.camPanX-float64(dx)*step))
					m.camPanY = math.Max(-20, math.Min(20, m.camPanY+float64(dy)*step))
				} else {
					m.camYaw += float64(dx) * 3.2
					m.camPitch = math.Max(-87, math.Min(87, m.camPitch+float64(dy)*2.4))
				}
				m.sendCameraPose(false)
			}
		}
		if m.mouseDown && m.viewMode != ViewSource && m.viewMode != ViewMotion {
			if imgRect, ok := solved.ContentRect(m.imageNodeID); ok && imgRect.Contains(ev.X, ev.Y) {
				m.updateStageShaderMouse(imgRect, ev.X, ev.Y, false)
				return nil
			}
		}

	case tea.MouseReleaseMsg:
		m.draggingParam = -1
		if m.mouseDown {
			m.mouseDown = false
			m.shaderMouse[2] = -absF32(m.shaderMouse[2])
			m.shaderMouse[3] = -absF32(m.shaderMouse[3])
			mouse := m.shaderMouse
			m.sendControlsCommand(nodes.ControlsCommand{Mouse: &mouse})
		}
		if m.dragging3D {
			m.dragging3D = false
			return m.scheduleCamSettle()
		}

	case tea.MouseWheelMsg:
		if !m.fullscreen {
			if cRect, ok := solved.OuterRect(m.controlsNodeID); ok && cRect.Contains(ev.X, ev.Y) {
				for _, hit := range m.sliderHits {
					if hit.rowY == ev.Y {
						m.selectedParam = hit.paramIdx
						break
					}
				}
				switch typed.Button {
				case tea.MouseWheelUp:
					m.StepSelectedParam(1)
				case tea.MouseWheelDown:
					m.StepSelectedParam(-1)
				}
				return nil
			}
		}

		if len(m.topo.cameraNodeIDs) > 0 && m.viewMode != ViewSource && m.viewMode != ViewMotion {
			if imgRect, ok := solved.OuterRect(m.imageNodeID); ok && imgRect.Contains(ev.X, ev.Y) {
				switch typed.Button {
				case tea.MouseWheelUp:
					m.camZoom = math.Max(0.15, m.camZoom*0.88)
				case tea.MouseWheelDown:
					m.camZoom = math.Min(8.0, m.camZoom*1.14)
				default:
					return nil
				}
				m.sendCameraPose(false)
				return m.scheduleCamSettle()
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
				m.ctr.SetScroll("trip-source", 0, m.sourceScrl)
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

func absF32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func (m *Model) applySliderMouse(x, y int, startDrag bool) {
	params := m.activeParams()
	if len(params) == 0 {
		return
	}
	targetIdx := m.draggingParam
	var hitBar sliderRowHit
	foundHit := false
	if startDrag || targetIdx < 0 {
		for _, h := range m.sliderHits {
			if h.rowY == y {
				targetIdx = h.paramIdx
				hitBar = h
				foundHit = true
				break
			}
		}
	} else {
		for _, h := range m.sliderHits {
			if h.paramIdx == targetIdx {
				hitBar = h
				foundHit = true
				break
			}
		}
	}
	if !foundHit || targetIdx < 0 || targetIdx >= len(params) {
		return
	}
	m.selectedParam = targetIdx
	if startDrag {
		m.draggingParam = targetIdx
	}
	if hitBar.barEnd <= hitBar.barStart {
		return
	}
	u := float32(x-hitBar.barStart) / float32(max(1, hitBar.barEnd-hitBar.barStart))
	u = max(0, min(1, u))
	def := params[targetIdx]
	_ = m.SetParamValue(def.Name, def.Min+u*(def.Max-def.Min))
}

func (m *Model) updateStageShaderMouse(imgRect term.CellRect, x, y int, clickStart bool) {
	nx := float32(x-imgRect.X) / float32(max(1, imgRect.Width-1))
	ny := 1.0 - float32(y-imgRect.Y)/float32(max(1, imgRect.Height-1))
	nx = max(0, min(1, nx))
	ny = max(0, min(1, ny))
	m.shaderMouse[0] = nx
	m.shaderMouse[1] = ny
	if clickStart {
		m.mouseDown = true
		m.shaderMouse[2] = nx
		m.shaderMouse[3] = ny
	}
	mouse := m.shaderMouse
	m.sendControlsCommand(nodes.ControlsCommand{Mouse: &mouse})
}

func (m *Model) executeTopPill(id string) tea.Cmd {
	switch id {
	case "live":
		return m.SetViewMode(ViewLive)
	case "motion":
		return m.SetViewMode(ViewMotion)
	case "wgsl":
		return m.SetViewMode(ViewSource)
	case "split":
		return m.SetViewMode(ViewSplit)
	case "play":
		m.TogglePlayPause()
	case "rand":
		m.RandomizeParams()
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
		m.ctr.SetScroll("trip-source", 0, m.sourceScrl)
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
		Background(lipgloss.Color("#C084FC")).
		Padding(0, 1).
		Render("TRIPPAD")

	playLbl := "▶Live"
	if !m.playing {
		playLbl = "⏸Paused"
	}

	type pillSpec struct {
		id     string
		label  string
		active bool
	}
	pills := []pillSpec{
		{id: "live", label: "1:Live", active: m.viewMode == ViewLive},
		{id: "motion", label: "2:Motion", active: m.viewMode == ViewMotion},
		{id: "wgsl", label: "3:WGSL", active: m.viewMode == ViewSource},
		{id: "split", label: "4:Split", active: m.viewMode == ViewSplit},
		{id: "play", label: playLbl, active: m.playing},
		{id: "rand", label: "🎲Rand"},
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
			bg = "#7E22CE"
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
		meta := fmt.Sprintf("  [%s] %s · %s", m.renderBadge, m.topo.patchName, m.topo.modelSummary)
		meta = ansi.Truncate(meta, rem, "…")
		parts = append(parts, lipgloss.NewStyle().
			Foreground(lipgloss.Color("#94A3B8")).
			Background(lipgloss.Color("#020617")).
			Render(meta))
	}

	row := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	return lipgloss.NewStyle().Width(w).MaxWidth(w).Background(lipgloss.Color("#020617")).Render(ansi.Truncate(row, w, ""))
}

func (m *Model) renderControlsSlot(r term.CellRect) string {
	w := max(12, r.Width)
	h := max(2, r.Height)
	params := m.activeParams()

	hdrColor := "#C084FC"
	if m.focusControls {
		hdrColor = "#F0ABFC"
	}
	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(hdrColor)).
		Render(fmt.Sprintf("PARAMETERS (%d/%d)", len(params), tripdoc.MaxParams))

	presetName := m.currentPreset.Name
	if presetName == "" {
		presetName = "shader"
	}
	meta := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).
		Render(fmt.Sprintf(" · %s", presetName))

	headerRow := ansi.Truncate(hdr+meta, w, "…")
	m.sliderHits = m.sliderHits[:0]

	if len(params) == 0 {
		muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).
			Render("No @param sliders declared — add `// @param speed 0 4 0.05 1` or press ] for starters.")
		return headerRow + "\n" + ansi.Wordwrap(muted, w, "")
	}

	m.selectedParam = min(max(0, m.selectedParam), len(params)-1)
	bodyCap := max(1, h-1)
	startIdx := 0
	if m.selectedParam >= bodyCap {
		startIdx = m.selectedParam - bodyCap + 1
	}
	endIdx := min(len(params), startIdx+bodyCap)

	nameWidth := 8
	for _, p := range params {
		nameWidth = min(12, max(nameWidth, len(p.Name)))
	}
	barWidth := max(6, w-nameWidth-11)

	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F0ABFC"))
	normStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))
	valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8"))
	fillStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC"))
	trackStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#334155"))

	rows := make([]string, 0, 1+(endIdx-startIdx))
	rows = append(rows, headerRow)

	for idx := startIdx; idx < endIdx; idx++ {
		def := params[idx]
		val := m.paramValue(def)
		frac := float32(0)
		if def.Max > def.Min {
			frac = max(0, min(1, (val-def.Min)/(def.Max-def.Min)))
		}
		filled := int(math.Round(float64(frac) * float64(barWidth)))
		filled = min(barWidth, max(0, filled))

		prefix := "  "
		lblStyle := normStyle
		if idx == m.selectedParam {
			if m.focusControls {
				prefix = "▸ "
			} else {
				prefix = "• "
			}
			lblStyle = selStyle
		}
		paddedName := ansi.Truncate(fmt.Sprintf("%-*s", nameWidth, def.Name), nameWidth, "…")
		valStr := fmt.Sprintf("%6.2f", val)
		bar := fillStyle.Render(strings.Repeat("━", filled)) + trackStyle.Render(strings.Repeat("─", max(0, barWidth-filled)))

		line := prefix + lblStyle.Render(paddedName) + " " + valStyle.Render(valStr) + " " + bar
		rowOffset := 1 + (idx - startIdx)
		barColStart := r.X + 2 + nameWidth + 1 + 6 + 1
		m.sliderHits = append(m.sliderHits, sliderRowHit{
			paramIdx: idx,
			rowY:     r.Y + rowOffset,
			barStart: barColStart,
			barEnd:   barColStart + barWidth,
		})
		rows = append(rows, ansi.Truncate(line, w, ""))
	}
	return strings.Join(rows, "\n")
}

func (m *Model) renderShaderSourceSlot(r term.CellRect) string {
	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#C084FC")).Render("WGSL SHADER SOURCE")
	body := strings.TrimSpace(m.currentPreset.Shader)
	if body == "" {
		body = strings.TrimSpace(m.currentWGSL)
	}
	if body == "" {
		muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("No WGSL shader compiled yet — press Enter in the prompt bar.")
		return hdr + "\n" + muted
	}

	var srcLines []string
	if m.currentPreset.Name != "" {
		srcLines = append(srcLines, "// @name "+m.currentPreset.Name)
	}
	for _, p := range m.activeParams() {
		srcLines = append(srcLines, fmt.Sprintf("// @param %s %g %g %g %g  (current=%.3g)",
			p.Name, p.Min, p.Max, p.Step, p.Default, m.paramValue(p)))
	}
	if len(srcLines) > 0 {
		srcLines = append(srcLines, "")
	}
	srcLines = append(srcLines, strings.Split(strings.TrimRight(body, "\n"), "\n")...)

	meta := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).
		Render(fmt.Sprintf(" · %d lines · %d slider(s)", len(srcLines), len(m.activeParams())))
	if len(m.docMeta.Metadata.UnusedParams) > 0 {
		warn := lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24")).
			Render(" · unused: " + strings.Join(m.docMeta.Metadata.UnusedParams, ","))
		meta += warn
	}

	numStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#475569"))
	dirStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8"))
	codeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0"))

	out := make([]string, 0, len(srcLines)+1)
	out = append(out, hdr+meta)
	for i, line := range srcLines {
		st := codeStyle
		if strings.HasPrefix(strings.TrimSpace(line), "// @") {
			st = dirStyle
		}
		out = append(out, fmt.Sprintf("%s %s", numStyle.Render(fmt.Sprintf("%3d│", i+1)), st.Render(line)))
	}
	return strings.Join(out, "\n")
}

func (m *Model) renderStreamSlot(r term.CellRect) string {
	w := max(8, r.Width)
	h := max(2, r.Height)

	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("SHADER GRAPH & AGENT STREAM")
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
		all = append(all, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#C084FC")).Render("⟳ "+k+" streaming:"))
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
	keyStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#C084FC"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	okStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80"))

	shortcuts := fmt.Sprintf("%s Focus · %s Pause · %s View · %s Full · %s Export · %s Patchbay",
		keyStyle.Render("Tab"),
		keyStyle.Render("Space"),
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

	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#C084FC")).Render("TRIPPAD EXPERIENCE — QUICK HELP")
	sub := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render("Powered by Nebula gpu/shader@1 + pure-Go gogpu/naga + ntlayout (Esc or ? to close)")
	k := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC"))
	d := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))

	lines := []string{
		title,
		sub,
		"",
		k.Render("Live Parameter Sliders & Animation"),
		d.Render("  Tab                  Toggle focus between Prompt Bar and 16-Slider Panel"),
		d.Render("  Click/Drag Sliders   Scrub parameter values at 60fps (zero WGSL recompile)"),
		d.Render("  ↑/↓ & ←/→ (Sliders)  Select parameter & step by ±Step (Shift+←/→ for ±10×)"),
		d.Render("  r / [ / ] (Sliders)  Randomize all sliders │ Cycle built-in starter shaders"),
		d.Render("  Space (Sliders)      Toggle Play / Pause animation clock"),
		"",
		k.Render("Slash Commands (in Prompt Bar)"),
		d.Render("  /preset <name>       Load plasma, kaleidoscope, tunnel, fbm-warp, feedback-vortex"),
		d.Render("  /set <name> <val>    Set slider value   │   /randomize   │   /pause · /play"),
		d.Render("  /save <file>         Save .trip.json    │   /load <file> Load .trip.json"),
		"",
		k.Render("Stage, Temporal Motion Critic & Patchbay"),
		d.Render("  F2 / Ctrl+T          Cycle stage: [1:Live] → [2:2x2 Motion] → [3:WGSL] → [4:Split]"),
		d.Render("  Ctrl+K / Ctrl+U      Clear prompt input line   │   F3 / Alt+K: Motion Critic Gate"),
		d.Render("  Ctrl+F / Ctrl+E      Fullscreen shader stage   │   Export .trip.json/.wgsl/.png"),
		d.Render("  Ctrl+G               Toggle live Nebula Studio Patchbay │ Ctrl+Z/Y: Undo/Redo"),
	}

	return lipgloss.NewStyle().
		Width(w).
		Height(h).
		MaxWidth(w).
		MaxHeight(h).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#C084FC")).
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
		t.patchName = "trippad"
		t.modelSummary = "offline"
		return t
	}
	t.patchName = sp.Name
	if t.patchName == "" {
		t.patchName = "trippad"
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
		case nodes.TripDocID:
			t.docNodeIDs = append(t.docNodeIDs, id)
		case nebulanodes.GPUShaderID:
			t.shaderIDs = append(t.shaderIDs, id)
		case nodes.TripSheetID:
			t.sheetNodeIDs = append(t.sheetNodeIDs, id)
		case nebulanodes.GPUScene3DID:
			t.cameraNodeIDs = append(t.cameraNodeIDs, id)
		case nebulanodes.NT3DSurfaceID:
			if isNT3DCameraSink(sp, id, ns) {
				t.cameraNodeIDs = append(t.cameraNodeIDs, id)
			}
		case nodes.TripCoderID:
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
			if !slices.Contains(t.sheetNodeIDs, e.From.Node) && !slices.Contains(surfaceFeeders, e.From.Node) {
				surfaceFeeders = append(surfaceFeeders, e.From.Node)
			}
		}
		if slices.Contains(t.visionIDs, e.To.Node) {
			if src, ok := sp.Nodes[e.From.Node]; ok && src.Type == svgnodes.GateID {
				t.criticGateID = e.From.Node
			}
		}
	}

	if len(surfaceFeeders) > 0 {
		t.stageImageIDs = surfaceFeeders
	} else {
		t.stageImageIDs = append([]string(nil), t.shaderIDs...)
	}

	if len(coderLabels) > 0 {
		t.modelSummary = strings.Join(coderLabels, " vs ")
	} else {
		t.modelSummary = "live patch"
	}
	return t
}

func isNT3DCameraSink(sp *nodegraph.Spec, nodeID string, ns nodegraph.NodeSpec) bool {
	mesh, _ := ns.Params["mesh"].(string)
	if mesh != "" && mesh != "quad" {
		return true
	}
	renderer, _ := ns.Params["renderer"].(string)
	if renderer == "wireframe" {
		return true
	}
	hasTexEdge := false
	has3DEdge := false
	for _, edge := range sp.Edges {
		if edge.To.Node != nodeID {
			continue
		}
		switch edge.To.Port {
		case "texture":
			hasTexEdge = true
		case "geometry", "scene", "trigger", "camera":
			has3DEdge = true
		}
	}
	return !hasTexEdge || has3DEdge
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
	case strings.HasPrefix(line, "👁") || strings.HasPrefix(line, "✦") || strings.HasPrefix(line, "🎲"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#C084FC")).Render(line)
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
