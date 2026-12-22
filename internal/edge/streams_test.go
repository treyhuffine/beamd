package edge

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dynamismlabs/beamd/internal/tunnel"
)

// gateSession is a client in a workspace, with room for streamCapacity streams.
func gateSession(slug string, streamCapacity int) *Session {
	return &Session{
		transport:      &admissionSession{done: make(chan struct{})},
		slug:           slug,
		workspaceKey:   slug,
		streamCapacity: streamCapacity,
	}
}

func mustAcquire(t *testing.T, g *streamGate, sess *Session, n int) {
	t.Helper()
	for i := range n {
		if err := g.acquire(t.Context(), sess, nil); err != nil {
			t.Fatalf("acquire %d for %q: %v", i+1, sess.slug, err)
		}
	}
}

// queue starts a request that has to wait, and reports how it ended.
func queue(t *testing.T, g *streamGate, sess *Session) <-chan error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- g.acquire(t.Context(), sess, nil) }()
	synctest.Wait()
	select {
	case err := <-result:
		t.Fatalf("request for %q did not wait: %v", sess.slug, err)
	default:
	}
	return result
}

func checkGateEmpty(t *testing.T, g *streamGate, sessions ...*Session) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.total != (slotCount{}) || len(g.workspaces) != 0 || len(g.turns) != 0 {
		t.Errorf("gate still holds total=%+v workspaces=%d turns=%d", g.total, len(g.workspaces), len(g.turns))
	}
	for _, s := range sessions {
		if s.streams != (slotCount{}) {
			t.Errorf("session in %q still holds %+v", s.slug, s.streams)
		}
	}
	if got := g.metrics.streamsWaiting.Load(); got != 0 {
		t.Errorf("waiting gauge = %d, want 0", got)
	}
}

func TestStreamGateNamesTheLimitThatRefused(t *testing.T) {
	tests := []struct {
		scope                     string
		total, workspace, session int
	}{
		{"global_stream", 1, 2, 2},
		{"workspace_stream", 2, 1, 2},
		{"session_stream", 2, 2, 1},
	}
	for _, tt := range tests {
		t.Run(tt.scope, func(t *testing.T) {
			g := newStreamGate(tt.total, tt.workspace, 0, newMetrics())
			sess := gateSession("acme", tt.session)
			mustAcquire(t, g, sess, 1)
			if err := g.acquire(t.Context(), sess, nil); !errors.Is(err, tunnel.ErrCapacity) {
				t.Fatalf("acquire over the limit = %v, want ErrCapacity", err)
			}
			for i, scope := range capacityScopeLabels {
				want := int64(0)
				if scope == tt.scope {
					want = 1
				}
				if got := g.metrics.capacityRejected[i].Load(); got != want {
					t.Errorf("rejections for %s = %d, want %d", scope, got, want)
				}
			}
			g.release(sess)
			checkGateEmpty(t, g, sess)
		})
	}
}

func TestStreamGateWaitsForAFreedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStreamGate(1, 1, 2*time.Second, newMetrics())
		sess := gateSession("acme", 1)
		mustAcquire(t, g, sess, 1)
		waiting := queue(t, g, sess)

		time.Sleep(1500 * time.Millisecond)
		g.release(sess)
		if err := <-waiting; err != nil {
			t.Fatalf("request that waited got %v, want the freed slot", err)
		}
		g.release(sess)
		checkGateEmpty(t, g, sess)
		if served := g.metrics.streamWaits[0].Load(); served != 1 {
			t.Errorf("served waits = %d, want 1", served)
		}
	})
}

func TestStreamGateWaitIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStreamGate(1, 1, 2*time.Second, newMetrics())
		sess := gateSession("acme", 1)
		mustAcquire(t, g, sess, 1)

		started := time.Now()
		if err := g.acquire(t.Context(), sess, nil); !errors.Is(err, tunnel.ErrCapacity) {
			t.Fatalf("acquire = %v, want ErrCapacity", err)
		}
		if waited := time.Since(started); waited != 2*time.Second {
			t.Errorf("waited %v, want 2s", waited)
		}
		g.release(sess)
		checkGateEmpty(t, g, sess)
	})
}

// Each limit also bounds its own line, so a flood is refused at once instead of
// piling up in memory.
func TestStreamGateLineIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStreamGate(10, 10, 2*time.Second, newMetrics())
		sess := gateSession("acme", 2)
		mustAcquire(t, g, sess, 2)
		first, second := queue(t, g, sess), queue(t, g, sess)

		started := time.Now()
		if err := g.acquire(t.Context(), sess, nil); !errors.Is(err, tunnel.ErrCapacity) {
			t.Fatalf("third waiter = %v, want ErrCapacity", err)
		}
		if waited := time.Since(started); waited != 0 {
			t.Errorf("third waiter was held for %v, want an immediate refusal", waited)
		}
		g.release(sess)
		g.release(sess)
		if err := errors.Join(<-first, <-second); err != nil {
			t.Fatalf("waiters in line: %v", err)
		}
		g.release(sess)
		g.release(sess)
		checkGateEmpty(t, g, sess)
	})
}

