package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.0.16", "0.0.15", true},
		{"0.0.15", "0.0.15", false},
		{"0.0.9", "0.0.15", false},
		{"0.1.0", "0.0.99", true},
		{"1.0.0", "0.9.9", true},
		{"0.0.16", "dev", false},
		{"0.0.16", "65ab906", false},
		{"0.0.16-next", "0.0.15", false},
		{"v0.0.16", "0.0.15", false},
		{"0.0.016", "0.0.15", false},
		{"0.0.16\x1b[2J", "0.0.15", false},
		{"", "0.0.15", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// published serves a releases page with one version.
func published(t *testing.T, version, program, sum string) string {
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{"README.md": "read me", "beamd": program} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	if sum == "" {
		sum = fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
	}
	name := "beamd_" + version + "_linux_arm64.tar.gz"
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v"+version, http.StatusFound)
	})
	mux.HandleFunc("/releases/download/v"+version+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s  %s\n", sum, name)
	})
	mux.HandleFunc("/releases/download/v"+version+"/"+name, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive.Bytes())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/releases"
}

func TestLatestAndBinary(t *testing.T) {
	page := published(t, "0.0.16", "the program", "")
	if v, err := Latest(context.Background(), page); err != nil || v != "0.0.16" {
		t.Fatalf("Latest = %q, %v", v, err)
	}
	got, err := Binary(context.Background(), page, "0.0.16", "linux", "arm64")
	if err != nil || string(got) != "the program" {
		t.Fatalf("Binary = %q, %v", got, err)
	}
	if _, err := Binary(context.Background(), page, "0.0.16", "plan9", "arm64"); err == nil || !strings.Contains(err.Error(), "no build for plan9/arm64") {
		t.Fatalf("Binary for a platform without a build: %v", err)
	}
}

func TestBinaryWithTheWrongChecksum(t *testing.T) {
	page := published(t, "0.0.16", "tampered", strings.Repeat("0", 64))
	if _, err := Binary(context.Background(), page, "0.0.16", "linux", "arm64"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("Binary = %v, want a checksum error", err)
	}
}

func TestLatestWithoutARelease(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if v, err := Latest(context.Background(), srv.URL); err == nil {
		t.Fatalf("Latest = %q, want an error", v)
	}
}
