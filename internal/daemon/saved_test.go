package daemon

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSavedTunnelsWithoutAnAgent(t *testing.T) {
	ctx := context.Background()
	socket := filepath.Join(t.TempDir(), "agents", "acme.sock")
	if s, err := LoadSaved(socket); s != nil || err != nil {
		t.Fatalf("nothing saved: got %v, %v", s, err)
	}

	want := &Saved{Scope: "", Slug: "acme", Tunnels: []SavedTunnel{
		{Name: "api", Port: 4000, URL: "https://api-acme.beamd.test"},
		{Name: "web", Port: 3000, URL: "https://web-acme.beamd.test"},
	}}
	if err := want.Save(socket); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadSaved(socket); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if info, err := os.Stat(savedPath(socket)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", info, err)
	}

	// They are listed as offline, and closing one is remembered.
	items, err := ListAll(ctx, socket)
	if err != nil || len(items) != 2 || items[0].Healthy || items[0].URL != want.Tunnels[0].URL {
		t.Fatalf("list = %+v, %v", items, err)
	}
	if removed, err := CloseAny(ctx, socket, "nope", "", ""); removed || err != nil {
		t.Fatalf("closing an unknown name: %v, %v", removed, err)
	}
	if removed, err := CloseAny(ctx, socket, "api", "", ""); !removed || err != nil {
		t.Fatalf("closing api: %v, %v", removed, err)
	}
	if s, err := LoadSaved(socket); err != nil || s.Names() != "web" {
		t.Fatalf("after closing api: %+v, %v", s, err)
	}
	if removed, err := CloseAny(ctx, socket, "web", "", ""); !removed || err != nil {
		t.Fatalf("closing web: %v, %v", removed, err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(socket)); len(entries) != 0 {
		t.Fatalf("closing the last one left %v", entries)
	}
}

func TestSavedInScope(t *testing.T) {
	s := &Saved{Scope: "", Slug: "acme"}
	for scope, want := range map[string]bool{"": true, "acme": true, "initech": false} {
		if got := s.InScope(scope); got != want {
			t.Errorf("InScope(%q) = %v", scope, got)
		}
	}
}
