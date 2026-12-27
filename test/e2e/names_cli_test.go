package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Links nobody named are called after the project, and `beamd logs` shows who
// visited them.
func TestCLI_ProjectNamesAndLogs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	beamd, _ := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	cfg, socket := writeCLIConfig(t, edgeAddr, "T1")
	t.Cleanup(func() { stopAgent(socket); _ = os.RemoveAll(strings.TrimSuffix(socket, ".sock") + ".d") })
	env := envWithHome(t.TempDir())
	project := filepath.Join(t.TempDir(), "My Shop")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	open := func(port int, more ...string) string {
		t.Helper()
		args := append([]string{"open", strconv.Itoa(port), "-d", "--json", "--config", cfg}, more...)
		stdout, stderr, code := runBeamd(t, env, beamd, args...)
		var opened struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(stdout), &opened); code != 0 || err != nil {
			t.Fatalf("%v: exit %d, %v\n%s%s", args, code, err, stdout, stderr)
		}
		return opened.Name
	}

	web, api, old := startDummyApp(t, "web"), startDummyApp(t, "api"), startDummyApp(t, "old")
	if got := open(web); got != "my-shop" {
		t.Errorf("first app's link is %q", got)
	}
	second := fmt.Sprintf("my-shop-%d", api)
	if got := open(api); got != second {
		t.Errorf("second app's link is %q, want %q", got, second)
	}
	if again, other := open(web), open(api); again != "my-shop" || other != second {
		t.Errorf("opened again they are %q and %q", again, other)
	}
	// A link from before names came from the project keeps its address.
	open(old, "--as", strconv.Itoa(old))
	if got := open(old); got != strconv.Itoa(old) {
		t.Errorf("the link named after its port became %q", got)
	}
	// An app in a terminal can't take the name of one in the background.
	host := "my-shop.turing." + testBaseDomain
	fg := startForeground(t, env, beamd, "open", strconv.Itoa(startDummyApp(t, "fg")), "--config", cfg)
	fg.waitForURL("my-shop-")

	checkResponse(t, publicHTTPSClient(edgeAddr, host), "https://"+host+"/cart?token=secret", "web: GET /cart\n")
	var logs string
	waitFor(t, "the visit to show in beamd logs", func() bool {
		logs, _, _ = runBeamd(t, env, beamd, "logs", "my-shop", "--config", cfg)
		return strings.Contains(logs, "/cart")
	})
	if !strings.Contains(logs, "GET") || !strings.Contains(logs, "200") || strings.Contains(logs, "secret") {
		t.Errorf("logs:\n%s", logs)
	}
	var visit struct{ Name, Method, Path string }
	stdout, _, _ := runBeamd(t, env, beamd, "logs", "--json", "--config", cfg)
	if err := json.Unmarshal([]byte(stdout), &visit); err != nil || visit.Name != "my-shop" || visit.Path != "/cart" {
		t.Errorf("logs --json: %v\n%s", err, stdout)
	}
	if stdout, _, _ := runBeamd(t, env, beamd, "logs", second, "--config", cfg); !strings.Contains(stdout, "no visits yet") {
		t.Errorf("logs of a link nobody visited: %q", stdout)
	}
	if _, stderr, code := runBeamd(t, env, beamd, "logs", "nope", "--config", cfg); code != 1 || !strings.Contains(stderr, "no link named") {
		t.Errorf("logs of no link: exit %d %q", code, stderr)
	}

	// The port you opened works for closing too.
	if stdout, _, code := runBeamd(t, env, beamd, "close", strconv.Itoa(web), "--config", cfg); code != 0 || !strings.Contains(stdout, "removed") {
		t.Errorf("close by port: exit %d %q", code, stdout)
	}
	if left := listTunnels(t, env, beamd, cfg); left["my-shop"].Name != "" || left[second].Name == "" {
		t.Errorf("list = %+v, want my-shop gone and %s open", left, second)
	}
}
