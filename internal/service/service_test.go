package service

import (
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var odd = Agent{
	Name: "beamd.run_443",
	Exe:  `/opt/my apps/100%/be"amd`,
	Args: []string{"agent", "--socket", `/home/a $b/x\y.sock`},
	Env:  []string{"SSL_CERT_FILE=/etc/a&b $c.pem"},
}

func TestSystemdUnitQuotes(t *testing.T) {
	unit := string(systemdUnit(odd))
	for _, line := range []string{
		`ConditionFileIsExecutable=/opt/my apps/100%%/be"amd`,
		`ExecStart="/opt/my apps/100%%/be\"amd" "agent" "--socket" "/home/a $$b/x\\y.sock"`,
		`Environment="SSL_CERT_FILE=/etc/a&b $c.pem"`,
	} {
		if !strings.Contains(unit, line+"\n") {
			t.Errorf("missing %s in\n%s", line, unit)
		}
	}
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("no systemd-analyze to check it with")
	}
	path := filepath.Join(t.TempDir(), "beamd-test.service")
	plain := systemdUnit(Agent{Name: "x", Exe: "/bin/true", Args: []string{"agent"}, Env: odd.Env})
	if err := os.WriteFile(path, plain, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("systemd-analyze", "verify", "--man=no", path).CombinedOutput(); err != nil {
		t.Errorf("systemd-analyze: %v\n%s", err, out)
	}
}

func TestLaunchdPlist(t *testing.T) {
	plist := launchdPlist("ai.beamd.agent.x", odd)
	dec := xml.NewDecoder(strings.NewReader(string(plist)))
	var texts []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("not XML: %v\n%s", err, plist)
		}
		if s, ok := tok.(xml.CharData); ok {
			texts = append(texts, string(s))
		}
	}
	all := strings.Join(texts, "|")
	for _, want := range append([]string{odd.Exe, "/etc/a&b $c.pem"}, odd.Args...) {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, plist)
		}
	}
	if runtime.GOOS != "darwin" {
		return
	}
	path := filepath.Join(t.TempDir(), "x.plist")
	if err := os.WriteFile(path, plist, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("plutil", "-lint", path).CombinedOutput(); err != nil {
		t.Errorf("plutil: %v\n%s", err, out)
	}
}

// Tests and tools that point HOME somewhere else must never touch the services
// of the person running them.
func TestNoServiceForAnotherHome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := current(); err == nil {
		t.Error("would have installed a service for a HOME that isn't the user's")
	}
}
