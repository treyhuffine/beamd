package edge

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/reqlog"
	"github.com/dynamismlabs/beamd/internal/tunnel"
)

func TestReturningHosts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "returning.json")
	before := returningHosts{path: path}
	if err := before.save([]string{"app.test", "slow.test"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved list: %v, %v, want mode 0600", info, err)
	}

	after := returningHosts{path: path}
	after.load()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the list is still there after a start (%v), so a crash later would reuse it", err)
	}
	if !after.expects("app.test") || after.expects("other.test") {
		t.Error("only links from the list are expected back")
	}

	// A visitor to a link that is on its way back waits for it.
	arrived := make(chan bool, 1)
	go func() { arrived <- after.wait(context.Background(), nil, "app.test") }()
	select {
	case <-arrived:
		t.Fatal("the visitor didn't wait")
	case <-time.After(20 * time.Millisecond):
	}
	after.arrived([]string{"app.test", "unrelated.test"})
	if !<-arrived {
		t.Error("the visitor wasn't let through")
	}
	after.arrived([]string{"app.test"}) // registering again is harmless

	// Nobody waits for a name that wasn't open.
	if after.wait(context.Background(), nil, "other.test") {
		t.Error("waited for a link that never existed")
	}
	// Visitors who leave and a server that stops both end the wait.
	left, cancel := context.WithCancel(context.Background())
	cancel()
	stopping := make(chan struct{})
	close(stopping)
	if after.wait(left, nil, "slow.test") || after.wait(context.Background(), stopping, "slow.test") {
		t.Error("the wait should have ended without the link")
	}

	// A second restart right away still expects the ones that hadn't returned.
	if err := after.save([]string{"app.test"}); err != nil {
		t.Fatal(err)
	}
	again := returningHosts{path: path}
	again.load()
	if !again.expects("app.test") || !again.expects("slow.test") {
		t.Error("a link was forgotten between two quick restarts")
	}

	// The window closes.
	again.until = time.Now()
	if again.expects("app.test") || again.wait(context.Background(), nil, "app.test") {
		t.Error("still expecting links after the window")
	}
}

func TestReturningHostsIgnoresAnOldList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "returning.json")
	for name, contents := range map[string][]byte{
		"from an hour ago": mustJSON(t, returningFile{SavedAt: time.Now().Add(-time.Hour), Hosts: []string{"app.test"}}),
		"unreadable":       []byte("{"),
	} {
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		r := returningHosts{path: path}
		r.load()
		if r.expects("app.test") {
			t.Errorf("%s: list was used", name)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A visitor who leaves in the middle of a response used to leave the request
// open in the books. Every shutdown after that waited its full limit.
func TestAbortedResponseIsRecordedAndReleased(t *testing.T) {
	e := newLifecycleTestEdge()
	sink := &lifecycleBlockingSink{started: make(chan struct{}), release: make(chan struct{})}
	close(sink.release)
	e.reqSink = sink
	const host = "app.scope.edge.test"
	e.routes[host] = &Route{session: &Session{slug: "scope"}, name: "app"}
	body, writer := io.Pipe()
	e.proxies = map[string]*httputil.ReverseProxy{host: {
		Director: func(*http.Request) {},
		Transport: lifecycleRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body, Request: req}, nil
		}),
	}}
	go func() {
		_, _ = writer.Write([]byte("half"))
		_ = writer.CloseWithError(io.ErrUnexpectedEOF)
	}()

	req := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
	req = req.WithContext(context.WithValue(req.Context(), http.ServerContextKey, &http.Server{}))
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler for net/http", got)
			}
		}()
		e.handler(httptest.NewRecorder(), req)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitGroups(ctx, &e.proxyWG); err != nil {
		t.Error("the request still counts as open")
	}
	if got := e.openRequests.Load(); got != 0 {
		t.Errorf("open requests = %d, want 0", got)
	}
	if events := sink.events(); len(events) != 1 || events[0].Outcome != reqlog.OutcomeOK || events[0].BytesOut != 4 {
		t.Errorf("events = %+v, want the one request with its 4 bytes", events)
	}
}

