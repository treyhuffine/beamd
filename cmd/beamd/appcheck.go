package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/localapp"
)

// A link can be live and still show an error, and the two usual reasons are
// invisible from the terminal: nothing listens on the port, or a dev server
// refuses names it doesn't know. checkApp asks the app the way a visitor would
// and returns what to tell the user, "" when the app is fine or just slow.
func checkApp(app localapp.Listener, host string) string {
	conn, err := client.DialAppAt(time.Second, app.Host, app.Port)
	if err != nil {
		return fmt.Sprintf("nothing is answering on port %d yet. The link works as soon as your app runs there.", app.Port)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	req, err := http.NewRequest(http.MethodGet, "http://"+host+"/", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "beamd/"+Version)
	req.Close = true
	if err := req.Write(conn); err != nil {
		return ""
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusForbidden {
		return ""
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if !refusesHost(string(body)) {
		return ""
	}
	return fmt.Sprintf(`your dev server refuses visitors from %s. Stop both and let Beamd start it with the right settings:

  %s run`, host, self())
}

// refusesHost recognizes the pages Vite and webpack answer an unknown name with.
func refusesHost(body string) bool {
	return strings.Contains(body, "Blocked request. This host") || strings.Contains(body, "Invalid Host header")
}

func reportApp(problem string) {
	if problem != "" {
		fmt.Fprintln(os.Stderr, "\nbeamd: "+problem)
	}
}

func hostOf(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return u.Host
}
