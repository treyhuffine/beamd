package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/daemon"
)

// checkCmd authenticates against the edge and reports identity WITHOUT
// registering a tunnel or spawning the long-lived agent — a cheap
// "test connection" (vs opening a throwaway probe tunnel).
func checkCmd(args []string) {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print one JSON object and nothing else")
	insecure := fs.Bool("insecure", false, "skip edge TLS verification (self-signed dev edges only)")
	transportFlag := fs.String("transport", "", "force transport for this check: tcp, quic, or auto")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames("transport")))

	rc := resolveContext(cf)
	cfg := rc.mustAuth()
	ins := *insecure || cfg.InsecureSkipVerify
	transportMode := *transportFlag
	if transportMode == "" {
		transportMode = mustTransport(cfg)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	started := time.Now()
	c, err := client.Connect(ctx, cfg.Server, cfg.Token, client.Options{
		Version:                Version,
		InsecureSkipVerify:     ins,
		Scope:                  rc.Scope,
		YamuxStreamWindowBytes: mustYamuxWindow(),
		Transport:              transportMode,
	})
	handshakeMs := time.Since(started).Milliseconds()
	cancel()
	if err != nil {
		if *jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(struct {
				Ok          bool   `json:"ok"`
				Server      string `json:"server"`
				Error       string `json:"error"`
				Transport   string `json:"transport,omitempty"`
				HandshakeMs int64  `json:"handshakeMs"`
			}{false, cfg.Server, err.Error(), transportMode, handshakeMs})
		} else {
			fmt.Fprintln(os.Stderr, "check failed:", err)
		}
		os.Exit(1)
	}
	slug, base := c.Slug(), c.BaseDomain()
	selectedTransport := string(c.Transport())
	_ = c.Close() // no tunnel was registered; just drop the control session

	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(struct {
			Ok          bool   `json:"ok"`
			Server      string `json:"server"`
			Slug        string `json:"slug"`
			BaseDomain  string `json:"baseDomain"`
			Transport   string `json:"transport"`
			HandshakeMs int64  `json:"handshakeMs"`
		}{true, cfg.Server, slug, base, selectedTransport, handshakeMs})
		return
	}
	fmt.Printf("ok\nserver:    %s\nslug:      %s\nbase:      %s\ntransport: %s\nhandshake: %dms\n",
		cfg.Server, orDash(slug), base, selectedTransport, handshakeMs)
}

// reloadCmd restarts the account's background agent, so that a new login, scope
// or version of beamd takes effect. The detached tunnels come back with it,
// unless they are in another organization than the agent now connects to.
func reloadCmd(args []string) {
	fs := flag.NewFlagSet("reload", flag.ExitOnError)
	insecure := fs.Bool("insecure", false, "skip edge TLS verification (self-signed dev edges only)")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))

	rc := resolveContext(cf)
	cfg := rc.mustAuth()

	var tunnels *daemon.Saved
	if rc.keepsTunnels() {
		var err error
		if tunnels, err = detachedTunnels(rc.AgentSocket); err != nil {
			fmt.Fprintln(os.Stderr, "reload:", err)
			os.Exit(1)
		}
	}
	if err := stopAgent(rc.AgentSocket); err != nil {
		fmt.Fprintln(os.Stderr, "reload:", err)
		os.Exit(1)
	}
	if len(tunnels.List()) > 0 {
		var err error
		if tunnels.InScope(rc.Scope) {
			tunnels.Scope = rc.Scope
			err = tunnels.Save(rc.AgentSocket)
		} else {
			fmt.Printf("closed %s in %s\n", tunnels.Names(), tunnels.Slug)
			tunnels = nil
			err = daemon.ForgetSaved(rc.AgentSocket)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "reload:", err)
			os.Exit(1)
		}
	}

	lc := ensureAgent(rc, *insecure || cfg.InsecureSkipVerify)
	missing := waitForTunnels(lc, tunnels)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	slug := ""
	if h, err := lc.Ping(ctx); err == nil {
		slug = h.Slug
	}
	if rc.Server != "" {
		fmt.Printf("agent reloaded (%s, slug %s)\n", rc.Server, orDash(slug))
	} else {
		fmt.Printf("agent reloaded (slug %s)\n", orDash(slug))
	}
	if len(missing) > 0 {
		fmt.Printf("not back yet: %s. It keeps trying, see `beamd list`\n", strings.Join(missing, ", "))
	} else if len(tunnels.List()) > 0 {
		fmt.Printf("open again: %s\n", tunnels.Names())
	}
}

// detachedTunnels returns the account's detached tunnels, running or not. It
// asks a running agent, because one from before 0.0.14 doesn't save them.
func detachedTunnels(agentSocket string) (*daemon.Saved, error) {
	if !daemon.IsRunning(agentSocket) {
		return daemon.LoadSaved(agentSocket)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lc := daemon.NewLocalClient(agentSocket)
	health, err := lc.Ping(ctx)
	if err != nil {
		return nil, err
	}
	items, err := lc.List(ctx)
	if err != nil {
		return nil, err
	}
	saved := &daemon.Saved{Slug: health.Slug}
	for _, it := range items {
		saved.Tunnels = append(saved.Tunnels, daemon.SavedTunnel{Name: it.Name, Port: it.Port, Host: it.Host, URL: it.URL})
	}
	return saved, nil
}

// stopAgent stops the background agent, if there is one, and waits for it.
func stopAgent(agentSocket string) error {
	if agentSocket == "" || !daemon.IsRunning(agentSocket) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = daemon.NewLocalClient(agentSocket).Shutdown(ctx)
	cancel()
	if err := daemon.WaitStopped(agentSocket, 6*time.Second); err != nil {
		return fmt.Errorf("the background agent did not stop in time: %w", err)
	}
	return nil
}

// waitForTunnels gives the tunnels a few seconds to come back and returns the
// names of those that didn't.
func waitForTunnels(lc *daemon.LocalClient, tunnels *daemon.Saved) []string {
	deadline := time.Now().Add(8 * time.Second)
	for {
		up := map[string]bool{}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		items, _ := lc.List(ctx)
		cancel()
		for _, it := range items {
			up[it.Name] = it.Healthy
		}
		var missing []string
		for _, t := range tunnels.List() {
			if !up[t.Name] {
				missing = append(missing, t.Name)
			}
		}
		if len(missing) == 0 || time.Now().After(deadline) {
			return missing
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
