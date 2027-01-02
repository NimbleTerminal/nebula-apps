// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package app implements the interactive ntlayout-driven SVGPad Experience Mode
// layered over a live Nebula Engine and paired with instant Ctrl+G switching
// into the Nebula Studio node-graph patchbay.
package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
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
	"nimbleterminal.dev/nebula-apps/svgpad/nodes"
	"nimbleterminal.dev/nebula-apps/svgpad/svgdoc"
	"nimbleterminal.dev/nebula/studio"
	"nimbleterminal.dev/ntlayout"
	"nimbleterminal.dev/ntlayout/spec"
	"nimbleterminal.dev/ntlayout/term"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

//go:embed experience.ntlayout.json
var experienceLayoutJSON []byte

// ViewMode selects how the main stage presents the SVG artifact.
type ViewMode uint8

const (
	// ViewImage shows the rasterized SVG viewport full-stage.
	ViewImage ViewMode = iota
	// ViewSource shows the validated <svg> XML source full-stage.
	ViewSource
	// ViewSplit shows the rasterized SVG and <svg> XML side-by-side.
	ViewSplit
)

// String returns a human-readable label for v.
func (v ViewMode) String() string {
	switch v {
	case ViewSource:
		return "SVG"
	case ViewSplit:
		return "Split"
	default:
		return "Image"
	}
}

// Config configures an interactive SVGPad Experience + Studio session.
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
	return &expTapPump{
		notify: make(chan struct{}, 1),
	}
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

type topPill struct {
	id       string
	startCol int
	endCol   int
}

type graphTopology struct {
	patchName    string
	modelSummary string
	promptNodeID string
	docNodeIDs   []string
	rasterIDs    []string
	coderIDs     []string
	visionIDs    []string
	criticGateID string
}

type docTelemetry struct {
	Valid     bool   `json:"valid"`
	Revision  uint64 `json:"revision"`
	ByteLen   int    `json:"byte_len"`
	UndoDepth int    `json:"undo_depth"`
	RedoDepth int    `json:"redo_depth"`
	Metadata  struct {
		TotalElements int        `json:"total_elements"`
		ViewBox       [4]float64 `json:"view_box"`
	} `json:"metadata"`
}

// Model is the root Bubble Tea v2 model combining SVGPad's ntlayout Experience
// UI with live Ctrl+G switching into Nebula Studio.
type Model struct {
	ctx          context.Context
	studio       *studio.Model
	inStudio     bool
	exportPrefix string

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

	currentSVG   string
	docMeta      docTelemetry
	lastLoggedRv uint64
	framesByNode map[string]*image.RGBA
	compositeImg *image.RGBA

	activityLog   []string
	liveStreams   map[string]string
	activeWorkers map[string]bool
	promptHistory []string
	historyIdx    int
	statusNotice  string
}

// New constructs a new SVGPad Experience + Studio root Model.
func New(ctx context.Context, cfg Config) (*Model, error) {
	if cfg.Studio == nil {
		return nil, fmt.Errorf("svgpad/app: Studio model is required")
	}
	doc, err := spec.ParseJSON(experienceLayoutJSON)
	if err != nil {
		return nil, fmt.Errorf("svgpad/app: parse layout spec: %w", err)
	}
	ctr, err := term.NewContainerFromSpec(doc, term.DefaultUnitPolicy())
	if err != nil {
		return nil, fmt.Errorf("svgpad/app: build layout container: %w", err)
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
		cols:          cols,
		rows:          rows,
		viewMode:      ViewImage,
		autoScroll:    true,
		pump:          newExpTapPump(),
		topo:          topo,
		framesByNode:  make(map[string]*image.RGBA),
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
		case "svg-image":
			m.imageNodeID = id
		case "svg-source":
			m.sourceNodeID = id
		case "stream":
			m.streamNodeID = id
		case "prompt":
			m.promptNodeID = id
		case "help-modal":
			m.helpNodeID = id
		}
	}

	ctr.SetSlotModel("svg-image", vpSlot)
	ctr.SetSlotModel("prompt-input", prSlot)
	ctr.SetSlotRenderer("topbar", m.renderTopBar)
	ctr.SetSlotRenderer("svg-source", m.renderSVGSourceSlot)
	ctr.SetSlotRenderer("agent-stream", m.renderStreamSlot)
	ctr.SetSlotRenderer("footer", m.renderFooterSlot)
	ctr.SetSlotRenderer("help-overlay", m.renderHelpModalSlot)
	ctr.SetFocus("prompt-input")

	m.syncBorderStyle()
	_ = ctr.Resize(cols, rows)

	if !m.inStudio {
		m.installExperienceTap()
	} else {
		m.studio.SetStatusBanner("Patchbay Mode · Press Ctrl+G to return to SVGPad Experience")
	}
	return m, nil
}

