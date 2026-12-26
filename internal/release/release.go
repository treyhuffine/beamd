// Package release finds the published versions of beamd and downloads them. The
// edge uses it to know which version to tell clients about, and `beamd upgrade`
// to get one.
package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// Page is where versions are published. One shows up there once everything that
// belongs to it is, npm packages included.
const Page = "https://github.com/treyhuffine/beamd/releases"

const maxDownload = 100 << 20

// parse reads a published version, such as 0.0.16. Builds from source and
// prereleases have other names and aren't ones.
func parse(v string) (n [3]int, ok bool) {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return n, false
	}
	for i, p := range parts {
		x, err := strconv.ParseUint(p, 10, 31)
		if err != nil || strconv.FormatUint(x, 10) != p {
			return n, false
		}
		n[i] = int(x)
	}
	return n, true
}

// Valid reports whether v is the name of a published version.
func Valid(v string) bool {
	_, ok := parse(v)
	return ok
}

// Newer reports whether a came out after b. It is false unless both are
// published versions.
func Newer(a, b string) bool {
	x, okA := parse(a)
	y, okB := parse(b)
	if !okA || !okB {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

// Latest returns the newest version on a releases page. It reads where
// <page>/latest leads, which unlike GitHub's API has no hourly limit.
func Latest(ctx context.Context, page string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, page+"/latest", nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	version := strings.TrimPrefix(path.Base(resp.Header.Get("Location")), "v")
	if !Valid(version) {
		return "", fmt.Errorf("%s/latest doesn't lead to a version (%s)", page, resp.Status)
	}
	return version, nil
}

// Binary downloads the beamd program of a version, and checks it against the
// checksums published with it.
func Binary(ctx context.Context, page, version, goos, goarch string) ([]byte, error) {
	dir := page + "/download/v" + version + "/"
	name := fmt.Sprintf("beamd_%s_%s_%s.tar.gz", version, goos, goarch)
	sums, err := get(ctx, dir+"checksums.txt")
	if err != nil {
		return nil, err
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == name {
			want = f[0]
		}
	}
	if want == "" {
		return nil, fmt.Errorf("version %s has no build for %s/%s", version, goos, goarch)
	}
	archive, err := get(ctx, dir+name)
	if err != nil {
		return nil, err
	}
	if got := sha256.Sum256(archive); hex.EncodeToString(got[:]) != want {
		return nil, fmt.Errorf("%s doesn't match its published checksum", name)
	}
	return unpack(archive)
}

func get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxDownload))
}

func unpack(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the archive has no beamd program in it")
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == "beamd" {
			return io.ReadAll(io.LimitReader(tr, maxDownload))
		}
	}
}
