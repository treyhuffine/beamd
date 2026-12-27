package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dynamismlabs/beamd/internal/client"
)

// Saved is an account's detached tunnels on disk, so that they come back after
// the agent was killed, updated or the computer restarted:
//
//	~/.beamd/agents/<account>.json
//
// The file exists for as long as the account needs an agent. `beamd open -d`
// creates it, and closing the last tunnel removes it.
type Saved struct {
	// Scope is the organization the tunnels were opened with, "" for the
	// credential's default. Slug is the one the edge picked.
	Scope   string        `json:"scope,omitempty"`
	Slug    string        `json:"slug,omitempty"`
	Tunnels []SavedTunnel `json:"tunnels"`
}

type SavedTunnel struct {
	Name string `json:"name"`
	Port int    `json:"port"`
	Host string `json:"host,omitempty"`
	URL  string `json:"url,omitempty"`
}

func savedPath(agentSocket string) string {
	return strings.TrimSuffix(agentSocket, ".sock") + ".json"
}

// LoadSaved returns what was saved next to agentSocket, or nil if nothing was.
func LoadSaved(agentSocket string) (*Saved, error) {
	if agentSocket == "" {
		return nil, nil
	}
	b, err := os.ReadFile(savedPath(agentSocket))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := &Saved{}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("read %s: %w", savedPath(agentSocket), err)
	}
	return s, nil
}

// Save replaces the file in one step, so a crash can't leave half of it.
func (s *Saved) Save(agentSocket string) error {
	path := savedPath(agentSocket)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// ForgetSaved removes the file.
func ForgetSaved(agentSocket string) error {
	if err := os.Remove(savedPath(agentSocket)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// List and Names are safe on a nil Saved, which has no tunnels.
func (s *Saved) List() []SavedTunnel {
	if s == nil {
		return nil
	}
	return s.Tunnels
}

func (s *Saved) Names() string {
	names := make([]string, len(s.List()))
	for i, t := range s.List() {
		names[i] = t.Name
	}
	return strings.Join(names, ", ")
}

// InScope reports whether scope, as resolved for a command, is the one these
// tunnels are in. An empty scope means "whatever the account uses".
func (s *Saved) InScope(scope string) bool {
	return scope == "" || scope == s.Scope || scope == s.Slug
}

// ClientTunnels is the form client.Resume takes.
func (s *Saved) ClientTunnels() []client.Tunnel {
	out := make([]client.Tunnel, len(s.Tunnels))
	for i, t := range s.Tunnels {
		out[i] = client.Tunnel{Name: t.Name, Port: t.Port, Host: t.Host, URL: t.URL}
	}
	return out
}

// closeSaved closes a tunnel whose agent isn't running, so that it doesn't come
// back with the next one.
func closeSaved(agentSocket, name string) (bool, error) {
	s, err := LoadSaved(agentSocket)
	if s == nil || err != nil {
		return false, err
	}
	kept := make([]SavedTunnel, 0, len(s.Tunnels))
	for _, t := range s.Tunnels {
		if t.Name != name {
			kept = append(kept, t)
		}
	}
	if len(kept) == len(s.Tunnels) {
		return false, nil
	}
	if len(kept) == 0 {
		return true, ForgetSaved(agentSocket)
	}
	s.Tunnels = kept
	return true, s.Save(agentSocket)
}
