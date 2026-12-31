package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/naming"
)

// Daemon wraps a long-lived *client.Client behind a loopback HTTP API
// served over a unix domain socket (PRD §10, §17). FS permissions on
// the socket enforce single-user access; no in-band auth.
type Daemon struct {
	client *client.Client
	socket string

	mu   sync.Mutex
	ln   net.Listener
	srv  *http.Server
	lock *os.File // flock on <socket>.lock; held for the daemon's lifetime

	stopOnce sync.Once
	stopped  chan struct{} // closed once Shutdown has cleaned up

	version string
	visits  *Visits

	// saved is what's on disk for this agent, nil if it doesn't keep its
	// tunnels. Its Tunnels are filled in from the client on every save.
	savedMu sync.Mutex
	saved   *Saved
	// savedSlug is the organization saved started with.
	savedSlug string
}

func New(c *client.Client, socketPath string) *Daemon {
	return &Daemon{client: c, socket: socketPath, visits: &Visits{}, stopped: make(chan struct{})}
}

// SetVersion is the version reported by /healthz. Call it before Serve.
func (d *Daemon) SetVersion(v string) { d.version = v }

// ShowVisits answers `beamd logs` with these. Call it before Serve.
func (d *Daemon) ShowVisits(v *Visits) { d.visits = v }

// Keep saves the tunnels on every change, so that the next agent can bring them
// back. saved is what this one started from. Call it before Serve.
func (d *Daemon) Keep(saved Saved) { d.saved, d.savedSlug = &saved, saved.Slug }

// save writes the current tunnels to disk, or removes the file if there are
// none. It fails quietly: the tunnel itself works either way.
func (d *Daemon) save() {
	if d.saved == nil {
		return
	}
	d.savedMu.Lock()
	defer d.savedMu.Unlock()
	d.saved.Tunnels = d.saved.Tunnels[:0]
	for _, t := range d.client.Tunnels() {
		d.saved.Tunnels = append(d.saved.Tunnels, SavedTunnel{Name: t.Name, Port: t.Port, Host: t.Host, URL: t.URL})
	}
	var err error
	if len(d.saved.Tunnels) == 0 {
		err = ForgetSaved(d.socket)
	} else {
		d.saved.Slug = d.slug()
		err = d.saved.Save(d.socket)
	}
	if err != nil {
		slog.Warn("tunnels not saved; they won't come back by themselves", "err", err.Error())
	}
}

// slug is the organization the agent is connected to, or until it has reached
// the edge, the one its saved tunnels are in.
func (d *Daemon) slug() string {
	if slug := d.client.Slug(); slug != "" {
		return slug
	}
	return d.savedSlug
}

// Serve binds the unix socket (0600) and serves the HTTP API. Blocks
// until Shutdown is done or the listener fails.
func (d *Daemon) Serve() error {
	if err := os.MkdirAll(filepath.Dir(d.socket), 0o700); err != nil {
		return fmt.Errorf("mkdir socket dir: %w", err)
	}

	// Exclusive flock before touching the socket. The probe→spawn window in
	// EnsureRunning means two CLIs can both spawn agents; without the lock the
	// loser's unconditional Remove unlinks the winner's LIVE socket, orphaning
	// an agent that still holds edge registrations but that no `beamd
	// list`/`close`/`reload` can ever reach. The kernel drops the lock if we
	// die, so a crashed agent never wedges the next one.
	lock, err := acquireLock(d.socket+".lock", 6*time.Second)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.lock = lock
	d.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("/open", d.handleOpen)
	mux.HandleFunc("/close", d.handleClose)
	mux.HandleFunc("/list", d.handleList)
	mux.HandleFunc("GET /visits", d.visits.serve)
	mux.HandleFunc("/healthz", d.handleHealthz)
	mux.HandleFunc("POST /retry", retry(d.client.RetryNow))
	mux.HandleFunc("/shutdown", d.handleShutdown)

	srv := &http.Server{Handler: mux}

	// Before the socket is there. Someone who finds it can ask us to stop at
	// once, and Shutdown does nothing without a server.
	d.mu.Lock()
	d.srv = srv
	d.mu.Unlock()

	// Safe now: the lock proves no live agent owns this socket path.
	_ = os.Remove(d.socket)

	ln, err := net.Listen("unix", d.socket)
	if err != nil {
		d.releaseLock()
		return fmt.Errorf("listen unix %s: %w", d.socket, err)
	}
	if err := os.Chmod(d.socket, 0o600); err != nil {
		_ = ln.Close()
		d.releaseLock()
		return fmt.Errorf("chmod socket: %w", err)
	}
	slog.Info("agent listening", "socket", d.socket)

	d.mu.Lock()
	d.ln = ln
	d.mu.Unlock()

	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		// The process exits when we return, so let Shutdown finish first.
		<-d.stopped
		return nil
	}
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully stops the daemon's HTTP server and removes the
// socket file. The socket removal happens while we still hold the lock, so a
// replacement agent (already waiting on the flock) can never have its fresh
// socket unlinked by our teardown.
func (d *Daemon) Shutdown(ctx context.Context) error {
	d.mu.Lock()
	srv := d.srv
	d.mu.Unlock()
	if srv == nil {
		return nil
	}
	err := srv.Shutdown(ctx)
	d.stopOnce.Do(func() {
		// Every change is on disk already. Writing the tunnels again could undo
		// a `beamd close` that found the socket gone and edited the file.
		if d.saved != nil && len(d.client.Tunnels()) == 0 {
			_ = ForgetSaved(d.socket)
		}
		_ = os.Remove(d.socket)
		d.releaseLock()
		close(d.stopped)
	})
	return err
}