// InStudio reports whether the UI is currently showing the Nebula Studio patchbay.
func (m *Model) InStudio() bool {
	return m.inStudio
}

// ViewMode returns the active stage ViewMode in Experience Mode.
func (m *Model) ActiveViewMode() ViewMode {
	return m.viewMode
}

// HelpVisible reports whether the ? Help modal overlay is visible.
func (m *Model) HelpVisible() bool {
	return m.showHelp
}

// CurrentSVG returns the latest validated SVG XML string observed from the graph.
func (m *Model) CurrentSVG() string {
	return m.currentSVG
}

// Container returns the underlying ntlayout terminal Container for inspection/testing.
func (m *Model) Container() *term.Container {
	return m.ctr
}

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
	borderColor := lipgloss.Color("#334155")
	// Disable merged border pass while absolute-positioned help modal is open so
	// underlying grid junctions do not draw above the modal layer.
	m.ctr.SetBorderOptions(
		term.BorderRounded,
		lipgloss.NewStyle().Foreground(borderColor),
		!m.showHelp,
	)
}

// SetViewMode switches between Image, SVG Source, and Side-by-Side Split views.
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
	m.statusNotice = "Stage view: " + mode.String()
	return tea.Batch(cmds...)
}

// ToggleHelp shows or hides the absolute-positioned ? Help modal overlay.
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

// ToggleStudio switches live between SVGPad Experience Mode and Nebula Studio Patchbay.
func (m *Model) ToggleStudio() tea.Cmd {
	var cmds []tea.Cmd
	if !m.inStudio {
		m.inStudio = true
		if hcmd := m.viewportSlot.Hide(); hcmd != nil {
			cmds = append(cmds, hcmd)
		}
		// Restore Studio's viewport geometry and outlet tap.
		_, scmd := m.studio.Update(tea.WindowSizeMsg{Width: m.cols, Height: m.rows})
		if scmd != nil {
			cmds = append(cmds, scmd)
		}
		if ed := m.studio.Editor(); ed != nil && m.topo.promptNodeID != "" {
			ed.SelectNode(m.topo.promptNodeID)
		}
		m.studio.SetStatusBanner("Patchbay Mode · Press Ctrl+G to return to SVGPad Experience")
		return tea.Batch(cmds...)
	}

	m.inStudio = false
	// Collapse Studio's viewer (<76ch breakpoint) so Studio's internal surfacePic hides cleanly,
	// and explicitly hide Studio's vector editor picture while in Experience Mode.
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
	m.statusNotice = "Returned to Experience Mode (live patch synced)"
	return tea.Batch(cmds...)
}

