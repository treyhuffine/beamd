package auth

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemoryStore(t *testing.T) {
	s := NewMemoryStore(map[string]string{"T1": "turing", "T2": "hopper"})
	// No requested scope → the token's slug.
	if got, err := s.Resolve(t.Context(), "T1", ""); err != nil || got.Slug != "turing" {
		t.Errorf("Resolve(T1, \"\") = (%+v, %v)", got, err)
	}
	// A matching requested scope is allowed.
	if got, err := s.Resolve(t.Context(), "T1", "turing"); err != nil || got.Slug != "turing" {
		t.Errorf("Resolve(T1, turing) = (%+v, %v)", got, err)
	}
	// A different requested scope is rejected (single-scope credential).
	if _, err := s.Resolve(t.Context(), "T1", "hopper"); err == nil {
		t.Error("Resolve(T1, hopper) should reject — token can't act in another scope")
	}
	if _, err := s.Resolve(t.Context(), "nope", ""); err == nil {
		t.Error("Resolve(nope) should fail")
	}
}

func TestFileStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tokens.json")
	body := `{"T1":"turing","T2":"hopper"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := NewFileStore(path)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	if got, err := s.Resolve(t.Context(), "T2", ""); err != nil || got.Slug != "hopper" {
		t.Errorf("Resolve(T2) = (%+v, %v)", got, err)
	}
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(path, []byte(`{"T":"s"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open("file:" + path)
	if err != nil {
		t.Fatalf("Open file: %v", err)
	}
	if got, _ := s.Resolve(t.Context(), "T", ""); got.Slug != "s" {
		t.Errorf("got %+v", got)
	}

	if _, err := Open("memory:"); err != nil {
		t.Errorf("Open memory: %v", err)
	}

	if _, err := Open("postgres://..."); err == nil {
		t.Error("unsupported spec should error")
	}
}
