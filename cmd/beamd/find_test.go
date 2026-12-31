package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dynamismlabs/beamd/internal/localapp"
)

func TestSharedFlags(t *testing.T) {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	as := fs.String("as", "", "")
	fs.StringVar(as, "name", "", "")
	fs.String("code", "", "")
	fs.Bool("insecure", false, "")
	fs.Bool("quiet", false, "")
	fs.String("server", "", "")
	if err := fs.Parse([]string{"--name", "My Shop", "--insecure", "--code", "abc", "--quiet"}); err != nil {
		t.Fatal(err)
	}
	// `beamd run` has no --quiet, and nobody passed --server.
	want := []string{"--code=abc", "--insecure=true", "--name=My Shop"}
	if got := sharedFlags(fs); !reflect.DeepEqual(got, want) {
		t.Errorf("sharedFlags = %q, want %q", got, want)
	}
}

func TestDescribe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "code", "shop")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	// Programs report the real path of their folder.
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		real:                          "node",
		filepath.Join(real, "api"):    "node in api",
		filepath.Join(home, "blog"):   "node in ~/blog",
		filepath.FromSlash("/srv/up"): "node in /srv/up",
	} {
		if got := describe(cwd, localapp.Listener{Program: "node", Dir: dir}); got != want {
			t.Errorf("describe(%s) = %q, want %q", dir, got, want)
		}
	}
}

func TestNoApp(t *testing.T) {
	dir := t.TempDir()
	if msg := (opener{cwd: dir}).noApp().Error(); !strings.Contains(msg, " run <command>") || strings.Contains(msg, "--sample") {
		t.Errorf("an agent in an empty folder reads\n%s", msg)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"next dev"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if msg := (opener{cwd: dir, asks: true}).noApp().Error(); strings.Contains(msg, "<command>") || !strings.Contains(msg, " open --sample") {
		t.Errorf("someone at a terminal in a project reads\n%s", msg)
	}
}
