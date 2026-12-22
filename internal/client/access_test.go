package client

import (
	"bufio"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/proto"
	"github.com/dynamismlabs/beamd/internal/tunnel"
)

func TestJitterRespectsRetryCeiling(t *testing.T) {
	for _, tt := range []struct{ delay, ceiling, low, high time.Duration }{
		{time.Second, DefaultReconnectMax, 750 * time.Millisecond, 1250 * time.Millisecond},
		{DefaultReconnectMax, DefaultReconnectMax, 22500 * time.Millisecond, 30 * time.Second},
		{DefaultAccessRetry, DefaultAccessRetry, 225 * time.Second, 5 * time.Minute},
		{time.Second, time.Nanosecond, time.Nanosecond, time.Nanosecond},
	} {
		for range 100 {
			if got := jitter(tt.delay, tt.ceiling); got < tt.low || got > tt.high {
				t.Fatalf("jitter(%v, %v) = %v, want %v to %v", tt.delay, tt.ceiling, got, tt.low, tt.high)
			}
		}
	}
}

// problems records what the client tells the person watching it.
type problems struct {
	mu  sync.Mutex
	all []string
}

func (p *problems) add(problem string) {
	p.mu.Lock()
	p.all = append(p.all, problem)
	p.mu.Unlock()
}

func (p *problems) wait(t *testing.T, n int) []string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		all := slices.Clone(p.all)
		p.mu.Unlock()
		if len(all) >= n {
			return all
		}
		if time.Now().After(deadline) {
			t.Fatalf("client reported %q, want %d reports", all, n)
		}
	}
}

// Over QUIC the close can overtake the message on the control stream, so the
// reason must be found in either place. Over TCP a close carries none, and an
// ordinary disconnect must not be mistaken for ended access.
func TestAccessEndedReason(t *testing.T) {
	done := make(chan struct{})
	close(done)
	tests := []struct {
		name        string
		fromControl string
		close       tunnel.CloseInfo
		want        string
	}{
		{"message on the control stream", "revoked", tunnel.CloseInfo{Reason: "normal"}, "revoked"},
		{"only the QUIC close arrived", "", tunnel.CloseInfo{Remote: true, CodeValid: true, Code: tunnel.CloseAuth, Reason: "revoked"}, "revoked"},
		{"network drop", "", tunnel.CloseInfo{Reason: "network"}, ""},
		{"edge shutting down", "", tunnel.CloseInfo{Remote: true, CodeValid: true, Code: tunnel.CloseShutdown, Reason: "edge shutting down"}, ""},
		{"closed from this side", "", tunnel.CloseInfo{CodeValid: true, Code: tunnel.CloseAuth, Reason: "local"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := newSelectionTestSession(tunnel.KindQUIC, make(chan string, 1))
			transport.setCloseInfo(tt.close)
			s := &session{transport: transport, controlDone: done, accessEnded: tt.fromControl}
			if got := accessEndedReason(s); got != tt.want {
				t.Errorf("accessEndedReason = %q, want %q", got, tt.want)
			}
		})
	}
}

// Edges before 0.0.12 answer bad_token to a revoked client that reconnects, and
// also while they can't reach the web app. The client must slow down, but start
// quickly enough to get back in after a short outage.
func TestRefusedReconnectsSlowDown(t *testing.T) {
	var refusing atomic.Bool
	fe := newFakeEdgeWithHello(t, func(proto.Hello) *proto.Error {
		if refusing.Load() {
			return &proto.Error{Type: proto.TypeError, Code: proto.CodeBadToken, Message: "invalid token"}
		}
		return nil
	})
	var seen problems
	dialFake(t, fe.fakeEdge, Options{
		ReconnectInitial: 20 * time.Millisecond, ReconnectMax: 40 * time.Millisecond,
		AccessRetry: 400 * time.Millisecond, OnAccessChange: seen.add,
	})
	refusing.Store(true)
	fe.dropAll(t)

	if got := seen.wait(t, 1); got[0] != "invalid token" {
		t.Fatalf("reported %q", got)
	}
	// 20, 40, 80, 160, 320, 400, 400... give or take the jitter. At the ordinary
	// 40 ms ceiling there would be about 25 tries in this second.
	before := fe.connCount()
	time.Sleep(time.Second)
	if tries := fe.connCount() - before; tries > 10 {
		t.Errorf("%d tries in a second, want the wait to keep growing", tries)
	}

	refusing.Store(false)
	if got := seen.wait(t, 2); len(got) != 2 || got[1] != "" {
		t.Errorf("reported %q, want one problem and then its end", got)
	}
}

// lateWriteSession reports every write as failed once the edge has closed, as
// yamux can when the close arrives before the writer hears that it succeeded.
type lateWriteSession struct{ tunnel.Session }

func (s lateWriteSession) OpenStream(ctx context.Context) (tunnel.Stream, error) {
	stream, err := s.Session.OpenStream(ctx)
	return lateWriteStream{Stream: stream, done: s.Done()}, err
}

type lateWriteStream struct {
	tunnel.Stream
	done <-chan struct{}
}

