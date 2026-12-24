package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// launchd runs the agent as a LaunchAgent in the user's login session.
type launchd struct{ uid, home string }

func (l launchd) label(name string) string { return "ai.beamd.agent." + name }

func (l launchd) path(name string) string {
	return filepath.Join(l.home, "Library", "LaunchAgents", l.label(name)+".plist")
}

func (l launchd) domain() string { return "gui/" + l.uid }

func (l launchd) target(name string) string { return l.domain() + "/" + l.label(name) }

func (l launchd) loaded(ctx context.Context, name string) bool {
	return run(ctx, nil, "launchctl", "print", l.target(name)) == nil
}

func (l launchd) start(ctx context.Context, a Agent) error {
	// Over SSH with nobody logged in on the screen there is no such session.
	if err := run(ctx, nil, "launchctl", "print", l.domain()); err != nil {
		return err
	}
	changed, err := writeIfChanged(l.path(a.Name), launchdPlist(l.label(a.Name), a))
	if err != nil {
		return err
	}
	if l.loaded(ctx, a.Name) {
		if !changed {
			return run(ctx, nil, "launchctl", "kickstart", "-k", l.target(a.Name))
		}
		if err := l.unload(ctx, a.Name); err != nil {
			return err
		}
	}
	return run(ctx, nil, "launchctl", "bootstrap", l.domain(), l.path(a.Name))
}

// unload returns once the old definition is gone: launchd refuses the new one
// until then.
func (l launchd) unload(ctx context.Context, name string) error {
	err := run(ctx, nil, "launchctl", "bootout", l.target(name))
	for l.loaded(ctx, name) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("launchd didn't let go of %s: %w", l.label(name), err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

func (l launchd) remove(ctx context.Context, name string) error {
	var err error
	if l.loaded(ctx, name) {
		err = l.unload(ctx, name)
	}
	if rmErr := os.Remove(l.path(name)); err == nil {
		err = rmErr
	}
	return err
}

func launchdPlist(label string, a Agent) []byte {
	var b strings.Builder
	text := func(tag, s string) {
		var esc bytes.Buffer
		_ = xml.EscapeText(&esc, []byte(s))
		fmt.Fprintf(&b, "<%s>%s</%s>\n", tag, esc.String(), tag)
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
<key>Label</key>
`)
	text("string", label)
	b.WriteString("<key>ProgramArguments</key>\n<array>\n")
	for _, arg := range append([]string{a.Exe}, a.Args...) {
		text("string", arg)
	}
	b.WriteString("</array>\n<key>EnvironmentVariables</key>\n<dict>\n")
	for _, e := range a.Env {
		key, value, _ := strings.Cut(e, "=")
		text("key", key)
		text("string", value)
	}
	// Started at login, and again if it was killed or crashed. By default launchd
	// waits until 10 seconds after the last start, which `beamd reload` would run
	// into. Interactive keeps macOS from slowing it down: visitors are waiting.
	b.WriteString(`</dict>
<key>RunAtLoad</key>
<true/>
<key>KeepAlive</key>
<dict>
<key>SuccessfulExit</key>
<false/>
</dict>
<key>ThrottleInterval</key>
<integer>2</integer>
<key>ProcessType</key>
<string>Interactive</string>
</dict>
</plist>
`)
	return []byte(b.String())
}