// acquireLock takes an exclusive flock on path, retrying until the deadline.
// The retry window covers `beamd reload`: the replacement agent starts while
// the old one is still draining (up to ~5s) and must wait its turn, not die.
func acquireLock(path string, wait time.Duration) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("another agent already holds %s", path)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// WaitStopped waits for an agent that was told to stop. Its socket goes away
// first. Only when it lets go of the lock is it done with its other files.
func WaitStopped(socketPath string, wait time.Duration) error {
	lock, err := acquireLock(socketPath+".lock", wait)
	if err != nil {
		return err
	}
	return lock.Close()
}

func (d *Daemon) releaseLock() {
	d.mu.Lock()
	lock := d.lock
	d.lock = nil
	d.mu.Unlock()
	if lock != nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}
}

func (d *Daemon) handleOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req OpenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	if req.Port <= 0 || req.Port > 65535 {
		writeError(w, http.StatusBadRequest, "port must be 1..65535")
		return
	}
	// The agent's edge session is pinned to one scope from spawn. A caller
	// that resolved a different scope (other repo's beamd.yaml, --scope, a
	// re-login) must not be silently served from the wrong org.
	if slug := d.slug(); req.Scope != "" && slug != "" && req.Scope != slug {
		writeError(w, http.StatusConflict, fmt.Sprintf(
			"the background tunnels on this computer are in scope %q, and this one resolved scope %q. Open it without -d, or run `beamd reload` with the new scope, which closes the others",
			slug, req.Scope))
		return
	}

	url, err := d.client.RegisterAt(req.Name, req.Host, req.Port)
	d.save()
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	resolvedName := req.Name
	if resolvedName == "" {
		// Server derived the name from the port (naming.LabelFromPort);
		// mirror that derivation locally so our records line up.
		resolvedName = naming.LabelFromPort(req.Port)
	}

	writeJSON(w, http.StatusOK, OpenResponse{
		URL:        url,
		Name:       resolvedName,
		Port:       req.Port,
		Slug:       d.client.Slug(),
		BaseDomain: d.client.BaseDomain(),

		LatestVersion: d.client.LatestVersion(),
		Notice:        d.client.Notice(),
	})
}

func (d *Daemon) handleClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req CloseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}

	_, existed := d.client.Intended()[req.Name]
	err := d.client.Unregister(req.Name)
	d.save()
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, CloseResponse{Removed: existed})
}

func (d *Daemon) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	tunnels := d.client.Tunnels()
	items := make([]ListItem, 0, len(tunnels))
	for _, t := range tunnels {
		items = append(items, ListItem{Name: t.Name, Port: t.Port, Host: t.Host, URL: t.URL, Healthy: t.Up})
	}
	writeJSON(w, http.StatusOK, items)
}

// handleShutdown stops the agent process (used by `beamd reload` to restart
// it with fresh credentials). It replies first, then shuts the server down
// asynchronously so Serve() unblocks and the agent process exits.
func (d *Daemon) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "shutting down"})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = d.Shutdown(ctx)
	}()
}

func (d *Daemon) handleHealthz(w http.ResponseWriter, r *http.Request) {
	diagnostics := d.client.Diagnostics()
	writeJSON(w, http.StatusOK, HealthzResponse{
		Status:              "ok",
		Version:             d.version,
		Slug:                d.slug(),
		Healthy:             d.client.IsHealthy(),
		Transport:           string(d.client.Transport()),
		ConfiguredTransport: diagnostics.ConfiguredTransport,
		FallbackCount:       diagnostics.FallbackCount,
		LastFallbackReason:  diagnostics.LastFallbackReason,
		ReconnectCount:      diagnostics.ReconnectCount,
		LastCloseReason:     diagnostics.LastCloseReason,
		AccessProblem:       diagnostics.AccessProblem,
		LatestVersion:       d.client.LatestVersion(),
		Notice:              d.client.Notice(),
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, ErrorResponse{Error: msg})
}
