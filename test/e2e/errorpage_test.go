package e2e

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

// A person who opens a link with no app behind it gets a page they can read. A
// program keeps the answer it always got.
func TestErrorPages(t *testing.T) {
	_, edgeAddr := startEdge(t, map[string]string{"T1": "turing"})
	c := connectClient(t, edgeAddr, "T1")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unused := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if _, err := c.Register("web", unused); err != nil {
		t.Fatal(err)
	}

	const browser = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	cases := []struct {
		name, host, method, accept string
		status                     int
		want, wantType             string
	}{
		{"app off, browser", "web", "GET", browser, 502, "isn&#39;t answering", "text/html; charset=utf-8"},
		{"app off, program", "web", "GET", "*/*", 502, `{"error":"bad gateway"}`, "application/json"},
		{"app off, form post", "web", "POST", browser, 502, `{"error":"bad gateway"}`, "application/json"},
		{"link closed, browser", "gone", "GET", browser, 404, "Nothing is open at this link", "text/html; charset=utf-8"},
		{"link closed, program", "gone", "GET", "", 404, "no route for host", "text/plain; charset=utf-8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := tc.host + ".turing." + testBaseDomain
			req, err := http.NewRequest(tc.method, "https://"+host+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			resp, err := publicHTTPSClient(edgeAddr, host).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.status || resp.Header.Get("Content-Type") != tc.wantType || !strings.Contains(string(body), tc.want) {
				t.Errorf("got %d %s\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
			}
		})
	}
}
