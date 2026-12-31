package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
)

// agentSocketPath is short, because macOS caps unix socket paths at 104 bytes.
func agentSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "beamd-held-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "a.sock")
}

func TestHeldTunnelIsListedAndClosed(t *testing.T) {
	agent := agentSocketPath(t)
	ctx := context.Background()
	open, retries := true, 0
	visits := &Visits{}
	visits.Add(client.Visit{Name: "app", Method: "GET", Path: "/", Status: 200})
	held, err := Hold(agent,
		func() ListItem { return ListItem{Name: "app", Port: 3000, URL: "https://app.test", Healthy: open} },
		func() { open = false }, func() { retries++ }, visits)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	for path, want := range map[string]os.FileMode{heldDir(agent): 0o700, held.path: 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v, want mode %o", path, info, err, want)
		}
	}
	items, err := ListAll(ctx, agent)
	if err != nil || len(items) != 1 || items[0].Name != "app" || !items[0].Foreground || !items[0].Healthy {
		t.Fatalf("list = %+v, %v", items, err)
	}

	if RetryAll(ctx, agent); retries != 1 {
		t.Errorf("told to try again %d times, want 1", retries)
	}
	sockets := OpenSockets(ctx, agent)
	if len(sockets) != 1 {
		t.Fatalf("sockets = %v", sockets)
	}
	if got, err := NewLocalClient(sockets[0]).Visits(ctx, 0); err != nil || len(got) != 1 || got[0].Path != "/" || got[0].Seq != 1 {
		t.Errorf("visits = %+v, %v", got, err)
	}

	if removed, err := CloseAny(ctx, agent, "other", "", ""); removed || err != nil {
		t.Errorf("closing another name: %v, %v", removed, err)
	}
	select {
	case <-held.Closed():
		t.Fatal("closed by somebody else's name")
	default:
	}
	if removed, err := CloseAny(ctx, agent, "app", "", ""); !removed || err != nil {
		t.Fatalf("close: %v, %v", removed, err)
	}
	if open {
		t.Error("close answered before the tunnel was down")
	}
	select {
	case <-held.Closed():
	case <-time.After(time.Second):
		t.Error("the command wasn't told to stop")
	}

	held.Release()
	if items, err := ListAll(ctx, agent); err != nil || len(items) != 0 {
		t.Errorf("list after the end = %+v, %v", items, err)
	}
}

func TestListRemovesWhatADeadProcessLeft(t *testing.T) {
	agent := agentSocketPath(t)
	if err := os.MkdirAll(heldDir(agent), 0o700); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(heldDir(agent), "1.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: left, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false) // what kill -9 does
	_ = ln.Close()

	if items, err := ListAll(context.Background(), agent); err != nil || len(items) != 0 {
		t.Fatalf("list = %+v, %v", items, err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("the dead process's file is still there: %v", err)
	}
}

// Two organizations can use the same name, each in its own terminal.
func TestCloseAsksWhichOrganization(t *testing.T) {
	agent := agentSocketPath(t)
	ctx := context.Background()
	closed := map[string]bool{}
	for i, slug := range []string{"acme", "umbrella"} {
		held, err := Hold(agent,
			func() ListItem { return ListItem{Name: "api", URL: "https://api-" + slug + ".test", Slug: slug} },
			func() { closed[slug] = true }, func() {}, &Visits{})
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		// One process holds one tunnel, so make room for the next one.
		if err := os.Rename(held.path, filepath.Join(heldDir(agent), strconv.Itoa(i+1)+".sock")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CloseAny(ctx, agent, "api", "", ""); err == nil || len(closed) != 0 {
		t.Fatalf("closed %v without knowing which, err %v", closed, err)
	}
	// Naming an organization that doesn't have it closes nothing.
	if removed, err := CloseAny(ctx, agent, "api", "initech", "acme"); removed || err != nil || len(closed) != 0 {
		t.Fatalf("close in another organization: %v, %v, closed %v", removed, err, closed)
	}
	if removed, err := CloseAny(ctx, agent, "api", "umbrella", "acme"); !removed || err != nil {
		t.Fatalf("close: %v, %v", removed, err)
	}
	if !closed["umbrella"] || closed["acme"] {
		t.Errorf("closed %v, want only umbrella", closed)
	}
	if removed, err := CloseAny(ctx, agent, "api", "", "acme"); !removed || err != nil || !closed["acme"] {
		t.Errorf("close with a default organization: %v, %v, closed %v", removed, err, closed)
	}
}

// A tunnel that couldn't be listed still works, so nothing may crash on it.
func TestUnlistedTunnel(t *testing.T) {
	var held *Held
	held.Release()
	select {
	case <-held.Closed():
		t.Error("closed")
	default:
	}
	if _, err := Hold(filepath.Join("/tmp", string(make([]byte, 200))), nil, nil, nil, nil); err == nil {
		t.Error("want an error for a path no socket can have")
	}
}
