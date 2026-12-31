package sample

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestServe(t *testing.T) {
	port, err := Serve("npx @beamd/cli open")
	if err != nil {
		t.Fatal(err)
	}
	at := fmt.Sprintf("http://127.0.0.1:%d", port)

	resp, err := http.Get(at + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if html := string(body); resp.StatusCode != 200 || !strings.Contains(html, "npx @beamd/cli open</code>") || strings.Contains(html, "{{") {
		t.Errorf("status %d, page %s", resp.StatusCode, html)
	}

	wave, err := http.Post(at+"/wave", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = wave.Body.Close()
	if wave.StatusCode != http.StatusNoContent {
		t.Errorf("a wave got status %d", wave.StatusCode)
	}
}
