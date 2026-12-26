package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/dynamismlabs/beamd/internal/config"
)

// releasesPage serves version as the newest release, with program in it.
func releasesPage(t *testing.T, version string, program func() []byte) string {
	t.Helper()
	name := fmt.Sprintf("beamd_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	archive := func() []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		body := program()
		_ = tw.WriteHeader(&tar.Header{Name: "beamd", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(body)
		_ = tw.Close()
		_ = gz.Close()
		return buf.Bytes()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/tag/v"+version, http.StatusFound)
	})
	mux.HandleFunc("/download/v"+version+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(archive()), name)
	})
	mux.HandleFunc("/download/v"+version+"/"+name, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func buildVersion(t *testing.T, path, version, page string) {
	t.Helper()
	flags := "-X main.Version=" + version + " -X main.releasesPage=" + page
	if out, err := exec.Command("go", "build", "-ldflags", flags, "-o", path, "github.com/dynamismlabs/beamd/cmd/beamd").CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", version, err, out)
	}
}

// Someone on 1.0.0 hears about 1.1.0 when they open a link, runs the command it
// names, and their background link comes back on the new version.
func TestCLI_HearsAboutAnUpdateAndGetsIt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	next := filepath.Join(t.TempDir(), "beamd-1.1.0")
	page := releasesPage(t, "1.1.0", func() []byte {
		b, err := os.ReadFile(next)
		if err != nil {
			t.Error(err)
		}
		return b
	})
	buildVersion(t, next, "1.1.0", page)
	installed := filepath.Join(t.TempDir(), "beamd")
	buildVersion(t, installed, "1.0.0", page)

	port := strconv.Itoa(startDummyApp(t, "web"))
	_, edgeAddr := startEdgeCfg(t, map[string]string{"T1": "acme"}, func(c *config.Server) { c.ReleasesURL = page })
	a := logIn(t, edgeAddr, "T1")
	a.beamd = installed
	web := "web.acme." + testBaseDomain

	const notice = "beamd: version 1.1.0 is out, this is 1.0.0. Update with `beamd upgrade`."
	stdout, stderr, _ := runBeamd(t, a.env, a.beamd, "open", port, "-d", "--as", "web")
	if stdout != "https://"+web+"\n" || !strings.Contains(stderr, notice) {
		t.Errorf("open printed %q and %q", stdout, stderr)
	}
	if _, stderr, _ := runBeamd(t, a.env, a.beamd, "open", port, "-d", "--as", "web"); strings.Contains(stderr, "is out") {
		t.Errorf("open mentioned the update twice in a day: %q", stderr)
	}
	stdout, stderr, _ = runBeamd(t, a.env, a.beamd, "open", port, "-d", "--as", "web", "--json")
	var opened struct {
		Update struct{ Version, Command string }
	}
	if err := json.Unmarshal([]byte(stdout), &opened); err != nil || opened.Update.Version != "1.1.0" || opened.Update.Command != "beamd upgrade" {
		t.Errorf("open --json printed %q (%v)", stdout, err)
	}
	if strings.Contains(stderr, "is out") {
		t.Errorf("open --json also wrote %q", stderr)
	}
	if out := a.run("status"); !strings.Contains(out, "version 1.1.0 is out") {
		t.Errorf("status said:\n%s", out)
	}

	if out := a.run("upgrade", "--check"); out != "Beamd 1.1.0 is out, this is 1.0.0. Run `beamd upgrade`\n" {
		t.Errorf("upgrade --check said %q", out)
	}
	if out := a.run("version"); out != "1.0.0\n" {
		t.Fatalf("--check changed the version to %q", out)
	}

	// The project here is about another organization. Upgrading isn't.
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "beamd.yaml"), []byte("server: other.example.com\nscope: other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(a.beamd, "upgrade")
	cmd.Env, cmd.Dir = a.env, project
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Beamd is now 1.1.0 (it was 1.0.0)") || !strings.Contains(string(out), "open again: web") {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	if out := a.run("version"); out != "1.1.0\n" {
		t.Errorf("the version is %q", out)
	}
	waitForLink(t, edgeAddr, web)
	if out := a.run("status", "--json"); !strings.Contains(out, `"agentVersion":"1.1.0"`) || strings.Contains(out, `"update"`) {
		t.Errorf("status --json said %s", out)
	}
	if out := a.run("upgrade"); out != "Beamd 1.1.0 is the newest version\n" {
		t.Errorf("a second upgrade said %q", out)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(installed), ".beamd-upgrade-*")); len(left) > 0 {
		t.Errorf("upgrade left %v", left)
	}
}

func TestCLI_ABrokenUpdateChangesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries + spawns processes")
	}
	page := releasesPage(t, "1.1.0", func() []byte { return []byte("#!/bin/sh\nexit 1\n") })
	installed := filepath.Join(t.TempDir(), "beamd")
	buildVersion(t, installed, "1.0.0", page)
	env := envWithHome(t.TempDir())
	_, stderr, code := runBeamd(t, env, installed, "upgrade")
	if code != 1 || !strings.Contains(stderr, "nothing changed") {
		t.Errorf("upgrade exited %d and said %q", code, stderr)
	}
	if out, _, _ := runBeamd(t, env, installed, "version"); out != "1.0.0\n" {
		t.Errorf("the version is %q", out)
	}
}

// A self-hosted edge calls nobody. It tells clients to follow its own version.
func TestEdge_TellsClientsItsOwnVersion(t *testing.T) {
	port := startDummyApp(t, "web")
	_, edgeAddr := startEdge(t, map[string]string{"T1": "acme"}) // version "test"
	c := connectClient(t, edgeAddr, "T1")
	if _, err := c.Register("web", port); err != nil {
		t.Fatal(err)
	}
	if got := c.LatestVersion(); got != "" {
		t.Errorf("an edge built from source said %q", got)
	}
}
