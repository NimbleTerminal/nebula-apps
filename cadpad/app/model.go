// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package app implements the interactive ntlayout-driven CADPad Experience Mode
// layered over a live Nebula Engine (with real-time 3D WebGPU SDF orbit/pan/zoom,
// XY/XZ/YZ orthographic slices, 4-view contact sheets, and STL/Lua/PNG export)
// paired with instant Ctrl+G switching into the Nebula Studio patchbay.
package app

import (
	"bytes"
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
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nimbleterminal.dev/nebula"
	"nimbleterminal.dev/nebula-apps/cadpad/caddoc"
	"nimbleterminal.dev/nebula-apps/cadpad/nodes"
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

const stageSettleDelay = 150 * time.Millisecond

// ViewMode selects how the main stage presents the CAD assembly.
type ViewMode uint8

const (
	// View3D shows the interactive 3D (or XY/XZ/YZ slice) viewport full-stage.
	View3D ViewMode = iota
	// ViewSheet shows the 2x2 labeled contact sheet (3D ISO + XY + XZ + YZ).
	ViewSheet
	// ViewSource shows the validated Lua SDF script full-stage.
	ViewSource
	// ViewSplit shows the interactive 3D viewport and Lua SDF script side-by-side.
	ViewSplit
)

// String returns a human-readable label for v.
func (v ViewMode) String() string {
	switch v {
	case ViewSheet:
		return "Sheet"
	case ViewSource:
		return "Lua"
	case ViewSplit:
		return "Split"
	default:
		return "3D"
	}
}

// Config configures an interactive CADPad Experience + Studio session.
type Config struct {
	Studio       *studio.Model
	StartStudio  bool
	ExportPrefix string
	Library      *caddoc.Library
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

type graphTopology struct {
	patchName     string
	modelSummary  string
	promptNodeID  string
	docNodeIDs    []string
	repairGateIDs []string
	raymarchIDs   []string
	stageImageIDs []string
	sheetNodeIDs  []string
	cameraNodeIDs []string
	coderIDs      []string
	visionIDs     []string
	criticGateID  string
}

type cadDocTelemetry struct {
	Valid     bool            `json:"valid"`
	Revision  uint64          `json:"revision"`
	ByteLen   int             `json:"byte_len"`
	UndoDepth int             `json:"undo_depth"`
	RedoDepth int             `json:"redo_depth"`
	Metadata  caddoc.Metadata `json:"metadata"`
}

// Model is the root Bubble Tea v2 model combining CADPad's ntlayout Experience
// UI with live Ctrl+G switching into Nebula Studio.
type Model struct {
	ctx          context.Context
	studio       *studio.Model
	inStudio     bool
	exportPrefix string
	lib          *caddoc.Library

	ctr           *term.Container
	viewportSlot  *viewportSlotModel
	promptSlot    *promptSlotModel
	stageNodeID   ntlayout.NodeID
	imageNodeID   ntlayout.NodeID
	sourceNodeID  ntlayout.NodeID
	streamNodeID  ntlayout.NodeID
	promptNodeID  ntlayout.NodeID
	helpNodeID    ntlayout.NodeID
	singleColsTpl ntlayout.GridTemplate
	splitColsTpl  ntlayout.GridTemplate

	cols       int
	rows       int
	viewMode   ViewMode
	showHelp   bool
	topPills   []topPill
	sourceScrl int
	streamScrl int
	autoScroll bool

	pump          *expTapPump
	topo          graphTopology
	lastReloadSeq uint64

	currentLua   string
	currentDoc   *caddoc.Document
	docMeta      cadDocTelemetry
	lastLoggedRv uint64
	renderBadge  string
	framesByNode map[string]*image.RGBA
	sheetImg     *image.RGBA
	compositeImg *image.RGBA

	// Interactive 3D camera & projection state
	camYaw       float64
	camPitch     float64
	camZoom      float64
	camPanX      float64
	camPanY      float64
	camProj      string // "perspective", "xy", "xz", "yz"
	partIdx      int    // -1 = full assembly; 0..N-1 = specific part
	dragging     bool
	panDrag      bool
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

// New constructs a new CADPad Experience + Studio root Model.
func New(ctx context.Context, cfg Config) (*Model, error) {
	if cfg.Studio == nil {
		return nil, fmt.Errorf("cadpad/app: Studio model is required")
	}
	doc, err := spec.ParseJSON(experienceLayoutJSON)
	if err != nil {
		return nil, fmt.Errorf("cadpad/app: parse layout spec: %w", err)
	}
	ctr, err := term.NewContainerFromSpec(doc, term.DefaultUnitPolicy())
	if err != nil {
		return nil, fmt.Errorf("cadpad/app: build layout container: %w", err)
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

	cols := cfg.Width
	if cols <= 0 {
		cols = 128
	}
	rows := cfg.Height
	if rows <= 0 {
		rows = 36
	}

	topo := inspectGraphTopology(cfg.Studio.Engine().Spec())
	initialPrompt := initialPromptFromSpec(cfg.Studio.Engine().Spec(), topo.promptNodeID)

	vpSlot := newViewportSlotModel()
	prSlot := newPromptSlotModel(initialPrompt)
	prSlot.hint = "Enter ⏎"

	cadLib := cfg.Library
	if cadLib == nil {
		cadLib = caddoc.DefaultReadOnlyLibrary()
	}

	m := &Model{
		ctx:           ctx,
		studio:        cfg.Studio,
		inStudio:      cfg.StartStudio,
		exportPrefix:  strings.TrimSpace(cfg.ExportPrefix),
		lib:           cadLib,
		ctr:           ctr,
		viewportSlot:  vpSlot,
		promptSlot:    prSlot,
		singleColsTpl: singleTpl,
		splitColsTpl:  splitTpl,
		cols:          cols,
		rows:          rows,
		viewMode:      View3D,
		autoScroll:    true,
		pump:          newExpTapPump(),
		topo:          topo,
		renderBadge:   "3D·GPU",
		framesByNode:  make(map[string]*image.RGBA),
		camYaw:        35.0,
		camPitch:      26.0,
		camZoom:       1.0,
		camProj:       "perspective",
		partIdx:       -1,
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
		case "stage":
			m.stageNodeID = id
		case "cad-image":
			m.imageNodeID = id
		case "cad-source":
			m.sourceNodeID = id
		case "stream":
			m.streamNodeID = id
		case "prompt":
			m.promptNodeID = id
		case "help-modal":
			m.helpNodeID = id
		}
	}

	ctr.SetSlotModel("cad-image", vpSlot)
	ctr.SetSlotModel("prompt-input", prSlot)
	ctr.SetSlotRenderer("topbar", m.renderTopBar)
	ctr.SetSlotRenderer("cad-source", m.renderLuaSourceSlot)
	ctr.SetSlotRenderer("agent-stream", m.renderStreamSlot)
	ctr.SetSlotRenderer("footer", m.renderFooterSlot)
	ctr.SetSlotRenderer("help-overlay", m.renderHelpModalSlot)
	ctr.SetFocus("prompt-input")

	m.syncBorderStyle()
	_ = ctr.Resize(cols, rows)

	if !m.inStudio {
		m.installExperienceTap()
	} else {
		m.studio.SetStatusBanner("Patchbay Mode · Drag viewer to orbit 3D · Ctrl+G returns to CADPad")
	}
	return m, nil
}

// InStudio reports whether the UI is currently showing the Nebula Studio patchbay.
func (m *Model) InStudio() bool { return m.inStudio }

// ActiveViewMode returns the active stage ViewMode in Experience Mode.
func (m *Model) ActiveViewMode() ViewMode { return m.viewMode }

// HelpVisible reports whether the ? Help modal overlay is visible.
func (m *Model) HelpVisible() bool { return m.showHelp }

// CurrentLua returns the latest validated Lua CAD script observed from the graph.
func (m *Model) CurrentLua() string { return m.currentLua }

// CurrentProjection returns the active 3D/slice projection ("perspective", "xy", "xz", "yz").
func (m *Model) CurrentProjection() string { return m.camProj }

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
			// Coalesce burst emissions (~60 Hz ceiling) via a host JS macrotask so Go's
			// js/wasm scheduler always yields back to browser/Node I/O between redraws.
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

// SetViewMode switches between 3D, 4-View Sheet, Lua Source, and Split views.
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

	m.compositeImg = m.buildStageImage()
	if m.compositeImg != nil {
		if icmd := m.viewportSlot.SetImage(m.compositeImg); icmd != nil {
			cmds = append(cmds, icmd)
		}
	}
	m.statusNotice = "Stage view: " + mode.String()
	return tea.Batch(cmds...)
}

// CycleProjection cycles between 3D Perspective, XY Top, XZ Front, and YZ Side.
func (m *Model) CycleProjection() tea.Cmd {
	switch m.camProj {
	case "perspective":
		return m.SetProjection("xy")
	case "xy":
		return m.SetProjection("xz")
	case "xz":
		return m.SetProjection("yz")
	default:
		return m.SetProjection("perspective")
	}
}

// SetProjection sets the active camera projection ("perspective", "xy", "xz", "yz").
func (m *Model) SetProjection(proj string) tea.Cmd {
	m.camProj = proj
	if m.viewMode == ViewSheet || m.viewMode == ViewSource {
		_ = m.SetViewMode(View3D)
	}
	m.sendCameraPose(true)
	m.statusNotice = "Projection: " + strings.ToUpper(proj)
	return nil
}

// CyclePart cycles between Full Assembly (-1) and individual registered parts.
func (m *Model) CyclePart(delta int) {
	count := len(m.docMeta.Metadata.Parts)
	if count <= 1 {
		m.partIdx = -1
		return
	}
	total := count + 1 // index 0 maps to -1 (assembly), 1..count maps to 0..count-1
	cur := m.partIdx + 1
	cur = (cur + delta + total) % total
	m.partIdx = cur - 1
	m.sendCameraPose(true)
	if m.partIdx < 0 {
		m.statusNotice = fmt.Sprintf("Selected: Full Assembly (%d parts)", count)
	} else {
		m.statusNotice = "Selected part: " + m.docMeta.Metadata.Parts[m.partIdx].Name
	}
}

func (m *Model) selectedPartName() string {
	if m.partIdx < 0 || m.partIdx >= len(m.docMeta.Metadata.Parts) {
		return ""
	}
	return m.docMeta.Metadata.Parts[m.partIdx].Name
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
		Yaw:        &yaw,
		Pitch:      &pitch,
		Zoom:       &zoom,
		PanX:       &px,
		PanY:       &py,
		Projection: m.camProj,
		Object:     m.selectedPartName(),
		Settled:    &st,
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

// ToggleStudio switches live between CADPad Experience Mode and Nebula Studio Patchbay.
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
		m.studio.SetStatusBanner("Patchbay Mode · Drag viewer to orbit 3D · Ctrl+G returns to CADPad")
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
	m.statusNotice = "Returned to CADPad Experience Mode"
	return tea.Batch(cmds...)
}

func (m *Model) installExperienceTap() {
	eng := m.studio.Engine()
	if eng == nil {
		return
	}
	sp := eng.Spec()
	m.topo = inspectGraphTopology(sp)

	// Mark only stage texture/frame nodes as FullResNodes so scene<sdf> outlets do
	// not trigger unnecessary CPU octree meshing while WebGPU raymarching runs.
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
		if ev.Frame != nil && slices.Contains(m.topo.sheetNodeIDs, ev.NodeID) {
			m.sheetImg = ev.Frame.RGBA()
			if m.viewMode == ViewSheet {
				frameChanged = true
			}
		} else if ev.Frame != nil && slices.Contains(m.topo.stageImageIDs, ev.NodeID) {
			m.framesByNode[ev.NodeID] = ev.Frame.RGBA()
			if m.viewMode != ViewSheet {
				frameChanged = true
			}
		}

		if slices.Contains(m.topo.raymarchIDs, ev.NodeID) && ev.Outlet == "mode" {
			if s, ok := ev.Value.StringVal(); ok && s != "" {
				m.renderBadge = s
			}
		}

		if slices.Contains(m.topo.docNodeIDs, ev.NodeID) {
			switch ev.Outlet {
			case "lua":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					m.currentLua = s
				}
			case "scene":
				if scn, ok := ev.Value.Scene(); ok {
					if doc, ok := caddoc.DocumentFromScene(scn); ok {
						m.currentDoc = doc
						if len(m.topo.sheetNodeIDs) == 0 {
							m.sheetImg = nil
							if m.viewMode == ViewSheet {
								frameChanged = true
							}
						}
					}
				}
			case "console":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					m.appendActivity("🖨 Lua: " + strings.TrimSpace(s))
				}
			case "error":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					firstLine := strings.SplitN(strings.TrimSpace(s), "\n", 2)[0]
					m.appendActivity("⚠ Lua/SDF repair: " + firstLine)
					m.statusNotice = "Repairing Lua SDF error…"
				}
			case "meta":
				if raw, ok := ev.Value.JSON(); ok {
					var meta cadDocTelemetry
					if json.Unmarshal(raw, &meta) == nil {
						m.docMeta = meta
						if m.partIdx >= len(meta.Metadata.Parts) {
							m.partIdx = -1
						}
						if meta.Valid && meta.Revision > 0 && meta.Revision != m.lastLoggedRv {
							m.lastLoggedRv = meta.Revision
							sz := meta.Metadata.BoundsSz
							m.appendActivity(fmt.Sprintf("✓ %s rev #%d · %d part(s) · %.1f×%.1f×%.1f",
								ev.NodeID, meta.Revision, meta.Metadata.PartCount, sz[0], sz[1], sz[2]))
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
			case "lua":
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

		if slices.Contains(m.topo.repairGateIDs, ev.NodeID) && ev.Outlet == "blocked" {
			delete(m.activeWorkers, "coder")
			m.appendActivity("⚠ Auto-repair budget exhausted — edit prompt or press Enter to retry")
			m.statusNotice = "Auto-repair budget exhausted"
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
						m.appendActivity("👁 CAD critic: APPROVED ✓")
					} else if strings.TrimSpace(v.Critique) != "" {
						m.appendActivity("👁 CAD critique: " + strings.TrimSpace(v.Critique))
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
	m.viewportSlot.busyLabel = "Modeling (" + strings.Join(names, ", ") + ")…"
	m.promptSlot.hint = "⟳ Busy"
}

func (m *Model) buildStageImage() *image.RGBA {
	if m.viewMode == ViewSheet {
		if m.sheetImg != nil {
			return m.sheetImg
		}
		if m.currentDoc != nil {
			if rendered, err := caddoc.RenderContactSheet(m.currentDoc, 768, 576); err == nil {
				m.sheetImg = rendered
				return rendered
			}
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

// SubmitPrompt handles `/lib` parametric library commands (`/lib list`, `/lib search <q>`,
// `/lib show <mod>`, `/lib save <mod>`), `/help`, and `/quit`, or injects natural-language
// prompts into the graph's prompt source node.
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
		m.statusNotice = "Triggered CAD generation"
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
	m.statusNotice = "Generating 3D CAD…"
	return nil
}

func (m *Model) executeSlashCommand(line string) tea.Cmd {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return nil
	}
	switch strings.ToLower(fields[0]) {
	case "/lib":
		sub := "list"
		if len(fields) >= 2 {
			sub = strings.ToLower(fields[1])
		}
		switch sub {
		case "list", "ls":
			mods, err := m.lib.ListModules()
			if err != nil {
				m.statusNotice = "Library error: " + err.Error()
				return nil
			}
			m.appendActivity(fmt.Sprintf("📚 Parametric Library (%d module(s)):", len(mods)))
			for _, mod := range mods {
				tag := "saved"
				if mod.Builtin {
					tag = "builtin"
				}
				entry := fmt.Sprintf("  • %s [%s]", mod.Name, tag)
				if len(mod.Exports) > 0 {
					entry += " → " + strings.Join(mod.Exports, ", ")
				} else if mod.Description != "" {
					entry += " — " + mod.Description
				}
				m.appendActivity(entry)
			}
			m.statusNotice = fmt.Sprintf("Listed %d parametric module(s)", len(mods))
			return nil

		case "search":
			if len(fields) < 3 {
				m.statusNotice = "Usage: /lib search <query>"
				return nil
			}
			q := strings.Join(fields[2:], " ")
			res, err := m.lib.SearchModules(q, false, false, 15)
			if err != nil {
				m.statusNotice = "Search error: " + err.Error()
				return nil
			}
			for _, ln := range strings.Split(res, "\n") {
				m.appendActivity("📚 " + ln)
			}
			m.statusNotice = "Searched library for " + q
			return nil

		case "show", "read":
			if len(fields) < 3 {
				m.statusNotice = "Usage: /lib show <module>"
				return nil
			}
			modName, src, ok, err := m.lib.ResolveSource(fields[2])
			if err != nil || !ok {
				m.statusNotice = fmt.Sprintf("Module %q not found", fields[2])
				return nil
			}
			m.currentLua = src
			m.sourceScrl = 0
			m.ctr.SetScroll("cad-source", 0, 0)
			var cmd tea.Cmd
			if m.viewMode != ViewSource && m.viewMode != ViewSplit {
				cmd = m.SetViewMode(ViewSplit)
			}
			m.statusNotice = "Viewing module: " + modName
			return cmd

		case "save":
			if len(fields) < 3 {
				m.statusNotice = "Usage: /lib save <module_name>"
				return nil
			}
			if !m.lib.AllowWrite() {
				m.statusNotice = "Library write access is disabled (launch without --cad-lib-readonly)"
				return nil
			}
			if strings.TrimSpace(m.currentLua) == "" {
				m.statusNotice = "No Lua CAD script to save yet"
				return nil
			}
			modID, _, nErr := caddoc.NormalizeModuleName(fields[2])
			if nErr != nil {
				m.statusNotice = nErr.Error()
				return nil
			}
			src := m.currentLua
			if _, vErr := m.lib.ValidateModuleSource(m.ctx, modID, src); vErr != nil {
				src = caddoc.WrapSceneAsModule(modID, m.currentLua)
			}
			info, wErr := m.lib.WriteModule(m.ctx, modID, src)
			if wErr != nil {
				m.statusNotice = "Save module failed: " + wErr.Error()
				return nil
			}
			m.appendActivity(fmt.Sprintf("💾 Saved parametric module %q (%s) — use require(%q)", info.Name, info.Path, info.Name))
			m.statusNotice = "Saved library module: " + info.Name
			return nil

		default:
			m.statusNotice = "Usage: /lib [list | search <q> | show <mod> | save <mod>]"
			return nil
		}

	case "/help":
		if !m.showHelp {
			return m.ToggleHelp()
		}
		return nil

	case "/quit", "/exit":
		return m.quitAll(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	default:
		m.statusNotice = "Unknown command " + fields[0] + " (try /lib list, /lib search <q>, /lib show <mod>, /lib save <mod>, /help)"
		return nil
	}
}

// UndoDoc sends an undo event to all transform/cad-doc@1 nodes in the graph.
func (m *Model) UndoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "undo", nebula.BangValue())
	}
	m.statusNotice = "Undo CAD revision"
}

// RedoDoc sends a redo event to all transform/cad-doc@1 nodes in the graph.
func (m *Model) RedoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "redo", nebula.BangValue())
	}
	m.statusNotice = "Redo CAD revision"
}

// ToggleCriticGate toggles the human-in-the-loop contact-sheet critic gate (if present).
func (m *Model) ToggleCriticGate() tea.Cmd {
	if m.topo.criticGateID == "" || m.studio.Editor() == nil {
		m.statusNotice = "No vision critic gate in current preset (try --preset cadpad-vision-loop)"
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
		sheet := m.sheetImg
		if sheet == nil && m.currentDoc != nil {
			sheet, _ = caddoc.RenderContactSheet(m.currentDoc, 768, 576)
		}
		if sheet != nil {
			if frm, fErr := nebula.NewRGBAFrame(sheet); fErr == nil {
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
	m.appendActivity(fmt.Sprintf("👁 Contact-sheet critic gate %s (%s)", m.topo.criticGateID, stateWord))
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

// ExportArtifacts writes <prefix>.lua, <prefix>.stl, and <prefix>.png to disk.
func (m *Model) ExportArtifacts() (luaPath, stlPath, pngPath string, err error) {
	prefix := m.exportPrefix
	if prefix == "" {
		prefix = m.topo.patchName
		if prefix == "" {
			prefix = "cadpad-export"
		}
	}
	if strings.TrimSpace(m.currentLua) == "" && m.currentDoc == nil && m.compositeImg == nil {
		return "", "", "", fmt.Errorf("nothing modeled yet to export")
	}
	var written []string
	if strings.TrimSpace(m.currentLua) != "" {
		luaPath = prefix + ".lua"
		if wErr := os.WriteFile(luaPath, []byte(m.currentLua), 0o644); wErr != nil {
			return "", "", "", wErr
		}
		written = append(written, luaPath)
	}
	if m.currentDoc != nil {
		var stlBuf bytes.Buffer
		if _, sErr := caddoc.ExportSTL(&stlBuf, m.currentDoc, m.selectedPartName(), 192); sErr == nil {
			stlPath = prefix + ".stl"
			if wErr := os.WriteFile(stlPath, stlBuf.Bytes(), 0o644); wErr != nil {
				return luaPath, "", "", wErr
			}
			written = append(written, stlPath)
		}
	}
	if m.compositeImg != nil {
		pngBytes, eErr := caddoc.EncodePNG(m.compositeImg)
		if eErr != nil {
			return luaPath, stlPath, "", eErr
		}
		pngPath = prefix + ".png"
		if wErr := os.WriteFile(pngPath, pngBytes, 0o644); wErr != nil {
			return luaPath, stlPath, "", wErr
		}
		written = append(written, pngPath)
	}
	summary := strings.Join(written, " ")
	m.appendActivity("💾 Exported " + summary)
	m.statusNotice = "Exported " + summary
	return luaPath, stlPath, pngPath, nil
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case expTapWakeMsg:
		return m, tea.Batch(m.DrainEvents(), m.waitNextTapEvent())

	case stageCamSettleMsg:
		if ev.epoch == m.settleEpoch && !m.dragging && !m.inStudio {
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

	switch k {
	case "f1":
		return m.ToggleHelp()
	case "f2", "ctrl+t":
		return m.SetViewMode((m.viewMode + 1) % 4)
	case "tab":
		return m.CycleProjection()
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

	if m.ctr.FocusedSlot() == "prompt-input" && m.promptSlot.Focused() {
		switch k {
		case "esc":
			m.promptSlot.Blur()
			m.statusNotice = "Command mode — drag/arrows orbit, Tab proj, [/] parts, 1..4 view, / prompt"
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

	// Single-key command mode when prompt input is blurred.
	switch k {
	case "q":
		return m.quitAll(ev)
	case "?":
		return m.ToggleHelp()
	case "/", "i", "enter":
		m.ctr.SetFocus("prompt-input")
		m.statusNotice = "Editing prompt — press Enter to model"
		return m.promptSlot.Focus()
	case "1":
		return m.SetViewMode(View3D)
	case "2":
		return m.SetViewMode(ViewSheet)
	case "3":
		return m.SetViewMode(ViewSource)
	case "4":
		return m.SetViewMode(ViewSplit)
	case "p":
		return m.CycleProjection()
	case "[":
		m.CyclePart(-1)
		return nil
	case "]":
		m.CyclePart(1)
		return nil
	case "left", "h":
		m.camYaw -= 10
		m.sendCameraPose(false)
		return m.scheduleCamSettle()
	case "right", "l":
		m.camYaw += 10
		m.sendCameraPose(false)
		return m.scheduleCamSettle()
	case "up":
		m.camPitch = math.Min(87, m.camPitch+8)
		m.sendCameraPose(false)
		return m.scheduleCamSettle()
	case "down":
		m.camPitch = math.Max(-87, m.camPitch-8)
		m.sendCameraPose(false)
		return m.scheduleCamSettle()
	case "+", "=":
		m.camZoom = math.Max(0.12, m.camZoom*0.86)
		m.sendCameraPose(false)
		return m.scheduleCamSettle()
	case "-":
		m.camZoom = math.Min(8.0, m.camZoom*1.16)
		m.sendCameraPose(false)
		return m.scheduleCamSettle()
	case "0":
		m.resetCamera()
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
	case "j":
		m.scrollActiveText(2)
		return nil
	case "k":
		m.scrollActiveText(-2)
		return nil
	}
	return nil
}

func (m *Model) resetCamera() {
	m.camYaw = 35.0
	m.camPitch = 26.0
	m.camZoom = 1.0
	m.camPanX = 0
	m.camPanY = 0
	m.camProj = "perspective"
	m.sendCameraPose(true)
	m.statusNotice = "Reset 3D camera pose"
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
			if tbID, ok := m.ctr.NodeForSlot("topbar"); ok {
				if tbRect, ok := solved.OuterRect(tbID); ok && tbRect.Contains(ev.X, ev.Y) {
					if len(m.topPills) == 0 {
						if cr, ok := solved.ContentRect(tbID); ok {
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
			}
			if pRect, ok := solved.OuterRect(m.promptNodeID); ok && pRect.Contains(ev.X, ev.Y) {
				m.ctr.SetFocus("prompt-input")
				_, ccmd := m.ctr.Update(msg)
				return tea.Batch(m.promptSlot.Focus(), ccmd)
			}
			m.promptSlot.Blur()
		}

		// Stage 3D interactive orbit / pan / double-click reset
		if m.viewMode != ViewSource && m.viewMode != ViewSheet {
			if imgRect, ok := solved.OuterRect(m.imageNodeID); ok && imgRect.Contains(ev.X, ev.Y) {
				now := time.Now()
				if typed.Button == tea.MouseLeft && !m.lastStageClk.IsZero() && now.Sub(m.lastStageClk) <= 380*time.Millisecond {
					m.lastStageClk = time.Time{}
					m.dragging = false
					m.resetCamera()
					return nil
				}
				m.lastStageClk = now
				if typed.Button == tea.MouseLeft || typed.Button == tea.MouseRight || typed.Button == tea.MouseMiddle {
					m.dragging = true
					m.panDrag = typed.Button != tea.MouseLeft || (ev.Mod&tea.ModShift != 0)
					m.lastDragX = ev.X
					m.lastDragY = ev.Y
					return nil
				}
			}
		}

	case tea.MouseMotionMsg:
		if m.dragging {
			dx := ev.X - m.lastDragX
			dy := ev.Y - m.lastDragY
			if dx == 0 && dy == 0 {
				return nil
			}
			m.lastDragX = ev.X
			m.lastDragY = ev.Y
			if m.panDrag || m.camProj != "perspective" {
				step := 0.04 * m.camZoom
				m.camPanX = math.Max(-20, math.Min(20, m.camPanX-float64(dx)*step))
				m.camPanY = math.Max(-20, math.Min(20, m.camPanY+float64(dy)*step))
			} else {
				m.camYaw += float64(dx) * 3.2
				m.camPitch = math.Max(-87, math.Min(87, m.camPitch+float64(dy)*2.4))
			}
			m.sendCameraPose(false)
			m.statusNotice = fmt.Sprintf("Camera · yaw %.0f° pitch %.0f° zoom %.2f×", m.camYaw, m.camPitch, m.camZoom)
			return nil
		}

	case tea.MouseReleaseMsg:
		if m.dragging {
			m.dragging = false
			return m.scheduleCamSettle()
		}

	case tea.MouseWheelMsg:
		if m.viewMode != ViewSource && m.viewMode != ViewSheet {
			if imgRect, ok := solved.OuterRect(m.imageNodeID); ok && imgRect.Contains(ev.X, ev.Y) {
				switch typed.Button {
				case tea.MouseWheelUp:
					m.camZoom = math.Max(0.12, m.camZoom*0.88)
				case tea.MouseWheelDown:
					m.camZoom = math.Min(8.0, m.camZoom*1.14)
				default:
					return nil
				}
				m.sendCameraPose(false)
				m.statusNotice = fmt.Sprintf("Camera · yaw %.0f° pitch %.0f° zoom %.2f×", m.camYaw, m.camPitch, m.camZoom)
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
				m.ctr.SetScroll("cad-source", 0, m.sourceScrl)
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
	case "3d":
		return m.SetViewMode(View3D)
	case "sheet":
		return m.SetViewMode(ViewSheet)
	case "lua":
		return m.SetViewMode(ViewSource)
	case "split":
		return m.SetViewMode(ViewSplit)
	case "proj":
		return m.CycleProjection()
	case "part":
		m.CyclePart(1)
	case "undo":
		m.UndoDoc()
	case "redo":
		m.RedoDoc()
	case "critique":
		return m.ToggleCriticGate()
	case "lib":
		return m.executeSlashCommand("/lib list")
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
		m.ctr.SetScroll("cad-source", 0, m.sourceScrl)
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
		Background(lipgloss.Color("#F97316")).
		Padding(0, 1).
		Render("CADPAD")

	projLabel := "3D"
	if m.camProj != "perspective" {
		projLabel = strings.ToUpper(m.camProj)
	}

	type pillSpec struct {
		id     string
		label  string
		active bool
	}
	pills := []pillSpec{
		{id: "3d", label: "1:3D", active: m.viewMode == View3D},
		{id: "sheet", label: "2:Sheet", active: m.viewMode == ViewSheet},
		{id: "lua", label: "3:Lua", active: m.viewMode == ViewSource},
		{id: "split", label: "4:Split", active: m.viewMode == ViewSplit},
		{id: "proj", label: "⌖" + projLabel, active: m.camProj != "perspective"},
	}
	if len(m.docMeta.Metadata.Parts) > 1 {
		partLbl := fmt.Sprintf("Parts:All(%d)", len(m.docMeta.Metadata.Parts))
		if sel := m.selectedPartName(); sel != "" {
			partLbl = "Part:" + sel
		}
		pills = append(pills, pillSpec{id: "part", label: partLbl, active: m.partIdx >= 0})
	}
	pills = append(pills,
		pillSpec{id: "undo", label: fmt.Sprintf("↶Undo(%d)", m.docMeta.UndoDepth)},
		pillSpec{id: "redo", label: "↷Redo"},
	)
	if m.topo.criticGateID != "" {
		open := m.isCriticGateOpen()
		lbl := "👁Critic:OFF"
		if open {
			lbl = "👁Critic:ON"
		}
		pills = append(pills, pillSpec{id: "critique", label: lbl, active: open})
	}
	libMods, _ := m.lib.ListModules()
	pills = append(pills,
		pillSpec{id: "lib", label: fmt.Sprintf("📚Lib(%d)", len(libMods))},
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
			bg = "#0369A1"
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

func (m *Model) renderLuaSourceSlot(r term.CellRect) string {
	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F97316")).Render("LUA SDF SOURCE")
	if strings.TrimSpace(m.currentLua) == "" {
		muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("No Lua CAD script yet — press Enter in the prompt bar.")
		return hdr + "\n" + muted
	}
	rawLines := strings.Split(strings.TrimRight(m.currentLua, "\n"), "\n")
	sz := m.docMeta.Metadata.BoundsSz
	meta := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).
		Render(fmt.Sprintf(" · %d lines · %d part(s) · %.1f×%.1f×%.1f",
			len(rawLines), m.docMeta.Metadata.PartCount, sz[0], sz[1], sz[2]))

	numStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#475569"))
	codeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0"))

	out := make([]string, 0, len(rawLines)+1)
	out = append(out, hdr+meta)
	for i, line := range rawLines {
		out = append(out, fmt.Sprintf("%s %s", numStyle.Render(fmt.Sprintf("%3d│", i+1)), codeStyle.Render(line)))
	}
	return strings.Join(out, "\n")
}

func (m *Model) renderStreamSlot(r term.CellRect) string {
	w := max(8, r.Width)
	h := max(2, r.Height)

	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("CAD GRAPH & AGENT STREAM")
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
		all = append(all, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F97316")).Render("⟳ "+k+" streaming:"))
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
	keyStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F97316"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	okStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80"))

	shortcuts := fmt.Sprintf("%s Orbit/Zoom · %s Proj · %s View · %s Undo · %s STL/Lua/PNG · %s Patchbay",
		keyStyle.Render("Drag/Wheel"),
		keyStyle.Render("Tab"),
		keyStyle.Render("F2"),
		keyStyle.Render("^Z/^Y"),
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

	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F97316")).Render("CADPAD EXPERIENCE — QUICK HELP")
	sub := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render("Powered by Nebula scene<sdf> + WebGPU WGSL + ntlayout (Esc or ? to close)")
	k := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC"))
	d := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))

	lines := []string{
		title,
		sub,
		"",
		k.Render("Interactive 3D Camera & Slices"),
		d.Render("  Left-Drag / Wheel    Orbit 3D view / Zoom (auto-upgrades to 3x3 SSAA on settle)"),
		d.Render("  Shift-Drag / R-Drag  Pan target  │  Double-Click or 0: Reset camera"),
		d.Render("  Tab                  Cycle projection: 3D Perspective → XY → XZ → YZ Slice"),
		d.Render("  [ / ] (when blurred) Cycle Full Assembly vs individual registered SDF parts"),
		"",
		k.Render("Stage, Critic & Exports"),
		d.Render("  F2 / Ctrl+T          Cycle stage: [1:3D] → [2:4-View Sheet] → [3:Lua] → [4:Split]"),
		d.Render("  Ctrl+Z / Ctrl+Y      Undo / Redo validated Lua SDF revisions"),
		d.Render("  Ctrl+K / Ctrl+U      Clear prompt input line  │  /lib [list|search|show|save]"),
		d.Render("  F3 / Alt+K           Toggle 4-View Contact-Sheet Vision Critic Gate"),
		d.Render("  Ctrl+E               Export <patch>.lua, <patch>.stl, and <patch>.png"),
		"",
		k.Render("Live Nebula Patchbay"),
		d.Render("  Ctrl+G               Toggle Nebula Studio (viewer pane also routes 3D mouse orbit!)"),
		d.Render("  Ctrl+S               Save Nebula YAML patch   │   Ctrl+C: Quit"),
	}

	return lipgloss.NewStyle().
		Width(w).
		Height(h).
		MaxWidth(w).
		MaxHeight(h).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#F97316")).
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
		t.patchName = "cadpad"
		t.modelSummary = "offline"
		return t
	}
	t.patchName = sp.Name
	if t.patchName == "" {
		t.patchName = "cadpad"
	}

	var coderLabels []string
	var surfaceFeeders []string

	for _, id := range sp.SortedNodeIDs() {
		ns := sp.Nodes[id]
		switch ns.Type {
		case svgnodes.PromptSourceID:
			if t.promptNodeID == "" {
				t.promptNodeID = id
			}
		case nodes.CADDocID:
			t.docNodeIDs = append(t.docNodeIDs, id)
		case nodes.SDFRaymarchID:
			t.raymarchIDs = append(t.raymarchIDs, id)
			t.cameraNodeIDs = append(t.cameraNodeIDs, id)
		case nebulanodes.GPUScene3DID, nebulanodes.NT3DSurfaceID:
			if ns.Type == nebulanodes.GPUScene3DID || isNT3DCameraSink(sp, id, ns) {
				t.cameraNodeIDs = append(t.cameraNodeIDs, id)
			}
		case nodes.CADSheetID:
			t.sheetNodeIDs = append(t.sheetNodeIDs, id)
		case nodes.CADCoderID:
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

	// Stage image producers: any node feeding a surface/*.texture or surface/*.frame
	// (e.g. blueprint_fx in cadpad-shader-fx), plus all sdf-raymarch nodes (for A/B showdown).
	for _, e := range sp.Edges {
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
		if slices.Contains(t.coderIDs, e.To.Node) && e.To.Port == "repair" {
			if src, ok := sp.Nodes[e.From.Node]; ok && src.Type == svgnodes.GateID {
				if !slices.Contains(t.repairGateIDs, e.From.Node) {
					t.repairGateIDs = append(t.repairGateIDs, e.From.Node)
				}
			}
		}
	}

	if len(t.raymarchIDs) > 1 {
		// Showdown: composite all raymarchers side-by-side.
		t.stageImageIDs = append([]string(nil), t.raymarchIDs...)
	} else if len(surfaceFeeders) > 0 {
		t.stageImageIDs = surfaceFeeders
	} else {
		t.stageImageIDs = append([]string(nil), t.raymarchIDs...)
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
	case strings.HasPrefix(line, "👁"):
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
