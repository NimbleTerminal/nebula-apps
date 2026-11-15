// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package svgdoc provides a thread-safe SVG document buffer with undo/redo
// history, small-model <svg> code extraction, strict XML + oksvg/ntsvg
// validation with line-numbered diagnostics, pure-Go RGBA8 rasterization, and
// Fantasy tool builders for Nebula's svgpad nodes.
package svgdoc

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

const defaultMaxHistory = 64

// DraftOption configures a Draft instance.
type DraftOption func(*Draft)

// WithMaxHistory sets the maximum number of undo snapshots retained by Draft.
func WithMaxHistory(n int) DraftOption {
	return func(d *Draft) {
		if n > 0 {
			d.maxHistory = n
		}
	}
}

// WithInitialSVG seeds Draft with existing SVG markup prior to any mutations
// without firing OnMutate.
func WithInitialSVG(svg string) DraftOption {
	return func(d *Draft) {
		d.buf = svg
	}
}

// WithOnMutate registers a hook invoked outside Draft's mutex after every
// mutating edit (Set, Append, Replace, ReplaceLines, Undo, Redo, Clear).
// Nebula's agent/svg-coder@1 uses this to stream intermediate SVG drafts onto
// downstream raster/viewport wires on each tool call.
func WithOnMutate(fn func(snapshot string, rev uint64)) DraftOption {
	return func(d *Draft) {
		d.onMutate = fn
	}
}

// Draft is a concurrency-safe SVG document buffer shared between streaming LLM
// tool invocations and Nebula's coordinator/surface readers.
type Draft struct {
	mu         sync.Mutex
	buf        string
	rev        uint64
	undoStack  []string
	redoStack  []string
	maxHistory int
	onMutate   func(snapshot string, rev uint64)
}

// NewDraft creates an empty Draft with the supplied options.
func NewDraft(opts ...DraftOption) *Draft {
	d := &Draft{
		maxHistory: defaultMaxHistory,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d
}

// Snapshot returns the current SVG markup string.
func (d *Draft) Snapshot() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.buf
}

// Bytes returns a fresh byte copy of the current SVG markup.
func (d *Draft) Bytes() []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []byte(d.buf)
}

// Revision returns the monotonic edit counter incremented on each mutation.
func (d *Draft) Revision() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.rev
}

// IsEmpty reports whether the draft contains no non-whitespace characters.
func (d *Draft) IsEmpty() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.TrimSpace(d.buf) == ""
}

// HistoryDepth returns the current undo and redo stack lengths.
func (d *Draft) HistoryDepth() (undoCount, redoCount int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.undoStack), len(d.redoStack)
}

func (d *Draft) pushUndoLocked() {
	d.undoStack = append(d.undoStack, d.buf)
	if len(d.undoStack) > d.maxHistory {
		excess := len(d.undoStack) - d.maxHistory
		d.undoStack = slices.Clone(d.undoStack[excess:])
	}
	d.redoStack = d.redoStack[:0]
}

func (d *Draft) notify(snap string, rev uint64) {
	if d.onMutate != nil {
		d.onMutate(snap, rev)
	}
}

// Reset clears the buffer unconditionally for a new turn while preserving undo
// history if prior content existed.
func (d *Draft) Reset() {
	d.mu.Lock()
	if d.buf == "" {
		d.mu.Unlock()
		return
	}
	d.pushUndoLocked()
	d.buf = ""
	d.rev++
	rev := d.rev
	d.mu.Unlock()
	d.notify("", rev)
}

// Set replaces the entire SVG document if different from the current content,
// recording an undo snapshot and firing OnMutate. Returns true if changed.
func (d *Draft) Set(svg string) bool {
	d.mu.Lock()
	if d.buf == svg {
		d.mu.Unlock()
		return false
	}
	if d.buf != "" || len(d.undoStack) > 0 {
		d.pushUndoLocked()
	}
	d.buf = svg
	d.rev++
	snap, rev := d.buf, d.rev
	d.mu.Unlock()
	d.notify(snap, rev)
	return true
}

