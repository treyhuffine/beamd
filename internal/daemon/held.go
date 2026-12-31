package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A foreground `beamd open` or `beamd run` holds its tunnel in its own process
// and connection, so one crash or slow download never touches another tunnel.
// So that `beamd list` and `beamd close` still see all of them, each process
// answers for its own tunnel on a small unix socket next to the agent's:
//
//	~/.beamd/agents/<account>.sock      the agent, for detached tunnels
//	~/.beamd/agents/<account>.d/<pid>.sock   one per foreground tunnel
//
// Asking the process itself means the answer is never stale: when it dies, the
// socket stops answering and the next list removes the file.

const heldTimeout = 2 * time.Second

func heldDir(agentSocket string) string {
	return strings.TrimSuffix(agentSocket, ".sock") + ".d"
}

// Held is this process's entry in `beamd list`.
type Held struct {
	path string
	srv  *http.Server

	closeOnce sync.Once
	closed    chan struct{}
}

// Hold lists a tunnel held by this process. tunnel reports its current state,
// and closeTunnel takes it offline when someone runs `beamd close`. After that
// Closed fires and the process should exit. retryNow tries the edge again right
// away, and visits answers `beamd logs`.
func Hold(agentSocket string, tunnel func() ListItem, closeTunnel, retryNow func(), visits *Visits) (*Held, error) {
	if agentSocket == "" {
		return nil, errors.New("no agent socket path")
	}
	dir := heldDir(agentSocket)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, strconv.Itoa(os.Getpid())+".sock")
	_ = os.Remove(path) // left by a dead process that had our pid
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}

	h := &Held{path: path, closed: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /list", func(w http.ResponseWriter, _ *http.Request) {
		item := tunnel()
		item.Foreground = true
		writeJSON(w, http.StatusOK, []ListItem{item})
	})
	mux.HandleFunc("GET /visits", visits.serve)
	mux.HandleFunc("POST /retry", retry(retryNow))
	mux.HandleFunc("POST /close", func(w http.ResponseWriter, r *http.Request) {
		var req CloseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
			return
		}
		if req.Name != tunnel().Name {
			writeJSON(w, http.StatusOK, CloseResponse{Removed: false})
			return
		}
		// Take it offline before answering, so "removed" is already true.
		h.closeOnce.Do(func() {
			closeTunnel()
			close(h.closed)
		})
		writeJSON(w, http.StatusOK, CloseResponse{Removed: true})
	})
	h.srv = &http.Server{Handler: mux}
	go func() { _ = h.srv.Serve(ln) }()
	return h, nil
}

// Closed fires once `beamd close` has taken the tunnel offline. It never fires
// for a tunnel that couldn't be listed.
func (h *Held) Closed() <-chan struct{} {
	if h == nil {
		return nil
	}
	return h.closed
}

// Release answers any request in progress and removes the entry.
func (h *Held) Release() {
	if h == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = h.srv.Shutdown(ctx)
	_ = os.Remove(h.path)
}

// ListAll returns every tunnel open on this computer for an account: the
// agent's detached ones first, then those held by other processes. It never
// starts an agent: if a saved tunnel's agent isn't running, the tunnel is listed
// as not healthy.
func ListAll(ctx context.Context, agentSocket string) ([]ListItem, error) {
	items := []ListItem{}
	if agentSocket == "" {
		return items, nil
	}
	if IsRunning(agentSocket) {
		detached, err := NewLocalClient(agentSocket).List(ctx)
		if err != nil {
			return nil, err
		}
		items = append(items, detached...)
	} else if saved, err := LoadSaved(agentSocket); err != nil {
		return nil, err
	} else if saved != nil {
		for _, t := range saved.Tunnels {
			items = append(items, ListItem{Name: t.Name, Port: t.Port, URL: t.URL})
		}
	}
	for _, held := range listHeld(ctx, agentSocket) {
		items = append(items, held.item)
	}
	return items, nil
}

func retry(now func()) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		now()
		writeJSON(w, http.StatusOK, struct{}{})
	}
}

// RetryAll brings an account's links on this computer back right away once the
// edge accepts it again. Without it they try every few minutes. Processes from
// before 0.0.20 don't know the request, and keep to that.
func RetryAll(ctx context.Context, agentSocket string) {
	for _, socket := range OpenSockets(ctx, agentSocket) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/retry", nil)
		if resp, err := NewLocalClient(socket).http.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
}

// CloseAny closes a tunnel by name wherever it is held. A foreground command
// stops as if you had pressed Ctrl-C in its terminal. If scope is set, only a
// foreground tunnel in that organization will do. If two organizations use the
// name, defaultScope decides.
func CloseAny(ctx context.Context, agentSocket, name, scope, defaultScope string) (bool, error) {
	if agentSocket == "" {
		return false, nil
	}
	closeDetached := func() (bool, error) {
		if !IsRunning(agentSocket) {
			return closeSaved(agentSocket, name)
		}
		return NewLocalClient(agentSocket).Close(ctx, name)
	}
	// The agent doesn't know about scopes, so with one given it comes last.
	if scope == "" {
		if removed, err := closeDetached(); err != nil || removed {
			return removed, err
		}
	}

	var matches []heldTunnel
	for _, held := range listHeld(ctx, agentSocket) {
		if held.item.Name == name && (scope == "" || held.item.Slug == scope) {
			matches = append(matches, held)
		}
	}
	if len(matches) > 1 {
		for _, held := range matches {
			if held.item.Slug == defaultScope {
				matches = []heldTunnel{held}
				break
			}
		}
	}
	switch len(matches) {
	case 0:
		if scope != "" {
			return closeDetached()
		}
		return false, nil
	case 1:
		return NewLocalClient(matches[0].socket).Close(ctx, name)
	}
	urls := make([]string, len(matches))
	for i, held := range matches {
		urls[i] = held.item.URL
	}
	return false, fmt.Errorf("%q is open in more than one organization (%s). Pick one with --scope",
		name, strings.Join(urls, ", "))
}

type heldTunnel struct {
	socket string
	item   ListItem
}

// listHeld asks every foreground process at once. One that doesn't answer is
// left out. One that no longer exists has its file removed.
func listHeld(ctx context.Context, agentSocket string) []heldTunnel {
	entries, err := os.ReadDir(heldDir(agentSocket))
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, heldTimeout)
	defer cancel()

	found := make([][]heldTunnel, len(entries)) // keeps the directory's order
	var wg sync.WaitGroup
	for i, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sock") {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			socket := filepath.Join(heldDir(agentSocket), entry.Name())
			items, err := NewLocalClient(socket).List(ctx)
			if errors.Is(err, syscall.ECONNREFUSED) {
				_ = os.Remove(socket)
				return
			}
			for _, item := range items {
				found[i] = append(found[i], heldTunnel{socket: socket, item: item})
			}
		}()
	}
	wg.Wait()

	var all []heldTunnel
	for _, held := range found {
		all = append(all, held...)
	}
	return all
}
