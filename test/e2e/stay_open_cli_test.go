package e2e

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/daemon"
)

// account is a login on a computer of its own, as far as beamd can tell. Its
// HOME isn't the user's, so the agent never becomes a real service here.
// scripts/stay-open-test.sh covers that part.
type account struct {
	t            *testing.T
	beamd, edge  string
	home, socket string
	env          []string
}

func logIn(t *testing.T, edgeAddr, token string) *account {
	t.Helper()
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, _ := buildBinaries(t)
	home, err := os.MkdirTemp("/tmp", "beamd-home-") // short: it holds a unix socket
	if err != nil {
		t.Fatal(err)
	}
	a := &account{t: t, beamd: beamd, edge: edgeAddr, home: home, env: append(envWithHome(home), "BEAMD_TRANSPORT="+e2eTransport(t))}
	a.run("login", "--server", edgeAddr, "--token", token, "--insecure")
	key := strings.ReplaceAll(edgeAddr, ":", "_")
	a.socket = filepath.Join(home, ".beamd", "agents", key+".sock")
	t.Cleanup(func() {
		stopAgent(a.socket)
		_ = os.RemoveAll(home)
	})
	return a
}

func (a *account) run(args ...string) string {
	a.t.Helper()
	stdout, stderr, code := runBeamd(a.t, a.env, a.beamd, args...)
	if code != 0 {
		a.t.Fatalf("beamd %v: exit %d\n%s%s", args, code, stdout, stderr)
	}
	return stdout + stderr
}

// endAgent ends the agent from outside, the way a task cleanup or a shutdown
// does. After a SIGKILL over QUIC the edge holds the names for another minute.
func (a *account) endAgent() {
	stopAgent(a.socket)
	waitUntil(a.t, "the agent to be gone", 8*time.Second, func() bool { return !daemon.IsRunning(a.socket) })
}

func (a *account) list() map[string]daemon.ListItem {
	a.t.Helper()
	var items []daemon.ListItem
	if err := json.Unmarshal([]byte(a.run("list", "--json")), &items); err != nil {
		a.t.Fatal(err)
	}
	byName := map[string]daemon.ListItem{}
	for _, item := range items {
		byName[item.Name] = item
	}
	return byName
}

func waitForLink(t *testing.T, edgeAddr, host string) {
	t.Helper()
	waitUntil(t, host+" to open", 15*time.Second, func() bool { return linkStatus(edgeAddr, host) == 200 })
}

func TestCLI_DetachedTunnelsStayUntilClosed(t *testing.T) {
	port := strconv.Itoa(startDummyApp(t, "web"))
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"})
	a := logIn(t, edgeAddr, "T1")
	web, api := "web.acme."+testBaseDomain, "api.acme."+testBaseDomain

	a.run("open", port, "-d", "--as", "web")
	a.run("open", port, "-d", "--as", "api")

	// A new agent has them all, whether the old one was asked to stop or not.
	if out := a.run("reload"); !strings.Contains(out, "open again: api, web") {
		t.Errorf("reload said:\n%s", out)
	}
	waitForLink(t, edgeAddr, web)
	waitForLink(t, edgeAddr, api)

	a.endAgent()
	if got := a.list(); len(got) != 2 || got["web"].Healthy || got["web"].URL != "https://"+web {
		t.Errorf("with the agent gone, list = %+v", got)
	}
	if out := a.run("status"); !strings.Contains(out, "2 tunnels are waiting") {
		t.Errorf("status said:\n%s", out)
	}
	// Closing one now has to count as well.
	a.run("close", "api")
	a.run("reload")
	waitForLink(t, edgeAddr, web)
	if got := a.list(); len(got) != 1 || !got["web"].Healthy {
		t.Errorf("after closing api, list = %+v", got)
	}

	a.run("close", "web")
	waitForLinkGone(t, edgeAddr, web)
	if _, err := os.Stat(strings.TrimSuffix(a.socket, ".sock") + ".json"); !os.IsNotExist(err) {
		t.Errorf("the saved tunnels should be gone with the last one: %v", err)
	}
}

