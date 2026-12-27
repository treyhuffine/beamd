package client

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func visitOf(t *testing.T, request, response string, wrap func(io.Reader) io.Reader) (got []Visit) {
	t.Helper()
	w := newWatcher("web", func(v Visit) { got = append(got, v) })
	var app, visitor bytes.Buffer
	if err := w.copyRequest(&app, wrap(strings.NewReader(request))); err != nil {
		t.Fatal(err)
	}
	if err := w.copyResponse(&visitor, wrap(strings.NewReader(response))); err != nil {
		t.Fatal(err)
	}
	if app.String() != request || visitor.String() != response {
		t.Fatalf("the traffic changed on the way:\n%q\n%q", app.String(), visitor.String())
	}
	return got
}

func TestVisits(t *testing.T) {
	long := strings.Repeat("x", 3*maxHead)
	for name, tc := range map[string]struct {
		request, response string
		want              string // method, path and status, "" for none
	}{
		"page":               {"GET /shop?token=secret HTTP/1.1\r\nHost: a\r\nSec-Fetch-Dest: document\r\n\r\n", "HTTP/1.1 200 OK\r\n\r\n" + long, "GET /shop 200"},
		"webhook":            {"POST /hook HTTP/1.1\r\nHost: a\r\nContent-Length: 2\r\n\r\nhi" + long, "HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n", "POST /hook 201"},
		"part of a page":     {"GET /app.js HTTP/1.1\r\nHost: a\r\nSec-Fetch-Dest: script\r\n\r\n", "HTTP/1.1 200 OK\r\n\r\n", ""},
		"missing part":       {"GET /app.js HTTP/1.1\r\nHost: a\r\nSec-Fetch-Dest: script\r\n\r\n", "HTTP/1.1 404 Not Found\r\n\r\n", "GET /app.js 404"},
		"early hints":        {"GET / HTTP/1.1\r\nHost: a\r\n\r\n", "HTTP/1.1 103 Early Hints\r\nLink: <a>\r\n\r\nHTTP/1.1 200 OK\r\n\r\n", "GET / 200"},
		"websocket":          {"GET /live HTTP/1.1\r\nHost: a\r\nUpgrade: websocket\r\n\r\n", "HTTP/1.1 101 Switching Protocols\r\n\r\n\x81\x01a", "WS /live 101"},
		"not http":           {"hello", "world", ""},
		"endless headers":    {"GET / HTTP/1.1\r\nA: " + long, "HTTP/1.1 200 OK\r\n\r\n", ""},
		"control characters": {"GET /\x1b[31m HTTP/1.1\r\nHost: a\r\n\r\n", "HTTP/1.1 200 OK\r\n\r\n", ""},
	} {
		for kind, wrap := range map[string]func(io.Reader) io.Reader{
			"at once": func(r io.Reader) io.Reader { return r },
			"in bits": iotest.OneByteReader,
		} {
			t.Run(name+" "+kind, func(t *testing.T) {
				got := ""
				for _, v := range visitOf(t, tc.request, tc.response, wrap) {
					got += v.Method + " " + v.Path + " " + statusText(v.Status)
				}
				if got != tc.want {
					t.Errorf("got %q, want %q", got, tc.want)
				}
			})
		}
	}
}

func statusText(n int) string {
	return string([]byte{byte('0' + n/100), byte('0' + n/10%10), byte('0' + n%10)})
}
