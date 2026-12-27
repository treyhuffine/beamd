//go:build darwin || linux

package e2e

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// usualPort is a free port of the kind people give their apps, below the ones
// that programs get at random.
func usualPort(t *testing.T) int {
	t.Helper()
	for port := 20000 + os.Getpid()%10000; port < 32000; port++ {
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
		if err == nil {
			_ = ln.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func startApp(t *testing.T, testapp, dir string, port int) int {
	t.Helper()
	cmd := exec.Command(testapp, "--port", strconv.Itoa(port))
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitFor(t, "the app to start", func() bool { return listensOn(port) })
	return port
}

func listensOn(port int) bool {
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err == nil {
		_ = conn.Close()
	}
	return err == nil
}

// `beamd run` finds an app that uses its own port, and in a package script the
// app starts whether or not there's a link.
func TestCLI_RunFindsThePort(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, testapp := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	cfg, _ := writeCLIConfig(t, edgeAddr, "T1")
	env := envWithHome(t.TempDir())
	project := filepath.Join(t.TempDir(), "shop")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)

	port := usualPort(t)
	// A script that starts Beamd inside of `beamd run` gets the outer link.
	inner := "exec " + beamd + " run --config " + cfg + " " + testapp + " --port " + strconv.Itoa(port)
	run := startForeground(t, env, beamd, "run", "--name", "My Shop", "--config", cfg, "sh", "-c", inner)
	host := "my-shop.turing." + testBaseDomain
	run.waitForURL(host)
	if got := linkStatus(edgeAddr, host); got != http.StatusOK {
		t.Errorf("the link answers %d", got)
	}
	if out := run.out.String(); !strings.Contains(out, "http://localhost:"+strconv.Itoa(port)) || strings.Count(out, "Your link is live") != 1 {
		t.Errorf("run printed\n%s", out)
	}
	_ = run.cmd.Process.Signal(syscall.SIGINT)
	run.waitForExit()
	waitFor(t, "the app to stop", func() bool { return !listensOn(port) })

	script := append(envWithHome(t.TempDir()), "npm_lifecycle_event=dev", "npm_command=run-script")
	stdout, stderr, code := runBeamd(t, script, beamd, "run", "sh", "-c", "echo app; exit 4")
	if stdout != "app\n" || code != 4 || !strings.Contains(stderr, "no link this time") {
		t.Errorf("a script without a login: exit %d\n%s%s", code, stdout, stderr)
	}
	stdout, stderr, code = runBeamd(t, append(env, "BEAMD=0"), beamd, "run", "--config", cfg, "echo", "app")
	if stdout != "app\n" || stderr != "" || code != 0 {
		t.Errorf("BEAMD=0: exit %d\n%s%s", code, stdout, stderr)
	}
}

// `beamd open` without a port opens the app running from this folder, and doesn't
// guess when there's more than one.
func TestCLI_OpenFindsTheApp(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, testapp := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	cfg, socket := writeCLIConfig(t, edgeAddr, "T1")
	t.Cleanup(func() { stopAgent(socket) })
	env := envWithHome(t.TempDir())
	project := filepath.Join(t.TempDir(), "shop")
	api := filepath.Join(project, "api")
	for _, dir := range []string{filepath.Join(project, ".git"), api} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	open := func(args ...string) (name string, port int, stderr string, code int) {
		t.Helper()
		stdout, stderr, code := runBeamd(t, env, beamd, append([]string{"open", "-d", "--json", "--config", cfg}, args...)...)
		var opened struct {
			Name string `json:"name"`
			Port int    `json:"port"`
		}
		_ = json.Unmarshal([]byte(stdout), &opened)
		return opened.Name, opened.Port, stderr, code
	}

	if _, _, stderr, code := open(); code != 2 || !strings.Contains(stderr, "no app is running from this folder") {
		t.Errorf("nothing running: exit %d %q", code, stderr)
	}
	// A helper someone runs here isn't an app, and a link would make it public.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	helperPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	helper := startApp(t, testapp, project, helperPort)
	if _, _, stderr, code := open(); code != 2 || !strings.Contains(stderr, "beamd open "+strconv.Itoa(helper)) {
		t.Errorf("only a helper: exit %d %q", code, stderr)
	}
	web := startApp(t, testapp, project, usualPort(t))
	if name, port, stderr, code := open(); code != 0 || name != "shop" || port != web {
		t.Errorf("one app: exit %d, %q on %d, want shop on %d\n%s", code, name, port, web, stderr)
	}
	second := startApp(t, testapp, api, usualPort(t))
	_, _, stderr, code := open()
	if code != 2 || !strings.Contains(stderr, "beamd open "+strconv.Itoa(web)) || !strings.Contains(stderr, "beamd open "+strconv.Itoa(second)) {
		t.Errorf("two apps: exit %d\n%s", code, stderr)
	}
	if name, port, stderr, code := open("--port", strconv.Itoa(second), "--name", "The API"); code != 0 || name != "the-api" || port != second {
		t.Errorf("--port and --name: exit %d, %q on %d\n%s", code, name, port, stderr)
	}
}