// People update beamd while an agent from before is still running.
func TestCLI_ReloadKeepsTheTunnelsOfAnOlderAgent(t *testing.T) {
	port := startDummyApp(t, "web")
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"})
	a := logIn(t, edgeAddr, "T1")
	web := "web.acme." + testBaseDomain

	if err := os.MkdirAll(filepath.Dir(a.socket), 0o700); err != nil {
		t.Fatal(err)
	}
	c := connectClient(t, edgeAddr, "T1")
	old := daemon.New(c, a.socket) // saves nothing and doesn't tell its version
	stopped := make(chan struct{})
	go func() {
		_ = old.Serve()
		_ = c.Close()
		close(stopped)
	}()
	waitUntil(t, "the older agent", 5*time.Second, func() bool { return daemon.IsRunning(a.socket) })

	out := a.run("open", strconv.Itoa(port), "-d", "--as", "web")
	if !strings.Contains(out, "beamd reload") {
		t.Errorf("open -d should point out the older agent, said:\n%s", out)
	}
	a.run("reload")
	<-stopped
	waitForLink(t, edgeAddr, web)
	if out := a.run("status"); strings.Contains(out, "beamd reload") {
		t.Errorf("status still points out an older agent:\n%s", out)
	}
}

func TestCLI_LogoutClosesDetachedTunnels(t *testing.T) {
	port := startDummyApp(t, "web")
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"})
	a := logIn(t, edgeAddr, "T1")
	a.run("open", strconv.Itoa(port), "-d", "--as", "web")
	if out := a.run("logout"); !strings.Contains(out, "closed web") {
		t.Errorf("logout said:\n%s", out)
	}
	waitForLinkGone(t, edgeAddr, "web.acme."+testBaseDomain)
	if daemon.IsRunning(a.socket) {
		t.Error("the agent is still running")
	}
	if s, err := daemon.LoadSaved(a.socket); s != nil || err != nil {
		t.Errorf("logging in again would bring back %s (%v)", s.Names(), err)
	}
}

// An app that brings its own --config reopens what it needs, so an agent it
// starts must not bring anything back.
func TestCLI_ExplicitConfigKeepsNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, _ := buildBinaries(t)
	port := strconv.Itoa(startDummyApp(t, "web"))
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"})
	cfg, socket := writeCLIConfig(t, edgeAddr, "T1")
	env := envWithHome(t.TempDir())
	t.Cleanup(func() { stopAgent(socket) })

	if _, stderr, code := runBeamd(t, env, beamd, "open", port, "-d", "--as", "web", "--config", cfg); code != 0 {
		t.Fatal(stderr)
	}
	if _, stderr, code := runBeamd(t, env, beamd, "reload", "--config", cfg); code != 0 {
		t.Fatal(stderr)
	}
	if got := listTunnels(t, env, beamd, cfg); len(got) != 0 {
		t.Errorf("list = %+v", got)
	}
}

// Only a script needs telling that the link ends with the command.
func TestCLI_ForegroundOpenSaysHowToKeepTheLink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, _ := buildBinaries(t)
	port := strconv.Itoa(startDummyApp(t, "web"))
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"})
	cfg, _ := writeCLIConfig(t, edgeAddr, "T1")

	f := startForeground(t, envWithHome(t.TempDir()), beamd, "open", port, "--as", "web", "--config", cfg)
	f.waitForURL("web.acme." + testBaseDomain)
	waitUntil(t, "the hint", 5*time.Second, func() bool { return strings.Contains(f.out.String(), "with -d") })
	_ = f.cmd.Process.Signal(syscall.SIGTERM)
	f.waitForExit()
}

// Shutdown may still be cleaning up when the listener is already closed. The
// process exits when Serve returns, so Serve has to wait for it.
func TestDaemon_ServeReturnsAfterCleanup(t *testing.T) {
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"})
	dir, err := os.MkdirTemp("/tmp", "beamd-d-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "a.sock")
	for range 20 {
		if err := (&daemon.Saved{}).Save(socket); err != nil {
			t.Fatal(err)
		}
		d := daemon.New(connectClient(t, edgeAddr, "T1"), socket)
		d.Keep(daemon.Saved{})
		done := make(chan error, 1)
		go func() { done <- d.Serve() }()
		waitUntil(t, "the socket", 5*time.Second, func() bool { return daemon.IsRunning(socket) })
		go func() { _ = d.Shutdown(context.Background()) }()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if s, _ := daemon.LoadSaved(socket); s != nil {
			t.Fatal("Serve returned before the empty list was removed")
		}
	}
}
