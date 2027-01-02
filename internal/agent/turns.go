// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"nimbleterminal.dev/nebula"
	nodegraph "nimbleterminal.dev/ntnodegraph"
)

// Turns follows the turns of a graph's agent nodes, so that RunOnce can tell
// when they have finished. An agent node gets it from FollowTurns. All methods
// work on a nil *Turns, and do nothing.
type Turns struct {
	mu     sync.Mutex
	queued []func() bool // one for each agent: whether a turn waits to begin
	active int
	begun  int
	ended  int
	err    error
	change chan struct{}
}

type turnsKey struct{}

// FollowTurns is called by an agent node when it starts to run. Queued reports
// whether the node has a turn waiting. The result is nil unless the graph runs
// in RunOnce.
func FollowTurns(ctx context.Context, queued func() bool) *Turns {
	t, _ := ctx.Value(turnsKey{}).(*Turns)
	if t != nil {
		t.mu.Lock()
		t.queued = append(t.queued, queued)
		t.mu.Unlock()
	}
	return t
}

// Begin says that the agent has taken a turn from its queue.
func (t *Turns) Begin() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.active++
	t.begun++
	t.mu.Unlock()
}

// End says that the turn is over, and everything it made was emitted. Err is
// why it failed, or nil.
func (t *Turns) End(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.active--
	t.ended++
	if t.err == nil && !errors.Is(err, context.Canceled) {
		t.err = err
	}
	t.mu.Unlock()
	select {
	case t.change <- struct{}{}:
	default:
	}
}

// state returns whether the agents have had turns and have no more to do, how
// many turns have begun, and why the first one to fail did.
func (t *Turns) state() (idle bool, begun int, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	idle = t.ended > 0 && t.active == 0 &&
		!slices.ContainsFunc(t.queued, func(queued func() bool) bool { return queued() })
	return idle, t.begun, t.err
}

// Clock is the clock of an engine that RunOnce runs. Stopping it ends the run
// between two frames. Engine.Stop would also cancel a frame that is being
// drawn, and the node that draws it would report an error.
type Clock struct {
	ticker *nebula.TickerClock
	stop   chan struct{}
}

// NewClock returns a clock that ticks fps times a second.
func NewClock(fps float64) (*Clock, error) {
	ticker, err := nebula.NewTickerClock(fps)
	if err != nil {
		return nil, err
	}
	return &Clock{ticker, make(chan struct{})}, nil
}

// Start implements nebula.Clock.
func (c *Clock) Start(ctx context.Context) <-chan nebula.FrameTick {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		select {
		case <-c.stop:
		case <-ctx.Done():
		}
	}()
	return c.ticker.Start(ctx)
}

// RunOnce runs eng until its agents have finished, repairs included, and their
// work has been drawn. It returns an error as soon as a turn fails. Eng must
// use clock, and can run only once.
//
// Nebula's StopAfterFirstRender is not enough for a graph with an agent. A
// model that works in steps has its first step drawn long before its last, some
// surfaces draw before there is any work to show, and after a failed turn there
// may never be a picture. Use it only if StartsTurn is false.
func RunOnce(ctx context.Context, eng *nebula.Engine, clock *Clock) error {
	turns := &Turns{change: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.WithValue(ctx, turnsKey{}, turns))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		turns.waitUntilDrawn(ctx, eng)
		close(clock.stop)
	}()
	err := eng.Run(ctx)
	cancel()
	<-stopped
	if _, _, turnErr := turns.state(); turnErr != nil {
		return turnErr
	}
	return err
}

// waitUntilDrawn returns when a turn has failed, when the agents are idle and
// their work has been drawn, or when ctx ends.
func (t *Turns) waitUntilDrawn(ctx context.Context, eng *nebula.Engine) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.change:
		}
		// The last output may still be on its way, and may start a repair.
		if _, _, err := t.state(); err != nil || eng.Barrier(ctx) != nil {
			return
		}
		idle, begun, _ := t.state()
		if !idle || !waitFrames(ctx, eng, 3) {
			continue
		}
		if idle, now, err := t.state(); err != nil || idle && now == begun {
			return
		}
	}
}

// waitFrames waits until eng has finished n more frames. The first may have
// started before the call.
func waitFrames(ctx context.Context, eng *nebula.Engine, n uint64) bool {
	end := eng.Stats().Frames + n
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for eng.Stats().Frames < end {
		select {
		case <-ctx.Done():
			return false
		case <-poll.C:
		}
	}
	return true
}

// StartsTurn reports whether spec gives one of its agents a prompt when it
// starts to run.
func StartsTurn(spec *nodegraph.Spec, cat *nebula.Catalog) bool {
	return slices.ContainsFunc(spec.Edges, func(e nodegraph.EdgeSpec) bool {
		from, to := spec.Nodes[e.From.Node], spec.Nodes[e.To.Node]
		if from.Type.String() != "source/prompt@1" || to.Type.Namespace != nodegraph.NamespaceAgent {
			return false
		}
		desc, ok := cat.Lookup(to.Type)
		if !ok || !desc.IsInletHot(e.To.Port) {
			return false
		}
		if initial, ok := from.Params["emit_initial"].(bool); ok && !initial {
			return false
		}
		prompt, ok := from.Params["prompt"].(string)
		return !ok || strings.TrimSpace(prompt) != ""
	})
}
