//go:build darwin || linux

package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/daemon"
)

// foreground is a beamd command somebody left running in a terminal.
type foreground struct {
	t    *testing.T
	cmd  *exec.Cmd
	out  *safeBuffer
	done chan error
}

func startForeground(t *testing.T, env []string, name string, args ...string) *foreground {
	t.Helper()
	f := &foreground{t: t, cmd: exec.Command(name, args...), out: &safeBuffer{}, done: make(chan error, 1)}
	f.cmd.Env = env
	f.cmd.Stdout, f.cmd.Stderr = f.out, f.out
	if err := f.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { f.done <- f.cmd.Wait() }()
	t.Cleanup(func() { _ = f.cmd.Process.Kill() })
	return f
}

func (f *foreground) waitForURL(host string) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(f.out.String(), "https://"+host) {
		if time.Now().After(deadline) {
			f.t.Fatalf("%v never printed its link:\n%s", f.cmd.Args, f.out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *foreground) waitForExit() {
	f.t.Helper()
	select {
	case <-f.done:
	case <-time.After(8 * time.Second):
		f.t.Fatalf("%v is still running:\n%s", f.cmd.Args, f.out.String())
	}
}

func linkStatus(edgeAddr, host string) int {
	resp, err := publicHTTPSClient(edgeAddr, host).Get("https://" + host + "/")
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func waitForLinkGone(t *testing.T, edgeAddr, host string) {
	t.Helper()
	waitUntil(t, host+" to close", 5*time.Second, func() bool {
		return linkStatus(edgeAddr, host) == http.StatusNotFound
	})
}

func listTunnels(t *testing.T, env []string, beamd, cfg string) map[string]daemon.ListItem {
	t.Helper()
	stdout, stderr, code := runBeamd(t, env, beamd, "list", "--json", "--config", cfg)
	var items []daemon.ListItem
	if err := json.Unmarshal([]byte(stdout), &items); code != 0 || err != nil {
		t.Fatalf("list: exit %d, %v\n%s%s", code, err, stdout, stderr)
	}
	byName := make(map[string]daemon.ListItem)
	for _, item := range items {
		byName[item.Name] = item
	}
	return byName
}

func TestCLI_ListAndCloseCoverEveryTunnel(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, testapp := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	cfg, socket := writeCLIConfig(t, edgeAddr, "T1")
	t.Cleanup(func() { stopAgent(socket); _ = os.RemoveAll(strings.TrimSuffix(socket, ".sock") + ".d") })
	env := envWithHome(t.TempDir())
	host := func(name string) string { return name + ".turing." + testBaseDomain }
	port := startDummyApp(t, "app")

	open := startForeground(t, env, beamd, "open", fmt.Sprint(port), "--as", "one", "--config", cfg)
	open.waitForURL(host("one"))
	run := startForeground(t, env, beamd, "run", "two", "--config", cfg, "--", testapp)
	run.waitForURL(host("two"))
	// No agent was needed so far, and one joining doesn't hide the others.
	if got := listTunnels(t, env, beamd, cfg); len(got) != 2 {
		t.Fatalf("list without an agent = %+v, want one and two", got)
	}
	if _, stderr, code := runBeamd(t, env, beamd, "open", fmt.Sprint(port), "--as", "three", "-d", "--config", cfg); code != 0 {
		t.Fatalf("open -d: %s", stderr)
	}

	got := listTunnels(t, env, beamd, cfg)
	if len(got) != 3 || !got["one"].Foreground || !got["two"].Foreground || got["three"].Foreground {
		t.Fatalf("list = %+v, want one and two in a terminal, and three", got)
	}
	if one := got["one"]; one.Port != port || one.URL != "https://"+host("one") || !one.Healthy {
		t.Errorf("one = %+v", one)
	}
	text, _, _ := runBeamd(t, env, beamd, "list", "--config", cfg)
	if strings.Count(text, "(in a terminal)") != 2 {
		t.Errorf("list doesn't say which are in a terminal:\n%s", text)
	}

	for name, command := range map[string]*foreground{"one": open, "two": run} {
		stdout, stderr, code := runBeamd(t, env, beamd, "close", name, "--config", cfg)
		if code != 0 || !strings.Contains(stdout, "removed") {
			t.Fatalf("close %s: exit %d %s%s", name, code, stdout, stderr)
		}
		// It is closed by the time the command returns.
		if status := linkStatus(edgeAddr, host(name)); status != http.StatusNotFound {
			t.Errorf("%s answers %d after close", name, status)
		}
		command.waitForExit()
		if code := command.cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("%s exited with %d:\n%s", name, code, command.out.String())
		}
	}
	waitUntil(t, "the app that run started to stop", 5*time.Second, func() bool {
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", got["two"].Port))
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})
	if left := listTunnels(t, env, beamd, cfg); len(left) != 1 || left["three"].Name == "" {
		t.Errorf("list = %+v, want only three left", left)
	}
	if stdout, _, code := runBeamd(t, env, beamd, "close", "one", "--config", cfg); code != 0 || !strings.Contains(stdout, "no tunnel named") {
		t.Errorf("closing it twice: exit %d %q", code, stdout)
	}
}

// Closing the terminal window sends SIGHUP and nothing else.
func TestCLI_ClosingTheTerminalClosesTheLink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, testapp := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	cfg, socket := writeCLIConfig(t, edgeAddr, "T1")
	t.Cleanup(func() { _ = os.RemoveAll(strings.TrimSuffix(socket, ".sock") + ".d") })
	env := envWithHome(t.TempDir())
	host := func(name string) string { return name + ".turing." + testBaseDomain }

	run := startForeground(t, env, beamd, "run", "app", "--config", cfg, "--", testapp)
	run.waitForURL(host("app"))
	port := listTunnels(t, env, beamd, cfg)["app"].Port
	// nohup asks for the opposite, and gets it.
	kept := startForeground(t, env, "nohup", beamd, "open", fmt.Sprint(startDummyApp(t, "kept")), "--as", "kept", "--config", cfg)
	kept.waitForURL(host("kept"))

	_ = run.cmd.Process.Signal(syscall.SIGHUP)
	_ = kept.cmd.Process.Signal(syscall.SIGHUP)
	run.waitForExit()
	waitForLinkGone(t, edgeAddr, host("app"))
	if conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		_ = conn.Close()
		t.Error("the app that run started is still running")
	}
	if status := linkStatus(edgeAddr, host("kept")); status != http.StatusOK {
		t.Errorf("the link under nohup answers %d, want it still open", status)
	}
	_ = kept.cmd.Process.Signal(syscall.SIGTERM)
	kept.waitForExit()
}

