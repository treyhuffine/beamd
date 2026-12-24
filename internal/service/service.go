// Package service hands an account's background agent to the operating system:
// systemd on Linux, launchd on macOS.
//
// An agent that the command itself starts isn't safe from what happens to that
// command. When a coding agent runs `beamd open -d` inside a systemd scope,
// stopping the scope at the end of the task kills everything started from it,
// detached or not. A service belongs to the user instead, comes back after a
// crash, and starts with the computer.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// Agent is one account's background agent.
type Agent struct {
	Name string   // identifies the account, safe in a file name
	Exe  string   // absolute path
	Args []string // must keep working after a restart of the computer
	Env  []string // KEY=value, on top of the service manager's own
}

// Start installs or updates the agent's service and (re)starts it. It returns
// once the process has been launched. An error means the caller has to start the
// agent itself: there is no service manager in most containers, for example.
func Start(ctx context.Context, a Agent) error {
	m, err := current()
	if err != nil {
		return err
	}
	return m.start(ctx, a)
}

// Remove stops the agent's service and uninstalls it. No service is no error.
func Remove(ctx context.Context, name string) error {
	m, err := current()
	if err != nil || !exists(m.path(name)) {
		return nil
	}
	return m.remove(ctx, name)
}

// Installed reports whether the agent starts with the computer.
func Installed(name string) bool {
	m, err := current()
	return err == nil && exists(m.path(name))
}

type manager interface {
	path(name string) string
	start(context.Context, Agent) error
	remove(ctx context.Context, name string) error
}

func current() (manager, error) {
	if os.Getenv("BEAMD_NO_SERVICE") == "1" {
		return nil, errors.New("BEAMD_NO_SERVICE is set")
	}
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	// The service starts with the account's own home, so it would look for
	// ~/.beamd in the wrong place when the command runs with another one.
	home, err := os.UserHomeDir()
	if err != nil || !sameDir(home, u.HomeDir) {
		return nil, errors.New("HOME isn't the home directory of this user")
	}
	switch runtime.GOOS {
	case "linux":
		if exists("/run/systemd/system") { // sd_booted(3)
			return systemd{user: u.Username, uid: u.Uid, home: home}, nil
		}
	case "darwin":
		return launchd{uid: u.Uid, home: home}, nil
	}
	return nil, errors.New("no systemd or launchd here")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func sameDir(a, b string) bool {
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

// writeIfChanged reports whether path had to be written.
func writeIfChanged(path string, content []byte) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, content) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, content, 0o600)
}

func run(ctx context.Context, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
