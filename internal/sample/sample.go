// Package sample is a small page for trying a link without an app of your own.
package sample

import (
	_ "embed"
	"net"
	"net/http"
	"strings"
)

//go:embed page.html
var page string

// Serve starts the page on a free port of this computer and returns the port.
// command is how the page says to open a link to an app. It runs until the
// process ends.
func Serve(command string) (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	go func() { _ = http.Serve(ln, handler(command)) }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func handler(command string) http.Handler {
	html := strings.ReplaceAll(page, "{{command}}", command)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(html))
	})
	// The wave is only the visit: the terminal shows it like any other.
	mux.HandleFunc("POST /wave", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