func (m *Model) installExperienceTap() {
	eng := m.studio.Engine()
	if eng == nil {
		return
	}
	spec := eng.Spec()
	m.topo = inspectGraphTopology(spec)

	fullRes := make(map[string]bool)
	if spec != nil {
		for _, id := range spec.SortedNodeIDs() {
			fullRes[id] = true
		}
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

	// If an MCP client hot-reloaded the Studio engine while in Experience Mode,
	// re-assert our full-graph tap so newly added nodes stream into the UI.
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
		if ev.Frame != nil && slices.Contains(m.topo.rasterIDs, ev.NodeID) {
			m.framesByNode[ev.NodeID] = ev.Frame.RGBA()
			frameChanged = true
		} else if ev.Frame != nil && len(m.topo.rasterIDs) == 0 {
			m.framesByNode[ev.NodeID] = ev.Frame.RGBA()
			frameChanged = true
		}

		if slices.Contains(m.topo.docNodeIDs, ev.NodeID) {
			switch ev.Outlet {
			case "svg":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					m.currentSVG = s
				}
			case "error":
				if s, ok := ev.Value.StringVal(); ok && strings.TrimSpace(s) != "" {
					firstLine := strings.SplitN(strings.TrimSpace(s), "\n", 2)[0]
					m.appendActivity("⚠ Validation repair: " + firstLine)
				}
			case "meta":
				if raw, ok := ev.Value.JSON(); ok {
					var meta docTelemetry
					if json.Unmarshal(raw, &meta) == nil {
						m.docMeta = meta
						if meta.Valid && meta.Revision > 0 && meta.Revision != m.lastLoggedRv {
							m.lastLoggedRv = meta.Revision
							m.appendActivity(fmt.Sprintf("✓ %s rev #%d · %d elements (%d B)",
								ev.NodeID, meta.Revision, meta.Metadata.TotalElements, meta.ByteLen))
						}
					}
				}
			}
		}

		if slices.Contains(m.topo.coderIDs, ev.NodeID) {
			switch ev.Outlet {
			case "stream":
				if delta, ok := ev.Value.StringVal(); ok && delta != "" {
					m.activeWorkers[ev.NodeID] = true
					cur := m.liveStreams[ev.NodeID] + delta
					if len(cur) > 600 {
						cur = "…" + cur[len(cur)-599:]
					}
					m.liveStreams[ev.NodeID] = cur
				}
			case "svg":
				delete(m.activeWorkers, ev.NodeID)
				delete(m.liveStreams, ev.NodeID)
			case "usage":
				delete(m.activeWorkers, ev.NodeID)
				delete(m.liveStreams, ev.NodeID)
				if raw, ok := ev.Value.JSON(); ok {
					var u struct {
						Model string `json:"model"`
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
						m.appendActivity("👁 Vision critic: APPROVED ✓")
					} else if strings.TrimSpace(v.Critique) != "" {
						m.appendActivity("👁 Vision critique: " + strings.TrimSpace(v.Critique))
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
	label := "Generating (" + strings.Join(names, ", ") + ")…"
	m.viewportSlot.busyLabel = label
	m.promptSlot.hint = "⟳ Busy"
}

func (m *Model) buildStageImage() *image.RGBA {
	ordered := make([]*image.RGBA, 0, max(1, len(m.topo.rasterIDs)))
	for _, id := range m.topo.rasterIDs {
		if img := m.framesByNode[id]; img != nil {
			ordered = append(ordered, img)
		}
	}
	if len(ordered) == 0 {
		keys := make([]string, 0, len(m.framesByNode))
		for k := range m.framesByNode {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if img := m.framesByNode[k]; img != nil {
				ordered = append(ordered, img)
			}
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

// SubmitPrompt injects text into the graph's prompt source node (or triggers a bang when text is blank).
func (m *Model) SubmitPrompt(text string) {
	eng := m.studio.Engine()
	if eng == nil || m.topo.promptNodeID == "" {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		_ = eng.SendInput(m.ctx, m.topo.promptNodeID, "trigger", nebula.BangValue())
		m.appendActivity("⚡ Re-triggered prompt source")
		m.statusNotice = "Triggered generation"
		return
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
	m.statusNotice = "Generating SVG…"
}

// UndoDoc sends an undo event to all transform/svg-doc@1 nodes in the graph.
func (m *Model) UndoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "undo", nebula.BangValue())
	}
	m.statusNotice = "Undo SVG snapshot"
}

// RedoDoc sends a redo event to all transform/svg-doc@1 nodes in the graph.
func (m *Model) RedoDoc() {
	eng := m.studio.Engine()
	if eng == nil || len(m.topo.docNodeIDs) == 0 {
		return
	}
	for _, id := range m.topo.docNodeIDs {
		_ = eng.SendInput(m.ctx, id, "redo", nebula.BangValue())
	}
	m.statusNotice = "Redo SVG snapshot"
}

// ToggleCriticGate toggles the human-in-the-loop vision critic gate (if present in the patch).
func (m *Model) ToggleCriticGate() tea.Cmd {
	if m.topo.criticGateID == "" || m.studio.Editor() == nil {
		m.statusNotice = "No vision critic gate in current preset (try --preset svgpad-vision-loop)"
		return nil
	}
	nextOpen := !m.isCriticGateOpen()
	cmd, err := m.studio.Editor().ApplyEdits(nodegraph.SetParam(m.topo.criticGateID, "open", nextOpen))
	if err != nil {
		m.statusNotice = "Gate toggle error: " + err.Error()
		return nil
	}
	// Re-assert Experience tap after Studio's Commit callback syncs its tap.
	m.installExperienceTap()
	if nextOpen && m.compositeImg != nil {
		// Also forward the current frame immediately if a render already exists.
		if frm, fErr := nebula.NewRGBAFrame(m.compositeImg); fErr == nil {
			if val, vErr := nebula.FrameValue(frm); vErr == nil {
				_ = m.studio.Engine().SendInput(m.ctx, m.topo.criticGateID, "in", val)
			}
		}
	}
	stateWord := "CLOSED"
	if nextOpen {
		stateWord = "OPEN"
	}
	m.appendActivity(fmt.Sprintf("👁 Vision critic gate %s (%s)", m.topo.criticGateID, stateWord))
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

// ExportArtifacts writes <prefix>.svg and <prefix>.png to disk and returns the written paths.
func (m *Model) ExportArtifacts() (svgPath, pngPath string, err error) {
	prefix := m.exportPrefix
	if prefix == "" {
		prefix = m.topo.patchName
		if prefix == "" {
			prefix = "svgpad-export"
		}
	}
	if strings.TrimSpace(m.currentSVG) == "" && m.compositeImg == nil {
		return "", "", fmt.Errorf("nothing rendered yet to export")
	}
	if strings.TrimSpace(m.currentSVG) != "" {
		svgPath = prefix + ".svg"
		if wErr := os.WriteFile(svgPath, []byte(m.currentSVG), 0o644); wErr != nil {
			return "", "", wErr
		}
	}
	if m.compositeImg != nil {
		pngBytes, eErr := svgdoc.EncodePNG(m.compositeImg)
		if eErr != nil {
			return svgPath, "", eErr
		}
		pngPath = prefix + ".png"
		if wErr := os.WriteFile(pngPath, pngBytes, 0o644); wErr != nil {
			return svgPath, "", wErr
		}
	}
	summary := strings.TrimSpace(svgPath + " " + pngPath)
	m.appendActivity("💾 Exported " + summary)
	m.statusNotice = "Exported " + summary
	return svgPath, pngPath, nil
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case expTapWakeMsg:
		return m, tea.Batch(m.DrainEvents(), m.waitNextTapEvent())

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

	// Forward async/internal messages (Studio event pump, MCP remoteActionMsg,
	// ntpicture PresentedMsg, terminal capability replies) to both models.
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

	// Global modifier shortcuts work even while typing in the prompt box.
	switch k {
	case "f1":
		return m.ToggleHelp()
	case "f2", "ctrl+t":
		return m.SetViewMode((m.viewMode + 1) % 3)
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
		if _, _, err := m.ExportArtifacts(); err != nil {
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
			m.statusNotice = "Prompt blurred — press 1/2/3 view, ? help, / or Enter to edit prompt, q quit"
			return nil
		case "enter":
			m.SubmitPrompt(m.promptSlot.Value())
			return nil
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
		m.statusNotice = "Editing prompt — press Enter to generate"
		return m.promptSlot.Focus()
	case "1":
		return m.SetViewMode(ViewImage)
	case "2":
		return m.SetViewMode(ViewSource)
	case "3":
		return m.SetViewMode(ViewSplit)
	case "tab":
		return m.SetViewMode((m.viewMode + 1) % 3)
	case "b":
		m.SubmitPrompt("")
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
		if _, _, err := m.ExportArtifacts(); err != nil {
			m.statusNotice = "Export: " + err.Error()
		}
		return nil
	case "j", "down":
		m.scrollActiveText(1)
		return nil
	case "k", "up":
		m.scrollActiveText(-1)
		return nil
	case "pgdown":
		m.scrollActiveText(8)
		return nil
	case "pgup":
		m.scrollActiveText(-8)
		return nil
	case "home", "0":
		m.sourceScrl = 0
		m.ctr.SetScroll("svg-source", 0, 0)
		return nil
	}
	return nil
}

func (m *Model) handleExperienceMouse(msg tea.MouseMsg) tea.Cmd {
	ev := msg.Mouse()
	solved := m.ctr.Solved()

	if click, isClick := msg.(tea.MouseClickMsg); isClick && click.Button == tea.MouseLeft {
		if m.showHelp {
			if hRect, ok := solved.OuterRect(m.helpNodeID); !ok || !hRect.Contains(ev.X, ev.Y) {
				return m.ToggleHelp()
			}
			return nil
		}
		// Top bar pill clicks (row 0).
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
		// Clicking prompt slot re-focuses text input; clicking elsewhere blurs it.
		if pRect, ok := solved.OuterRect(m.promptNodeID); ok && pRect.Contains(ev.X, ev.Y) {
			m.ctr.SetFocus("prompt-input")
			_, ccmd := m.ctr.Update(msg)
			return tea.Batch(m.promptSlot.Focus(), ccmd)
		}
		m.promptSlot.Blur()
	}

	if wheel, isWheel := msg.(tea.MouseWheelMsg); isWheel {
		delta := 0
		switch wheel.Button {
		case tea.MouseWheelDown:
			delta = 3
		case tea.MouseWheelUp:
			delta = -3
		}
		if delta != 0 {
			if sRect, ok := solved.OuterRect(m.sourceNodeID); ok && sRect.Contains(ev.X, ev.Y) {
				m.sourceScrl = max(0, m.sourceScrl+delta)
				m.ctr.SetScroll("svg-source", 0, m.sourceScrl)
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
	case "img":
		return m.SetViewMode(ViewImage)
	case "svg":
		return m.SetViewMode(ViewSource)
	case "split":
		return m.SetViewMode(ViewSplit)
	case "undo":
		m.UndoDoc()
	case "redo":
		m.RedoDoc()
	case "critique":
		return m.ToggleCriticGate()
	case "export":
		if _, _, err := m.ExportArtifacts(); err != nil {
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
		m.ctr.SetScroll("svg-source", 0, m.sourceScrl)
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
		Background(lipgloss.Color("#38BDF8")).
		Padding(0, 1).
		Render("SVGPAD")

	type pillSpec struct {
		id     string
		label  string
		active bool
	}
	pills := []pillSpec{
		{id: "img", label: "1:Image", active: m.viewMode == ViewImage},
		{id: "svg", label: "2:SVG", active: m.viewMode == ViewSource},
		{id: "split", label: "3:Split", active: m.viewMode == ViewSplit},
		{id: "undo", label: fmt.Sprintf("↶Undo(%d)", m.docMeta.UndoDepth)},
		{id: "redo", label: "↷Redo"},
	}
	if m.topo.criticGateID != "" {
		open := m.isCriticGateOpen()
		lbl := "👁Critique:OFF"
		if open {
			lbl = "👁Critique:ON"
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

	if rem := w - curCol; rem > 6 {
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

func (m *Model) renderSVGSourceSlot(r term.CellRect) string {
	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("SVG SOURCE")
	if strings.TrimSpace(m.currentSVG) == "" {
		muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B")).Render("No SVG document yet — press Enter in the prompt bar.")
		return hdr + "\n" + muted
	}
	rawLines := strings.Split(strings.TrimRight(m.currentSVG, "\n"), "\n")
	meta := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).
		Render(fmt.Sprintf(" · %d lines · %d B · el:%d", len(rawLines), len(m.currentSVG), m.docMeta.Metadata.TotalElements))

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

	hdr := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("AGENT & GRAPH STREAM")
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
		all = append(all, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("⟳ "+k+" streaming:"))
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
	keyStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	okStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#4ADE80"))

	shortcuts := fmt.Sprintf("%s Gen · %s Image/SVG/Split · %s Undo/Redo · %s Export · %s Patchbay · %s Help",
		keyStyle.Render("Enter"),
		keyStyle.Render("F2/^T"),
		keyStyle.Render("^Z/^Y"),
		keyStyle.Render("^E"),
		keyStyle.Render("^G"),
		keyStyle.Render("F1/?"),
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

	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#38BDF8")).Render("SVGPAD EXPERIENCE — QUICK HELP")
	sub := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Render("Powered by Nebula + ntlayout (press Esc or ? to close)")
	k := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC"))
	d := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))

	lines := []string{
		title,
		sub,
		"",
		k.Render("Prompt & Generation"),
		d.Render("  Enter          Send prompt (or re-trigger when empty)"),
		d.Render("  ↑ / ↓          Browse prompt history"),
		d.Render("  Esc            Blur prompt for single-key shortcuts (/, Enter to focus)"),
		"",
		k.Render("Stage & Artifacts"),
		d.Render("  F2 / Ctrl+T    Cycle stage: [1:Image] → [2:SVG Source] → [3:Split]"),
		d.Render("  Ctrl+Z / Y     Undo / Redo validated SVG document snapshots"),
		d.Render("  F3 / Alt+K     Toggle Vision Critic Gate (in svgpad-vision-loop)"),
		d.Render("  Ctrl+E         Export <patch>.svg and <patch>.png to current directory"),
		"",
		k.Render("Live Nebula Patchbay"),
		d.Render("  Ctrl+G         Pop the hood into Nebula Studio (rewire live, Ctrl+G back)"),
		d.Render("  Ctrl+S         Save edited Nebula patch (.yaml)   │   Ctrl+C: Quit"),
	}

	box := lipgloss.NewStyle().
		Width(w).
		Height(h).
		MaxWidth(w).
		MaxHeight(h).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#38BDF8")).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
	return box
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
		t.patchName = "svgpad"
		t.modelSummary = "offline"
		return t
	}
	t.patchName = sp.Name
	if t.patchName == "" {
		t.patchName = "svgpad"
	}

	var coderLabels []string
	for _, id := range sp.SortedNodeIDs() {
		ns := sp.Nodes[id]
		switch ns.Type {
		case nodes.PromptSourceID:
			if t.promptNodeID == "" {
				t.promptNodeID = id
			}
		case nodes.SVGDocID:
			t.docNodeIDs = append(t.docNodeIDs, id)
		case nodes.SVGRasterID:
			t.rasterIDs = append(t.rasterIDs, id)
		case nodes.SVGCoderID:
			t.coderIDs = append(t.coderIDs, id)
			prov, _ := ns.Params["provider"].(string)
			mod, _ := ns.Params["model"].(string)
			if prov != "" && mod != "" {
				coderLabels = append(coderLabels, prov+"/"+mod)
			} else if mod != "" {
				coderLabels = append(coderLabels, mod)
			}
		case nodes.VisionCriticID:
			t.visionIDs = append(t.visionIDs, id)
		}
	}

	// Identify any transform/gate@1 wired into an agent/vision@1 node.
	for _, e := range sp.Edges {
		if slices.Contains(t.visionIDs, e.To.Node) {
			if src, ok := sp.Nodes[e.From.Node]; ok && src.Type == nodes.GateID {
				t.criticGateID = e.From.Node
				break
			}
		}
	}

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