// Undo restores the previous snapshot on the undo stack.
func (d *Draft) Undo() (string, bool) {
	d.mu.Lock()
	if len(d.undoStack) == 0 {
		snap := d.buf
		d.mu.Unlock()
		return snap, false
	}
	prev := d.undoStack[len(d.undoStack)-1]
	d.undoStack = d.undoStack[:len(d.undoStack)-1]
	d.redoStack = append(d.redoStack, d.buf)
	d.buf = prev
	d.rev++
	snap, rev := d.buf, d.rev
	d.mu.Unlock()
	d.notify(snap, rev)
	return snap, true
}

// Redo re-applies the most recently undone snapshot.
func (d *Draft) Redo() (string, bool) {
	d.mu.Lock()
	if len(d.redoStack) == 0 {
		snap := d.buf
		d.mu.Unlock()
		return snap, false
	}
	next := d.redoStack[len(d.redoStack)-1]
	d.redoStack = d.redoStack[:len(d.redoStack)-1]
	d.undoStack = append(d.undoStack, d.buf)
	d.buf = next
	d.rev++
	snap, rev := d.buf, d.rev
	d.mu.Unlock()
	d.notify(snap, rev)
	return snap, true
}

// Clear empties the draft only if it is already empty; once populated, models
// are guided to make targeted fixes via Replace or ReplaceLines rather than
// wiping their progress mid-turn.
func (d *Draft) Clear() error {
	d.mu.Lock()
	if strings.TrimSpace(d.buf) != "" {
		lines := strings.Count(d.buf, "\n") + 1
		d.mu.Unlock()
		return fmt.Errorf(
			"the draft already has content (%d lines); clearing is disabled mid-job. Fix specific issues with svg_replace or svg_replace_lines (you may replace all %d lines in one svg_replace_lines call)",
			lines, lines,
		)
	}
	d.buf = ""
	d.mu.Unlock()
	return nil
}

// Append appends chunk to the end of the draft.
func (d *Draft) Append(chunk string) {
	if chunk == "" {
		return
	}
	d.mu.Lock()
	d.pushUndoLocked()
	d.buf += chunk
	d.rev++
	snap, rev := d.buf, d.rev
	d.mu.Unlock()
	d.notify(snap, rev)
}

// Replace replaces the first occurrence of target with repl.
func (d *Draft) Replace(target, repl string) error {
	if target == "" {
		return fmt.Errorf("target substring must not be empty")
	}
	d.mu.Lock()
	if !strings.Contains(d.buf, target) {
		d.mu.Unlock()
		return fmt.Errorf("target substring not found in draft")
	}
	d.pushUndoLocked()
	d.buf = strings.Replace(d.buf, target, repl, 1)
	d.rev++
	snap, rev := d.buf, d.rev
	d.mu.Unlock()
	d.notify(snap, rev)
	return nil
}

// ReplaceLines replaces 1-indexed inclusive line range [start, end] with repl.
func (d *Draft) ReplaceLines(start, end int, repl string) error {
	d.mu.Lock()
	lines := strings.Split(d.buf, "\n")
	if start < 1 || end < 1 || start > len(lines) || end > len(lines) || start > end {
		total := len(lines)
		d.mu.Unlock()
		return fmt.Errorf("line range %d-%d is invalid. Total lines in file: %d", start, end, total)
	}
	d.pushUndoLocked()
	out := make([]string, 0, len(lines)-(end-start)+1)
	out = append(out, lines[:start-1]...)
	out = append(out, repl)
	out = append(out, lines[end:]...)
	d.buf = strings.Join(out, "\n")
	d.rev++
	snap, rev := d.buf, d.rev
	d.mu.Unlock()
	d.notify(snap, rev)
	return nil
}

// Read formats 1-indexed inclusive lines [start, end] with "NNN | " prefixes.
func (d *Draft) Read(start, end int) string {
	d.mu.Lock()
	snap := d.buf
	d.mu.Unlock()
	return NumberedLines(snap, start, end)
}
