package edge

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dynamismlabs/beamd/internal/config"
)

// A restart takes every link down for the moment its client needs to connect
// again. The old process writes down which links were open, and the new one lets
// visitors to those wait for the link instead of telling them it doesn't exist.
// Any other name still gets its 404 at once.

const (
	// returnWindow is how long after a start visitors wait for a link.
	returnWindow = 10 * time.Second
	// returnMaxAge is how old the list may be. Past that the server was down,
	// not restarting, and nobody knows whether those links are coming back.
	returnMaxAge = time.Minute
)

type returningFile struct {
	SavedAt time.Time `json:"saved_at"`
	Hosts   []string  `json:"hosts"`
}

type returningHosts struct {
	path  string // where the list is kept, "" to keep none
	mu    sync.Mutex
	until time.Time
	hosts map[string]chan struct{} // closed once the link is back
}

func returningPath(cfg *config.Server) string {
	if cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(cfg.DataDir, "returning.json")
}

// load reads and removes the previous process's list. Without one, nobody waits.
func (r *returningHosts) load() {
	if r.path == "" {
		return
	}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("could not read the links open before the restart", "err", err.Error())
		}
		return
	}
	_ = os.Remove(r.path)
	var saved returningFile
	if err := json.Unmarshal(raw, &saved); err != nil {
		slog.Warn("could not read the links open before the restart", "err", err.Error())
		return
	}
	if age := time.Since(saved.SavedAt); age < 0 || age > returnMaxAge {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.until = time.Now().Add(returnWindow)
	r.hosts = make(map[string]chan struct{}, len(saved.Hosts))
	for _, host := range saved.Hosts {
		r.hosts[host] = make(chan struct{})
	}
}

// save writes the list for the next process: the links open now, and any this
// process was itself still waiting for.
func (r *returningHosts) save(open []string) error {
	if r.path == "" {
		return nil
	}
	hosts := open
	r.mu.Lock()
	if time.Now().Before(r.until) {
		for host := range r.hosts {
			hosts = append(hosts, host)
		}
	}
	r.mu.Unlock()
	if len(hosts) == 0 {
		return nil
	}
	raw, err := json.Marshal(returningFile{SavedAt: time.Now(), Hosts: hosts})
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

// expects reports whether host was open before the restart and may still return.
func (r *returningHosts) expects(host string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hosts[host] != nil && time.Now().Before(r.until)
}

// wait holds a visitor until host is back. It reports false if host wasn't open
// before the restart, or didn't return in time.
func (r *returningHosts) wait(ctx context.Context, stop <-chan struct{}, host string) bool {
	r.mu.Lock()
	back, left := r.hosts[host], time.Until(r.until)
	r.mu.Unlock()
	if back == nil || left <= 0 {
		return false
	}
	timeout := time.NewTimer(left)
	defer timeout.Stop()
	select {
	case <-back:
		return true
	case <-timeout.C:
	case <-ctx.Done():
	case <-stop:
	}
	return false
}

// arrived lets the visitors of hosts through.
func (r *returningHosts) arrived(hosts []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, host := range hosts {
		if back := r.hosts[host]; back != nil {
			close(back)
			delete(r.hosts, host)
		}
	}
}