// Ctrl-C has to work right away on a network where connecting takes forever.
func TestCLI_StoppingWhileConnecting(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, _ := buildBinaries(t)
	silent, err := net.Listen("tcp", "127.0.0.1:0") // takes connections, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	cfg, _ := writeCLIConfig(t, silent.Addr().String(), "T1")
	open := startForeground(t, envWithHome(t.TempDir()), beamd, "open", "3000", "--as", "app", "--config", cfg)
	time.Sleep(300 * time.Millisecond)
	started := time.Now()
	_ = open.cmd.Process.Signal(syscall.SIGINT)
	open.waitForExit()
	if took := time.Since(started); took > time.Second {
		t.Errorf("Ctrl-C took %s", took)
	}
}

// Installed from npm, `beamd` is a small Node script. Stopping that script has
// to stop the tunnel, or a link stays public with nobody aware of it.
func TestCLI_StoppingTheNpmLauncherClosesTheLink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs Node")
	}
	beamd, _ := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	port := startDummyApp(t, "app")
	shim, err := filepath.Abs("../../npm/shim.cjs")
	if err != nil {
		t.Fatal(err)
	}

	// What `npm install @beamd/cli` leaves on disk for this platform.
	modules := t.TempDir()
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	pkg := filepath.Join(modules, "@beamd", "cli-"+runtime.GOOS+"-"+arch)
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(beamd, filepath.Join(pkg, "bin", "beamd")); err != nil {
		t.Fatal(err)
	}
	// Makes any Node behave like one from before process.execve existed.
	oldNode := filepath.Join(modules, "old-node.cjs")
	if err := os.WriteFile(oldNode, []byte("delete process.execve;"), 0o644); err != nil {
		t.Fatal(err)
	}
	hasExecve := exec.Command(node, "-e", "process.exit(typeof process.execve === 'function' ? 0 : 1)").Run() == nil

	for _, tt := range []struct {
		name   string
		args   []string
		signal syscall.Signal
		skip   bool
	}{
		{"term", nil, syscall.SIGTERM, false},
		{"hangup", nil, syscall.SIGHUP, false},
		{"kill", nil, syscall.SIGKILL, !hasExecve},
		{"old-term", []string{"--require", oldNode}, syscall.SIGTERM, false},
		{"old-hangup", []string{"--require", oldNode}, syscall.SIGHUP, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skip {
				t.Skip("this Node can't hand over its process")
			}
			t.Parallel()
			cfg, socket := writeCLIConfig(t, edgeAddr, "T1")
			t.Cleanup(func() { _ = os.RemoveAll(strings.TrimSuffix(socket, ".sock") + ".d") })
			env := append(envWithHome(t.TempDir()), "NODE_PATH="+modules)
			host := tt.name + ".turing." + testBaseDomain
			args := append(tt.args, shim, "open", fmt.Sprint(port), "--as", tt.name, "--config", cfg)
			f := startForeground(t, env, node, args...)
			f.waitForURL(host)
			if strings.Contains(f.out.String(), "Warning") {
				t.Errorf("Node printed a warning:\n%s", f.out.String())
			}

			_ = f.cmd.Process.Signal(tt.signal)
			f.waitForExit()
			if tt.signal == syscall.SIGKILL {
				// Nothing was left to say goodbye. Over QUIC the edge finds out
				// up to a minute later, but the app is out of reach already.
				if status := linkStatus(edgeAddr, host); status == http.StatusOK {
					t.Error("the app still answers")
				}
			} else {
				waitForLinkGone(t, edgeAddr, host)
			}
			if left := listTunnels(t, env, beamd, cfg); len(left) != 0 {
				t.Errorf("still listed: %+v", left)
			}
		})
	}
}