func TestShutdownWaitsForRequestsButNotForOpenStreams(t *testing.T) {
	stop := func(t *testing.T, e *Edge) time.Duration {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		started := time.Now()
		if err := e.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		return time.Since(started)
	}

	t.Run("a request in progress", func(t *testing.T) {
		e := newLifecycleTestEdge()
		e.openRequests.Add(1)
		time.AfterFunc(500*time.Millisecond, func() { e.openRequests.Add(-1) })
		if took := stop(t, e); took < 500*time.Millisecond || took > 2*time.Second {
			t.Errorf("took %s, want just over the 500ms the request needed", took)
		}
	})

	t.Run("an event stream", func(t *testing.T) {
		e := newLifecycleTestEdge()
		opened := make(chan struct{})
		serverConn, visitor := net.Pipe()
		defer visitor.Close()
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			e.openRequests.Add(1)
			finished := false
			rr := &responseRecorder{ResponseWriter: w, openEnded: func() { finished = true; e.openRequests.Add(-1) }}
			rr.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			rr.WriteHeader(http.StatusOK)
			if !finished {
				t.Error("an event stream should stop counting once it is open")
			}
			close(opened)
			<-r.Context().Done()
		})}
		e.pubSrvs[srv] = &atomic.Bool{}
		go func() { _ = srv.Serve(&singleConnListener{conn: serverConn}) }()
		go func() {
			_, _ = io.WriteString(visitor, "GET / HTTP/1.1\r\nHost: edge.test\r\n\r\n")
			_, _ = io.Copy(io.Discard, visitor)
		}()
		<-opened
		if took := stop(t, e); took > 2*time.Second {
			t.Errorf("took %s, held up by an event stream", took)
		}
	})

	t.Run("a WebSocket", func(t *testing.T) {
		e := newLifecycleTestEdge()
		raw, visitor := net.Pipe()
		defer visitor.Close()
		e.proxyWG.Add(1)
		var tracked net.Conn
		tracked = e.startWSHeartbeat(reqMeta{started: time.Now()}, raw, func() {
			e.lifecycleMu.Lock()
			delete(e.hijacked, tracked)
			e.lifecycleMu.Unlock()
			e.proxyWG.Done()
		})
		e.hijacked[tracked] = struct{}{}
		if took := stop(t, e); took > 2*time.Second {
			t.Errorf("took %s, held up by a WebSocket", took)
		}
	})

	t.Run("a stalled TLS handshake", func(t *testing.T) {
		e := newLifecycleTestEdge()
		raw, scanner := net.Pipe()
		defer scanner.Close()
		e.tlsHandshakeSlots <- struct{}{}
		e.rawConns[raw] = struct{}{}
		e.handlerWG.Add(1)
		go e.handleTCP(raw, nil)
		if took := stop(t, e); took > 3*time.Second {
			t.Errorf("took %s, held up by a client that never finished its handshake", took)
		}
	})
}

// Restarting twice in a row must not tell a waiting visitor the link is gone.
func TestVisitorWaitingThroughASecondRestart(t *testing.T) {
	e := newLifecycleTestEdge()
	const host = "app.scope.edge.test"
	e.returning.until = time.Now().Add(time.Minute)
	e.returning.hosts = map[string]chan struct{}{host: make(chan struct{})}
	time.AfterFunc(20*time.Millisecond, func() { close(e.draining) })
	req := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
	resp := httptest.NewRecorder()
	e.handler(resp, req)
	if resp.Code != http.StatusServiceUnavailable || resp.Header().Get("Retry-After") == "" {
		t.Errorf("status %d, headers %v, want 503 with Retry-After", resp.Code, resp.Header())
	}
	if resp.Header().Get("Connection") != "close" {
		t.Error("the connection would stay with a server that is about to stop")
	}
}

// Clients leave as soon as they hear about a shutdown, so they hear about it
// only once the requests that need them are done.
func TestShutdownTellsClientsAfterTheirRequests(t *testing.T) {
	control := newAdmissionStream()
	transport := newLifecycleSession(tunnel.KindQUIC, nil)
	e := newLifecycleTestEdge()
	e.sessions[&Session{transport: transport, kind: tunnel.KindQUIC, control: control}] = struct{}{}
	e.openRequests.Add(1)

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done <- e.Shutdown(ctx)
	}()
	select {
	case <-transport.Done():
		t.Fatal("the client was cut off while a request still needed it")
	case <-time.After(400 * time.Millisecond):
	}
	e.openRequests.Add(-1)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-transport.Done():
	default:
		t.Error("the client is still connected after the shutdown")
	}
}
