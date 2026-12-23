//go:build darwin || linux

package e2e

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/dynamismlabs/beamd/internal/client"
)

// systemdEdge runs `beamd serve` the way beamd.socket does: the test owns the
// listening sockets, and each server process gets them as file descriptors.
type systemdEdge struct {
	t       *testing.T
	bin     string
	config  string
	addr    string
	sockets []*os.File
	cmd     *exec.Cmd
	log     *safeBuffer
}

func startSystemdEdge(t *testing.T) *systemdEdge {
	t.Helper()
	bin, _ := buildBinaries(t)
	dir := t.TempDir()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	udp, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(ln.Addr().(*net.TCPAddr).AddrPort()))
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	tcpFile, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	udpFile, err := udp.File()
	if err != nil {
		t.Fatal(err)
	}

	tokens := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(tokens, []byte(`{"T1": "turing"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "beamd.yaml")
	body := fmt.Sprintf(`base_domain: %s
url_shape: subdomain
listen_https: %q
listen_quic: %q
disable_quic: %t
acme_email: test@example.com
acme_ca: "off"
dns_provider: stub
token_store: "file:%s"
data_dir: %q
`, testBaseDomain, ln.Addr(), ln.Addr(), e2eTransport(t) != "quic", tokens, filepath.Join(dir, "data"))
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &systemdEdge{
		t: t, bin: bin, config: config, addr: ln.Addr().String(),
		sockets: []*os.File{tcpFile, udpFile}, log: &safeBuffer{},
	}
	t.Cleanup(func() {
		if s.cmd != nil && s.cmd.ProcessState == nil {
			_ = s.cmd.Process.Kill()
			_ = s.cmd.Wait()
		}
		for _, f := range s.sockets {
			_ = f.Close()
		}
	})
	s.start()
	return s
}

func (s *systemdEdge) start() {
	s.t.Helper()
	// LISTEN_PID has to be the server's own pid, which exec keeps.
	s.cmd = exec.Command("sh", "-c", `LISTEN_PID=$$ exec "$0" serve --config "$1"`, s.bin, s.config)
	s.cmd.Env = append(os.Environ(), "LISTEN_FDS="+strconv.Itoa(len(s.sockets)))
	s.cmd.ExtraFiles = s.sockets
	s.cmd.Stdout, s.cmd.Stderr = s.log, s.log
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
}

// restart is `systemctl restart beamd`. It returns how long the stop took.
func (s *systemdEdge) restart() time.Duration {
	s.t.Helper()
	started := time.Now()
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	// A server that hangs says where.
	hung := time.AfterFunc(8*time.Second, func() { _ = s.cmd.Process.Signal(syscall.SIGQUIT) })
	err := s.cmd.Wait()
	hung.Stop()
	if err != nil {
		s.t.Fatalf("server exit after %s: %v\n%s", time.Since(started), err, s.log.String())
	}
	stopped := time.Since(started)
	s.start()
	return stopped
}

func TestRestart_VisitorsWaitInsteadOfFailing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	edge := startSystemdEdge(t)

	backend := httptest.NewServer(restartBackend())
	defer backend.Close()
	port := backend.Listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	transport := e2eTransport(t)
	if transport == "quic" {
		transport = "auto" // what people run: QUIC first, TCP if that fails
	}
	tunnels, err := client.Connect(ctx, edge.addr, "T1", client.Options{
		Transport: transport, InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, edge.log.String())
	}
	defer tunnels.Close()
	if _, err := tunnels.Register("app", port); err != nil {
		t.Fatal(err)
	}
	host := "app.turing." + testBaseDomain
	checkResponse(t, publicHTTPSClient(edge.addr, host), "https://"+host+"/", "hello\n")

	// Neither of these ever ends by itself, so neither may hold up a restart.
	openWebSocket(t, edge.addr, host)
	openEventStream(t, edge.addr, host)

	// Visitors who keep coming: with a new connection every time, and with one
	// they reuse, over HTTP/1.1 and HTTP/2. The far away ones have connected
	// but their request is still on its way when the restart begins.
	var (
		served   atomic.Int64
		slowest  atomic.Int64
		visitors sync.WaitGroup
		failures safeBuffer
		stop     = make(chan struct{})
	)
	for _, v := range []struct {
		name      string
		protocol  string
		keepAlive bool
		farAway   bool
	}{
		{"new http/1.1 connection", "http/1.1", false, false},
		{"new http/1.1 connection", "http/1.1", false, false},
		{"new h2 connection", "h2", false, false},
		{"open http/1.1 connection", "http/1.1", true, false},
		{"open h2 connection", "h2", true, false},
		{"far away http/1.1 connection", "http/1.1", false, true},
		{"far away http/1.1 connection", "http/1.1", false, true},
		{"far away h2 connection", "h2", false, true},
	} {
		hc := visitor(edge.addr, host, v.protocol, v.keepAlive)
		if v.farAway {
			transport := hc.Transport.(*http.Transport)
			transport.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
				conn, err := tls.Dial("tcp", edge.addr, transport.TLSClientConfig)
				time.Sleep(100 * time.Millisecond)
				return conn, err
			}
		}
		visitors.Add(1)
		go func() {
			defer visitors.Done()
			for {
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
				}
				started := time.Now()
				if err := getAndCheck(hc, "https://"+host+"/", "hello\n"); err != nil {
					fmt.Fprintf(&failures, "%s after %s: %v\n", v.name, time.Since(started).Round(time.Millisecond), err)
				}
				served.Add(1)
				if took := int64(time.Since(started)); took > slowest.Load() {
					slowest.Store(took)
				}
			}
		}()
	}
	time.Sleep(300 * time.Millisecond)

	for i := range 2 {
		// A request that is in progress when the restart begins gets its answer.
		slow := make(chan error, 1)
		go func() {
			slow <- getAndCheck(visitor(edge.addr, host, "http/1.1", false), "https://"+host+"/slow", "done\n")
		}()
		time.Sleep(100 * time.Millisecond)

		stopped := edge.restart()
		if err := <-slow; err != nil {
			t.Errorf("restart %d: request in progress: %v", i+1, err)
		}
		if stopped > 3*time.Second {
			t.Errorf("restart %d: the old server took %s to stop, held up by an open WebSocket or event stream", i+1, stopped)
		}
		started := time.Now()
		if err := getAndCheck(visitor(edge.addr, host, "http/1.1", false), "https://"+host+"/", "hello\n"); err != nil {
			t.Errorf("restart %d: first visitor afterwards: %v", i+1, err)
		}
		t.Logf("restart %d: old server stopped in %s, link back %s after that", i+1,
			stopped.Round(time.Millisecond), time.Since(started).Round(time.Millisecond))

		// A link that never existed is still answered right away.
		started = time.Now()
		resp, err := visitor(edge.addr, "nope.turing."+testBaseDomain, "http/1.1", false).
			Get("https://nope.turing." + testBaseDomain + "/")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if took := time.Since(started); resp.StatusCode != http.StatusNotFound || took > 2*time.Second {
			t.Errorf("unknown link: status %d after %s, want 404 at once", resp.StatusCode, took)
		}
		time.Sleep(300 * time.Millisecond)
	}
	close(stop)
	visitors.Wait()

	if failures.String() != "" {
		t.Errorf("visitors who got an error:\n%s\nserver log:\n%s", failures.String(), edge.log.String())
	}
	// The restart is short enough that a client on QUIC doesn't give up on it.
	if got := string(tunnels.Transport()); got != e2eTransport(t) {
		t.Errorf("the link came back over %s, want %s (%+v)", got, e2eTransport(t), tunnels.Diagnostics())
	}
	t.Logf("%d requests, slowest %s", served.Load(), time.Duration(slowest.Load()).Round(time.Millisecond))
}

// A link whose client went away for good must not leave visitors hanging.
func TestRestart_LinkThatNeverReturns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	edge := startSystemdEdge(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tunnels, err := client.Connect(ctx, edge.addr, "T1", client.Options{
		Transport: e2eTransport(t), InsecureSkipVerify: true,
		ReconnectInitial: time.Hour, ReconnectMax: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tunnels.Close()
	if _, err := tunnels.Register("gone", startDummyApp(t, "gone")); err != nil {
		t.Fatal(err)
	}

	_ = edge.cmd.Process.Signal(syscall.SIGTERM)
	_ = tunnels.Close()
	_ = edge.cmd.Wait()
	edge.start()

	host := "gone.turing." + testBaseDomain
	hc := visitor(edge.addr, host, "http/1.1", false)
	started := time.Now()
	resp, err := hc.Get("https://" + host + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	took := time.Since(started)
	if resp.StatusCode != http.StatusNotFound || took > 12*time.Second {
		t.Errorf("status %d after %s, want 404 within the window", resp.StatusCode, took)
	}
}

func restartBackend() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello\n")
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(time.Second)
		_, _ = io.WriteString(w, "done\n")
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: open\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte("open"))
		_, _, _ = conn.ReadMessage()
	})
	return mux
}

// visitor is a browser-like client. It resolves every name to the edge.
func visitor(edgeAddr, sni, protocol string, keepAlive bool) *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", edgeAddr)
			},
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, ServerName: sni, NextProtos: []string{protocol}},
			ForceAttemptHTTP2: protocol == "h2",
			DisableKeepAlives: !keepAlive,
		},
	}
}

func openWebSocket(t *testing.T, edgeAddr, host string) {
	t.Helper()
	dialer := websocket.Dialer{
		NetDial:         func(string, string) (net.Conn, error) { return net.Dial("tcp", edgeAddr) },
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: host, NextProtos: []string{"http/1.1"}},
	}
	target := url.URL{Scheme: "wss", Host: host, Path: "/ws"}
	conn, resp, err := dialer.Dial(target.String(), nil)
	if err != nil {
		t.Fatalf("open WebSocket: %v", err)
	}
	_ = resp.Body.Close()
	t.Cleanup(func() { _ = conn.Close() })
	if _, message, err := conn.ReadMessage(); err != nil || string(message) != "open" {
		t.Fatalf("WebSocket: %q, %v", message, err)
	}
}

func openEventStream(t *testing.T, edgeAddr, host string) {
	t.Helper()
	hc := visitor(edgeAddr, host, "h2", true)
	hc.Timeout = 0
	resp, err := hc.Get("https://" + host + "/events")
	if err != nil {
		t.Fatalf("open event stream: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "data: open") {
		t.Fatalf("event stream: %q, %v", line, err)
	}
}
