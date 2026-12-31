package localapp

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// serve answers on address with a status and type, and returns the port.
func serve(t *testing.T, address string, status int, contentType string, body ...string) int {
	t.Helper()
	text := strings.Join(append(body, "hi"), " ")
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Skipf("can't listen on %s: %v", address, err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	})}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

func ports(ls []Listener) []int {
	out := make([]int, len(ls))
	for i, l := range ls {
		out[i] = l.Port
	}
	return out
}

func TestStartedBy(t *testing.T) {
	four := serve(t, "127.0.0.1:0", 200, "text/html")
	six := serve(t, "[::1]:0", 200, "text/html")
	every := serve(t, ":0", 200, "text/html")
	// Two apps can share a port when each takes one of the addresses.
	shared := serve(t, "[::1]:"+strconv.Itoa(four), 200, "text/html")

	hosts := map[int]string{}
	for _, l := range StartedBy(os.Getpid()) {
		hosts[l.Port] = l.Host
	}
	for port, want := range map[int]string{six: ipv6, every: "", shared: ""} {
		if got, ok := hosts[port]; !ok || got != want {
			t.Errorf("port %d: found %v on %q, want it on %q", port, ok, got, want)
		}
	}
	if got := StartedBy(os.Getppid()); !slices.ContainsFunc(got, func(l Listener) bool { return l.Port == six }) {
		t.Error("the parent's tree doesn't include this process")
	}
}

func TestNear(t *testing.T) {
	root := realPath(t.TempDir())
	project := filepath.Join(root, "shop")
	web, api := filepath.Join(project, "apps", "web"), filepath.Join(project, "apps", "api")
	other := filepath.Join(root, "blog")
	nested := filepath.Join(project, ".worktrees", "fix")
	for _, dir := range []string{filepath.Join(project, ".git"), filepath.Join(web, "src"), api, filepath.Join(other, ".git"), nested} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(nested, ".git"), []byte("gitdir: elsewhere"), 0o644); err != nil {
		t.Fatal(err)
	}
	port := serve(t, "127.0.0.1:0", 200, "text/html")
	isHere := func(ls []Listener) bool { return slices.Contains(ports(ls), port) }

	// The app is this process, so it moves with us.
	for _, tc := range []struct {
		app, ask   string
		here, rest bool
	}{
		{project, project, true, false},
		{web, project, true, false},
		{web, filepath.Join(web, "src"), true, false},
		{project, web, true, false},
		{api, web, false, true},
		{other, project, false, false},
		{nested, project, false, false},
		{nested, nested, true, false},
	} {
		t.Chdir(tc.app)
		here, rest := Near(tc.ask)
		if isHere(here) != tc.here || isHere(rest) != tc.rest {
			t.Errorf("app in %s, asked from %s: here %v, rest %v", tc.app, tc.ask, isHere(here), isHere(rest))
		}
	}
}

func TestIsInstalled(t *testing.T) {
	for dir, want := range map[string]bool{
		"/":                             true,
		"/usr/local/lib/grafana":        true,
		"/opt/homebrew/var/www":         true,
		"/home/ada/.openclaw":           true,
		"/home/ada/Library/Caches/tool": true,
		"/home/ada":                     false,
		"/home/ada/shop/apps/web":       false,
		"/Volumes/Disk/code/shop":       false,
		"/workspace":                    false,
	} {
		if got := isInstalled(dir); got != want {
			t.Errorf("%s: got %v", dir, got)
		}
	}
}

func TestEverywhereHasWorktrees(t *testing.T) {
	// /tmp, because a Mac's folder for temporary files is in /var.
	root, err := os.MkdirTemp("/tmp", "beamd")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	worktree, tool := filepath.Join(root, ".worktrees", "fix"), filepath.Join(root, ".tool")
	for _, dir := range []string{filepath.Join(worktree, ".git"), tool} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	port := serve(t, "127.0.0.1:0", 200, "text/html")
	// The app is this process, so it moves with us.
	for dir, want := range map[string]bool{worktree: true, tool: false} {
		t.Chdir(dir)
		if got := slices.Contains(ports(Everywhere()), port); got != want {
			t.Errorf("app in %s: listed %v", dir, got)
		}
	}
}

func TestWebsites(t *testing.T) {
	at := func(port int) Listener { return Listener{Port: port, Host: ipv4} }
	page := at(serve(t, "127.0.0.1:0", 200, "text/html; charset=utf-8"))
	moved := at(serve(t, "127.0.0.1:0", 307, ""))
	api := at(serve(t, "127.0.0.1:0", 200, "application/json"))
	missing := at(serve(t, "127.0.0.1:0", 404, "text/html"))
	debugger := at(serve(t, "127.0.0.1:0", 400, "text/html", "WebSockets request was expected"))
	https := at(serve(t, "127.0.0.1:0", 400, "text/html", "The plain HTTP request was sent to HTTPS port"))
	django := at(serve(t, "127.0.0.1:0", 400, "text/html", "DisallowedHost at /"))
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = silent.Close()
	gone := at(silent.Addr().(*net.TCPAddr).Port)

	for name, tc := range map[string]struct {
		in, want []Listener
		pages    bool
	}{
		"a page beats an API":         {[]Listener{api, page, missing, debugger}, []Listener{page}, true},
		"a redirect is a page":        {[]Listener{moved, api}, []Listener{moved}, true},
		"a missing page beats an API": {[]Listener{api, missing}, []Listener{missing}, false},
		"an API alone":                {[]Listener{debugger, api, gone}, []Listener{api}, false},
		"nothing":                     {[]Listener{debugger, https, gone}, nil, false},
		"an unknown host":             {[]Listener{debugger, django}, []Listener{django}, false},
		"two pages":                   {[]Listener{page, moved}, []Listener{page, moved}, true},
	} {
		got, pages := Websites(context.Background(), tc.in)
		if !slices.Equal(got, tc.want) || pages != tc.pages {
			t.Errorf("%s: got %v %v, want %v %v", name, got, pages, tc.want, tc.pages)
		}
	}
}

func TestName(t *testing.T) {
	if got := (Listener{PID: os.Getpid()}).Name(); got != filepath.Base(os.Args[0]) {
		t.Errorf("this program is called %q", got)
	}
	if got := (Listener{PID: -1, Program: "node"}).Name(); got != "node" {
		t.Errorf("a program that's gone is called %q", got)
	}
}

func TestDropHelpers(t *testing.T) {
	worker := Listener{Program: "workerd", Port: 8787}
	inside := Listener{Program: "workerd", Port: 60798}
	api := Listener{Program: "node", Port: 60799}
	if got := dropHelpers([]Listener{worker, inside, api}); !slices.Equal(got, []Listener{worker, api}) {
		t.Errorf("got %v", got)
	}
}
