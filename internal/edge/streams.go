package edge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/dynamismlabs/beamd/internal/tunnel"
)

var errShuttingDown = errors.New("edge shutting down")

// streamGate hands out data-stream slots. A slot counts against three limits at
// once: the client session, its workspace, and the whole edge. When any of them
// is full the request waits briefly in line, so a burst is absorbed instead of
// failing.
//
// Fairness is by workspace. When an edge slot frees up, workspaces with someone
// waiting take turns, so a workspace with a long line doesn't delay the others.
// Each limit also bounds how many requests may wait on it.
type streamGate struct {
	maxTotal     int
	maxWorkspace int
	wait         time.Duration // 0 means never wait
	metrics      *metrics

	mu         sync.Mutex
	total      slotCount
	workspaces map[string]*workspaceStreams
	turns      []*workspaceStreams // workspaces with waiters, next to serve first
}

type slotCount struct{ active, waiting int }

type workspaceStreams struct {
	key string
	slotCount
	line []*streamWaiter // oldest first
}

type streamWaiter struct {
	session *Session
	granted bool
	ready   chan struct{}
}

func newStreamGate(maxTotal, maxWorkspace int, wait time.Duration, m *metrics) *streamGate {
	return &streamGate{
		maxTotal:     maxTotal,
		maxWorkspace: maxWorkspace,
		wait:         wait,
		metrics:      m,
		workspaces:   make(map[string]*workspaceStreams),
	}
}

// acquire takes a slot for a request on sess, waiting up to g.wait for one. It
// returns tunnel.ErrCapacity when there is no room to run or to wait.
func (g *streamGate) acquire(ctx context.Context, sess *Session, shutdown <-chan struct{}) error {
	g.mu.Lock()
	ws := g.workspaces[sess.workspaceKey]
	if ws == nil {
		ws = &workspaceStreams{key: sess.workspaceKey}
		g.workspaces[sess.workspaceKey] = ws
	}
	// release always hands a freed slot to someone who can use it, so if there
	// is room now, nobody in line could have taken it.
	full := g.fullLocked(ws, sess, func(c slotCount) int { return c.active })
	if full == "" {
		g.takeLocked(ws, sess)
		g.mu.Unlock()
		return nil
	}
	if g.wait <= 0 || g.fullLocked(ws, sess, func(c slotCount) int { return c.waiting }) != "" {
		g.forgetLocked(ws)
		g.mu.Unlock()
		g.metrics.recordCapacityRejection(full)
		return tunnel.ErrCapacity
	}
	w := &streamWaiter{session: sess, ready: make(chan struct{})}
	g.joinLocked(ws, w)
	g.mu.Unlock()

	started := time.Now()
	timer := time.NewTimer(g.wait)
	defer timer.Stop()
	var err error
	select {
	case <-w.ready:
	case <-timer.C:
		err = tunnel.ErrCapacity
	case <-ctx.Done():
		err = ctx.Err()
	case <-sess.transport.Done():
		err = tunnel.ErrSessionClosed
	case <-shutdown:
		err = errShuttingDown
	}
	if err != nil {
		g.mu.Lock()
		switch {
		case !w.granted:
			g.leaveLocked(ws, w)
			g.forgetLocked(ws)
		case errors.Is(err, tunnel.ErrCapacity):
			err = nil // the slot came just as time ran out; use it
		default:
			g.releaseLocked(ws, sess)
		}
		g.mu.Unlock()
	}
	g.metrics.recordStreamWait(time.Since(started), err)
	if errors.Is(err, tunnel.ErrCapacity) {
		g.metrics.recordCapacityRejection(full)
	}
	return err
}

func (g *streamGate) release(sess *Session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releaseLocked(g.workspaces[sess.workspaceKey], sess)
}

// fullLocked names the first limit with no room left for what count measures,
// or returns "" when there is room.
func (g *streamGate) fullLocked(ws *workspaceStreams, sess *Session, count func(slotCount) int) string {
	switch {
	case count(sess.streams) >= sess.streamCapacity:
		return "session_stream"
	case count(ws.slotCount) >= g.maxWorkspace:
		return "workspace_stream"
	case count(g.total) >= g.maxTotal:
		return "global_stream"
	}
	return ""
}

func (g *streamGate) takeLocked(ws *workspaceStreams, sess *Session) {
	g.total.active++
	ws.active++
	sess.streams.active++
}

func (g *streamGate) releaseLocked(ws *workspaceStreams, sess *Session) {
	g.total.active--
	ws.active--
	sess.streams.active--
	g.serveNextLocked()
	g.forgetLocked(ws)
}

// serveNextLocked gives the slot that was just freed to the first request that
// can use it, going round the workspaces in turn.
func (g *streamGate) serveNextLocked() {
	if g.total.active >= g.maxTotal {
		return
	}
	for _, ws := range g.turns {
		if ws.active >= g.maxWorkspace {
			continue
		}
		for _, w := range ws.line {
			if w.session.streams.active >= w.session.streamCapacity {
				continue
			}
			g.leaveLocked(ws, w)
			if len(ws.line) > 0 { // back of the queue until the others have had a turn
				g.turns = slices.DeleteFunc(g.turns, func(t *workspaceStreams) bool { return t == ws })
				g.turns = append(g.turns, ws)
			}
			g.takeLocked(ws, w.session)
			w.granted = true
			close(w.ready)
			return
		}
	}
}

func (g *streamGate) joinLocked(ws *workspaceStreams, w *streamWaiter) {
	if len(ws.line) == 0 {
		g.turns = append(g.turns, ws)
	}
	ws.line = append(ws.line, w)
	g.total.waiting++
	ws.waiting++
	w.session.streams.waiting++
	g.metrics.streamsWaiting.Add(1)
}

func (g *streamGate) leaveLocked(ws *workspaceStreams, w *streamWaiter) {
	ws.line = slices.DeleteFunc(ws.line, func(other *streamWaiter) bool { return other == w })
	if len(ws.line) == 0 {
		g.turns = slices.DeleteFunc(g.turns, func(t *workspaceStreams) bool { return t == ws })
	}
	g.total.waiting--
	ws.waiting--
	w.session.streams.waiting--
	g.metrics.streamsWaiting.Add(-1)
}

func (g *streamGate) forgetLocked(ws *workspaceStreams) {
	if ws.slotCount == (slotCount{}) {
		delete(g.workspaces, ws.key)
	}
}

func (g *streamGate) activeCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.total.active
}