func TestStreamGateStopsWaitingWhenThereIsNoPoint(t *testing.T) {
	tests := []struct {
		name string
		stop func(cancel context.CancelFunc, sess *Session, shutdown chan struct{})
		want error
	}{
		{"visitor left", func(cancel context.CancelFunc, _ *Session, _ chan struct{}) { cancel() }, context.Canceled},
		{"client disconnected", func(_ context.CancelFunc, sess *Session, _ chan struct{}) {
			close(sess.transport.(*admissionSession).done)
		}, tunnel.ErrSessionClosed},
		{"edge shutting down", func(_ context.CancelFunc, _ *Session, shutdown chan struct{}) { close(shutdown) }, errShuttingDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newStreamGate(1, 1, 2*time.Second, newMetrics())
				sess := gateSession("acme", 1)
				mustAcquire(t, g, sess, 1)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				shutdown := make(chan struct{})
				result := make(chan error, 1)
				go func() { result <- g.acquire(ctx, sess, shutdown) }()
				synctest.Wait()

				started := time.Now()
				tt.stop(cancel, sess, shutdown)
				if err := <-result; !errors.Is(err, tt.want) {
					t.Fatalf("acquire = %v, want %v", err, tt.want)
				}
				if waited := time.Since(started); waited != 0 {
					t.Errorf("kept waiting for %v", waited)
				}
				g.release(sess)
				checkGateEmpty(t, g, sess)
			})
		})
	}
}

// One workspace asking for everything gets its share and no more, and the slots
// it can't have stay available to others.
func TestStreamGateKeepsRoomForOtherWorkspaces(t *testing.T) {
	g := newStreamGate(8, 6, 0, newMetrics())
	noisy := []*Session{gateSession("noisy", 4), gateSession("noisy", 4), gateSession("noisy", 4)}
	got := 0
	for _, sess := range noisy {
		for range 4 {
			if g.acquire(t.Context(), sess, nil) == nil {
				got++
			}
		}
	}
	if got != 6 {
		t.Fatalf("noisy workspace got %d slots across its clients, want its limit of 6", got)
	}
	mustAcquire(t, g, gateSession("quiet", 4), 2)
}

// With the edge full, freed slots go round the workspaces in turn, so a long
// line in one of them doesn't make the others wait behind it.
func TestStreamGateServesWorkspacesInTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStreamGate(4, 4, time.Minute, newMetrics())
		noisy, quiet, other := gateSession("noisy", 10), gateSession("quiet", 10), gateSession("other", 10)
		mustAcquire(t, g, noisy, 4)

		var mu sync.Mutex
		var served []string
		start := func(sess *Session) {
			go func() {
				if g.acquire(t.Context(), sess, nil) == nil {
					mu.Lock()
					served = append(served, sess.slug)
					mu.Unlock()
				}
			}()
			synctest.Wait()
		}
		start(noisy)
		start(noisy)
		start(noisy)
		start(quiet)
		// One waiter is left out: the edge-wide line holds 4.
		for range 2 {
			g.release(noisy)
			synctest.Wait()
		}
		if len(served) != 2 || served[0] != "noisy" || served[1] != "quiet" {
			t.Fatalf("served %v, want noisy then quiet", served)
		}
		start(other)
		g.release(noisy)
		synctest.Wait()
		g.release(noisy)
		synctest.Wait()
		if len(served) != 4 || served[2] != "noisy" || served[3] != "other" {
			t.Fatalf("served %v, want noisy, quiet, noisy, other", served)
		}
		// Let the last waiter through and give everything back.
		g.release(noisy)
		synctest.Wait()
		g.release(noisy)
		g.release(noisy)
		g.release(quiet)
		g.release(other)
		checkGateEmpty(t, g, noisy, quiet, other)
	})
}

// A waiter blocked by its own session's limit must not hold up others.
func TestStreamGateSkipsWaitersThatCannotRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStreamGate(3, 3, time.Minute, newMetrics())
		full, free := gateSession("acme", 1), gateSession("acme", 2)
		mustAcquire(t, g, full, 1)
		mustAcquire(t, g, free, 2)
		stuck := queue(t, g, full)
		next := queue(t, g, free)
		g.release(free)
		if err := <-next; err != nil {
			t.Fatalf("waiter with room = %v, want a slot", err)
		}
		select {
		case err := <-stuck:
			t.Fatalf("waiter on a full session finished with %v", err)
		default:
		}
		g.release(full)
		if err := <-stuck; err != nil {
			t.Fatalf("waiter after its session freed up = %v", err)
		}
		g.release(full)
		g.release(free)
		g.release(free)
		checkGateEmpty(t, g, full, free)
	})
}

func TestStreamGateStaysConsistentUnderChurn(t *testing.T) {
	g := newStreamGate(8, 6, 2*time.Millisecond, newMetrics())
	sessions := []*Session{gateSession("a", 4), gateSession("a", 4), gateSession("b", 4), gateSession("c", 4)}
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			sess := sessions[i%len(sessions)]
			for n := range 100 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(1+n%4)*time.Millisecond)
				if g.acquire(ctx, sess, nil) == nil {
					if active := g.activeCount(); active > 8 {
						t.Errorf("%d streams active, limit is 8", active)
					}
					g.release(sess)
				}
				cancel()
			}
		})
	}
	wg.Wait()
	checkGateEmpty(t, g, sessions...)
}

func TestStreamGateSharesCapacityAcrossAliases(t *testing.T) {
	g := newStreamGate(3, 1, 0, newMetrics())
	old, current, other := gateSession("acme", 2), gateSession("acmeinc", 2), gateSession("other", 2)
	old.workspaceKey, current.workspaceKey = "id:team", "id:team"
	mustAcquire(t, g, old, 1)
	if err := g.acquire(t.Context(), current, nil); !errors.Is(err, tunnel.ErrCapacity) {
		t.Fatalf("primary slug while alias is busy = %v, want ErrCapacity", err)
	}
	mustAcquire(t, g, other, 1)
	g.release(old)
	mustAcquire(t, g, current, 1)
	g.release(current)
	g.release(other)
	checkGateEmpty(t, g, old, current, other)
}
