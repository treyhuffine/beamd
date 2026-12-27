package e2e

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
)

const rejected = `{"slug":""}`

// What a person sees when their session is cut: in the terminal running the
// tunnel, and in `beamd status` for a background one.
func TestCLI_ExplainsEndedAccess(t *testing.T) {
	beamd, _ := buildBinaries(t)
	good := `{"kind":"key","slug":"acme"}`
	app := startWebApp(t, good)
	edgeAddr := startHostedEdge(t, app)
	cfg, socket := writeCLIConfig(t, edgeAddr, "TOKEN")
	env := envWithHome(t.TempDir())
	port := strconv.Itoa(startDummyApp(t, "web"))

	foreground := startCLI(t, env, beamd, "open", port, "--as", "fg", "--config", cfg)
	foreground.waitFor("Your link is live")
	if _, stderr, code := runBeamd(t, env, beamd, "open", port, "--as", "bg", "-d", "--config", cfg); code != 0 {
		t.Fatalf("open -d: %s", stderr)
	}
	t.Cleanup(func() { stopAgent(socket) })

	app.answer(http.StatusOK, rejected)
	foreground.waitFor("beamd: tunnel offline. Access to workspace \"acme\" ended: the API key or login was revoked, " +
		"the workspace is paused, or your access was removed. Check https://www.beamd.test/dashboard\n" +
		"beamd: still trying, up to 5 minutes apart. If you logged in again or changed the key, restart this command.\n")
	if out := foreground.output(); strings.Contains(out, "level=") {
		t.Errorf("log lines around the explanation:\n%s", out)
	}

	var status string
	waitFor(t, "status to show the problem", func() bool {
		status, _, _ = runBeamd(t, env, beamd, "status", "--config", cfg)
		return strings.Contains(status, "problem: ")
	})
	if !strings.Contains(status, "Access to workspace \"acme\" ended") || !strings.Contains(status, "beamd reload") {
		t.Errorf("status:\n%s", status)
	}
	if out, _, _ := runBeamd(t, env, beamd, "status", "--json", "--config", cfg); !strings.Contains(out, `"accessProblem":"access to workspace`) {
		t.Errorf("status --json:\n%s", out)
	}

	// Opening a tunnel now says what is wrong instead of timing out.
	if _, stderr, code := runBeamd(t, env, beamd, "open", port, "--as", "more", "-d", "--config", cfg); code == 0 ||
		!strings.Contains(stderr, "access to workspace") {
		t.Errorf("open -d while cut off: exit %d, %q", code, stderr)
	}
	// Once access is back, that same command brings the background agent back.
	app.answer(http.StatusOK, good)
	waitFor(t, "open -d to work again", func() bool {
		_, _, code := runBeamd(t, env, beamd, "open", port, "--as", "more", "-d", "--config", cfg)
		return code == 0
	})
}

// Clients released before ended access existed must survive this edge: say
// something useful, not loop, and come back when access does.
//
//	BEAMD_E2E_OLD_CLIENTS=/path/beamd-v0.0.8,/path/beamd-v0.0.11 go test ./test/e2e -run OldClients
func TestCLI_OldClients(t *testing.T) {
	binaries := os.Getenv("BEAMD_E2E_OLD_CLIENTS")
	if binaries == "" {
		t.Skip("set BEAMD_E2E_OLD_CLIENTS to released beamd binaries")
	}
	for _, binary := range strings.Split(binaries, ",") {
		t.Run(filepath.Base(binary), func(t *testing.T) {
			t.Parallel()
			good := `{"kind":"key","slug":"acme","max_tunnels":1}`
			app := startWebApp(t, good)
			edgeAddr := startHostedEdge(t, app)
			cfg, _ := writeCLIConfig(t, edgeAddr, "TOKEN")
			env := envWithHome(t.TempDir())
			port := strconv.Itoa(startDummyApp(t, "web"))

			old := startCLI(t, env, binary, "open", port, "--as", "web", "--config", cfg)
			old.waitFor("tunnel live")
			host := "web.acme." + testBaseDomain
			hc := publicHTTPSClient(edgeAddr, host)
			checkResponse(t, hc, "https://"+host+"/", "web: GET /\n")

			// Over its plan's limit it shows the edge's message.
			if _, stderr, code := runBeamd(t, env, binary, "open", port, "--as", "two", "--config", cfg); code == 0 ||
				!strings.Contains(stderr, `workspace "acme" has 1 open tunnels and its limit is 1. Close one to open another`) {
				t.Errorf("second tunnel: exit %d, %q", code, stderr)
			}

			// An outage goes unnoticed.
			app.answer(http.StatusInternalServerError, "boom")
			app.waitForChecks(t, 5)
			checkResponse(t, hc, "https://"+host+"/", "web: GET /\n")

			app.answer(http.StatusOK, rejected)
			old.waitFor(`access to workspace \"acme\" ended`)
			// Give it 12 s of trying, and look at what the web app is asked. The
			// edge remembers a refusal for 20 ms here, so every try is counted.
			before := app.calls.Load()
			time.Sleep(12 * time.Second)
			tries := app.calls.Load() - before
			t.Logf("%d tries in the first 12 s after the cut; it said:\n%s", tries, old.output())
			if tries < 1 || tries > 8 {
				t.Errorf("%d tries in 12 s, want a slowing handful", tries)
			}

			app.answer(http.StatusOK, good)
			deadline := time.Now().Add(client.DefaultReconnectMax + 5*time.Second)
			for {
				resp, err := hc.Get("https://" + host + "/")
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("tunnel did not come back:\n%s", old.output())
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

// runningCLI is a beamd command left running, with its output so far.
type runningCLI struct {
	t   *testing.T
	log string
}

func startCLI(t *testing.T, env []string, binary string, args ...string) *runningCLI {
	t.Helper()
	log := filepath.Join(t.TempDir(), "output")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, f, f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
	})
	return &runningCLI{t, log}
}

func (c *runningCLI) output() string {
	b, _ := os.ReadFile(c.log)
	return string(b)
}

func (c *runningCLI) waitFor(text string) {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(c.output(), text) {
		if time.Now().After(deadline) {
			c.t.Fatalf("no %q in the output:\n%s", text, c.output())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