func (s lateWriteStream) Write(p []byte) (int, error) {
	if _, err := s.Stream.Write(p); err != nil {
		return 0, err
	}
	<-s.done
	return 0, tunnel.ErrSessionClosed
}

func TestRefusalSurvivesCloseDuringHello(t *testing.T) {
	refusal := &proto.Error{Type: proto.TypeError, Code: proto.CodeOverLimit, Message: "too many clients"}
	for _, tc := range []struct {
		name   string
		answer bool
	}{{"answered", true}, {"closed without an answer", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			clientConn, edgeConn := net.Pipe()
			transport, err := tunnel.NewYamuxClient(clientConn, 0)
			if err != nil {
				t.Fatal(err)
			}
			edge, err := tunnel.NewYamuxServer(edgeConn, 0)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				defer func() { _ = edge.CloseWithError(tunnel.CloseCapacity, "") }()
				control, err := edge.AcceptStream(ctx)
				if err != nil {
					return
				}
				if _, _, err := proto.Read(bufio.NewReader(control)); err == nil && tc.answer {
					_ = proto.Write(control, refusal)
				}
			}()

			_, _, err = (&Client{}).negotiateCandidate(ctx, lateWriteSession{transport})
			if err == nil || ctx.Err() != nil {
				t.Fatalf("negotiateCandidate = %v (context: %v), want a prompt failure", err, ctx.Err())
			}
			var rejection *helloRejection
			if got := errors.As(err, &rejection); got != tc.answer {
				t.Fatalf("negotiateCandidate = %v, want a refusal: %v", err, tc.answer)
			}
			if tc.answer && (rejection.code != refusal.Code || rejection.message != refusal.Message) {
				t.Errorf("rejection = %+v, want %+v", rejection, refusal)
			}
		})
	}
}

// An edge that can't check credentials right now is a passing problem: keep the
// ordinary pace and don't tell anyone their access ended.
func TestUnavailableCheckIsNotAnAccessProblem(t *testing.T) {
	var refusing atomic.Bool
	fe := newFakeEdgeWithHello(t, func(proto.Hello) *proto.Error {
		if refusing.Load() {
			return &proto.Error{Type: proto.TypeError, Code: proto.CodeAuthUnavailable, Message: "try again"}
		}
		return nil
	})
	var seen problems
	c := dialFake(t, fe.fakeEdge, Options{
		ReconnectInitial: 10 * time.Millisecond, ReconnectMax: 20 * time.Millisecond,
		AccessRetry: time.Hour, OnAccessChange: seen.add,
	})
	refusing.Store(true)
	fe.dropAll(t)
	before := fe.connCount()
	for deadline := time.Now().Add(5 * time.Second); fe.connCount() < before+5; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("client stopped trying at its ordinary pace")
		}
	}
	refusing.Store(false)
	for deadline := time.Now().Add(5 * time.Second); !c.IsHealthy(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("client did not come back")
		}
	}
	if len(seen.all) != 0 {
		t.Errorf("reported %q for a temporary problem", seen.all)
	}
}

func TestHelloRejectionFromUnavailableClose(t *testing.T) {
	err := helloRejectionFromCloseInfo(tunnel.CloseInfo{
		Remote: true, CodeValid: true, Code: tunnel.CloseUnavailable, Reason: "try again",
	})
	if err == nil || !strings.Contains(err.Error(), "auth_unavailable — try again") {
		t.Errorf("error = %v", err)
	}
}

// fakeEdgeWithHello is a fake edge that may refuse a hello, and can drop
// everyone who got in.
type fakeEdgeWithHello struct {
	*fakeEdge
	mu       sync.Mutex
	sessions []tunnel.Session
}

func newFakeEdgeWithHello(t *testing.T, refuse func(proto.Hello) *proto.Error) *fakeEdgeWithHello {
	t.Helper()
	fe := &fakeEdgeWithHello{}
	fe.fakeEdge = newFakeEdge(t, func(_ tunnel.Stream, sess tunnel.Session, _ *bufio.Reader, _ proto.Hello) {
		fe.mu.Lock()
		fe.sessions = append(fe.sessions, sess)
		fe.mu.Unlock()
		<-sess.Done()
	})
	fe.fakeEdge.mu.Lock()
	fe.fakeEdge.refuse = refuse
	fe.fakeEdge.mu.Unlock()
	return fe
}

// dropAll disconnects everyone. A client can be connected a moment before its
// session is listed here, so it waits for one.
func (fe *fakeEdgeWithHello) dropAll(t *testing.T) {
	t.Helper()
	listed := func() bool {
		fe.mu.Lock()
		defer fe.mu.Unlock()
		return len(fe.sessions) > 0
	}
	for deadline := time.Now().Add(5 * time.Second); !listed(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nobody connected")
		}
	}
	fe.mu.Lock()
	defer fe.mu.Unlock()
	for _, sess := range fe.sessions {
		_ = sess.CloseWithError(tunnel.CloseNormal, "dropped")
	}
	fe.sessions = nil
}
