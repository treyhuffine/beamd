package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// systemd runs the agent under the user's own service manager.
type systemd struct{ user, uid, home string }

func (s systemd) unit(name string) string { return "beamd-" + name + ".service" }

func (s systemd) path(name string) string {
	return filepath.Join(s.home, ".config", "systemd", "user", s.unit(name))
}

func (s systemd) runtimeDir() string { return "/run/user/" + s.uid }

// systemctl reaches the user's manager even from cron or a system service,
// where the variable that points to it is missing.
func (s systemd) systemctl(ctx context.Context, args ...string) error {
	env := []string{"XDG_RUNTIME_DIR=" + s.runtimeDir(), "DBUS_SESSION_BUS_ADDRESS=unix:path=" + s.runtimeDir() + "/bus"}
	return run(ctx, env, "systemctl", append([]string{"--user"}, args...)...)
}

func (s systemd) start(ctx context.Context, a Agent) error {
	if err := s.linger(ctx); err != nil {
		return err
	}
	unit := s.unit(a.Name)
	changed, err := writeIfChanged(s.path(a.Name), systemdUnit(a))
	if err != nil {
		return err
	}
	if changed {
		if err := s.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
	}
	_ = s.systemctl(ctx, "reset-failed", unit) // fails if it isn't loaded yet
	if err := s.systemctl(ctx, "enable", unit); err != nil {
		return err
	}
	return s.systemctl(ctx, "restart", unit)
}

// linger keeps the user's services running when nobody is logged in, and starts
// them with the computer. Without it they'd end with the last SSH session,
// which is worse than an agent that isn't a service.
func (s systemd) linger(ctx context.Context) error {
	if !exists("/var/lib/systemd/linger/" + s.user) {
		if err := run(ctx, nil, "loginctl", "--no-ask-password", "enable-linger", s.user); err != nil {
			return err
		}
	}
	for {
		if exists(s.runtimeDir() + "/systemd/private") {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the service manager of %s isn't running", s.user)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s systemd) remove(ctx context.Context, name string) error {
	err := s.systemctl(ctx, "disable", "--now", s.unit(name))
	if rmErr := os.Remove(s.path(name)); err == nil {
		err = rmErr
	}
	_ = s.systemctl(ctx, "daemon-reload")
	return err
}

func systemdUnit(a Agent) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, `# Written by beamd. It is replaced when the agent starts.
[Unit]
Description=Beamd background tunnels (%s)
Documentation=https://www.beamd.ai/docs
ConditionFileIsExecutable=%s
StartLimitIntervalSec=120
StartLimitBurst=30

[Service]
Type=exec
ExecStart=%s
`, percent(a.Name), percent(a.Exe), strings.ReplaceAll(systemdQuote(append([]string{a.Exe}, a.Args...)...), "$", "$$"))
	for _, e := range a.Env {
		fmt.Fprintf(&b, "Environment=%s\n", systemdQuote(e))
	}
	b.WriteString(`Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
`)
	return []byte(b.String())
}

// percent escapes what systemd would take for a specifier.
func percent(s string) string { return strings.ReplaceAll(s, "%", "%%") }

var systemdEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "%", "%%")

func systemdQuote(words ...string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = `"` + systemdEscape.Replace(w) + `"`
	}
	return strings.Join(quoted, " ")
}
