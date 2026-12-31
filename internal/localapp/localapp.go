// Package localapp finds the apps running on this computer: which ports they
// listen on, which command started them and which folder they run in.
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
	"sync"
	"time"
)

// Loopback addresses. Two apps can share a port number by taking one each, which
// is why a Listener says where it answers.
const (
	ipv4 = "127.0.0.1"
	ipv6 = "::1"
)

// Listener is a program waiting for connections on a local port.
type Listener struct {
	PID     int
	Program string
	Port    int
	Host    string // the one loopback address it answers on, "" when it's both
	Dir     string // the folder it runs in, "" when that's unknown
}

// process is what the operating system says about one running program.
type process struct {
	parent, group int
}

// StartedBy returns what listens in the process pid, in everything it started
// and in its process group, by port.
func StartedBy(pid int) []Listener {
	tree := Tree(pid)
	return slices.DeleteFunc(listeners(), func(l Listener) bool { return !tree[l.PID] })
}

// Tree is pid, everything it started and its process group.
func Tree(pid int) map[int]bool {
	all := processes()
	tree := map[int]bool{pid: true}
	for grew := true; grew; {
		grew = false
		for id, p := range all {
			if !tree[id] && (tree[p.parent] || p.group == pid) {
				tree[id] = true
				grew = true
			}
		}
	}
	return tree
}

// Name is what someone would call the program: "vite" for a JavaScript file that
// node runs, and otherwise the program itself.
func (l Listener) Name() string {
	args := strings.Fields(commandOf(l.PID))
	if len(args) == 0 {
		return l.Program
	}
	name := filepath.Base(args[0])
	if len(args) > 1 && slices.Contains([]string{"node", "bun", "deno", "python", "python3", "ruby"}, name) && !strings.HasPrefix(args[1], "-") {
		name = filepath.Base(args[1])
	}
	return name
}

// databases are left alone: a request in the wrong language ends up in their
// logs as an attack, and nobody opens a link to one by accident.
var databases = []string{"postgres", "mysqld", "mariadbd", "mongod", "redis-server", "valkey-server", "memcached"}

// Near returns what runs in the project around dir. The first list is for dir
// itself and the folders inside it, or else for the ones it's in, so that it works
// from a project's source folder too. rest is everything else in the same git
// repository.
func Near(dir string) (here, rest []Listener) {
	dir = realPath(dir)
	top := gitTop(dir)
	if top == "" && isShared(dir) {
		return nil, nil
	}
	var above []Listener
	for _, l := range apps() {
		d := realPath(l.Dir)
		switch {
		case gitTop(d) != top:
		case within(d, dir):
			here = append(here, l)
		case top != "" && within(dir, d):
			above = append(above, l)
		case top != "":
			rest = append(rest, l)
		}
	}
	if len(here) == 0 {
		return above, rest
	}
	return here, append(rest, above...)
}

// Everywhere returns what runs in someone's own folders, anywhere on this computer.
func Everywhere() []Listener {
	return slices.DeleteFunc(apps(), func(l Listener) bool { return isInstalled(realPath(l.Dir)) })
}

// programDirs is where a computer keeps installed programs and their data. The
// desktop's own programs run from the top of the disk.
var programDirs = []string{"/usr", "/opt", "/var", "/private/var", "/etc", "/snap", "/nix", "/Applications", "/Library", "/System"}

// isInstalled reports whether dir belongs to an installed program and not to
// something its owner is working on. A checkout is theirs: worktrees are often in a
// hidden folder.
func isInstalled(dir string) bool {
	if dir == "/" || slices.ContainsFunc(programDirs, func(top string) bool { return within(dir, top) }) {
		return true
	}
	return gitTop(dir) == "" && (strings.Contains(dir, "/.") || strings.Contains(dir, "/Library/"))
}

// apps is everything that listens and may be someone's app.
func apps() []Listener {
	return slices.DeleteFunc(withDirs(listeners()), func(l Listener) bool {
		return l.Dir == "" || l.Program == "beamd" || slices.Contains(databases, l.Program)
	})
}

// HostOf is the loopback address of the app on port, when two apps have the port
// and one of them runs from the project around dir. It's "" otherwise.
func HostOf(port int, dir string) string {
	for _, host := range []string{ipv4, ipv6} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), time.Second)
		if err != nil {
			return "" // the other address is the only one there is
		}
		_ = conn.Close()
	}
	if both := slices.DeleteFunc(listeners(), func(l Listener) bool { return l.Port != port }); len(both) < 2 {
		return ""
	}
	here, _ := Near(dir)
	if i := slices.IndexFunc(here, func(l Listener) bool { return l.Port == port }); i >= 0 {
		return here[i].Host
	}
	return ""
}

// gitTop is the top folder of the checkout around dir, or "" outside one. A
// repository of the whole home folder is someone's settings, not a project.
func gitTop(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil && !isShared(dir) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// isShared reports whether dir holds unrelated things: the home folder, the
// folder for temporary files or the whole disk.
func isShared(dir string) bool {
	home, _ := os.UserHomeDir()
	for _, other := range []string{home, os.TempDir(), "/tmp", "/"} {
		if other != "" && dir == realPath(other) {
			return true
		}
	}
	return false
}

func within(dir, parent string) bool {
	return dir == parent || strings.HasPrefix(dir, strings.TrimSuffix(parent, "/")+"/")
}

func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// answer is how much an app looks like something to open in a browser.
type answer int

const (
	nothing   answer = iota // no web server, or one that a link can't use
	other                   // a web server without pages, like an API
	errorPage               // a page that says something is wrong or missing
	page
)

// ask requests the front page of an app the way a browser does.
func ask(ctx context.Context, l Listener) answer {
	host := l.Host
	if host == "" {
		host = ipv4
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableKeepAlives: true},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, strconv.Itoa(l.Port))+"/", nil)
	if err != nil {
		return nothing
	}
	req.Host = "localhost:" + strconv.Itoa(l.Port)
	req.Header.Set("Accept", "text/html,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return nothing
	}
	defer func() { _ = resp.Body.Close() }()
	html := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html")
	switch code := resp.StatusCode; {
	case code == http.StatusBadRequest && refusesUs(resp.Body):
		return nothing
	case code >= 300 && code < 400, html && code < 300:
		return page
	case html:
		return errorPage
	}
	return other
}

// refusesUs recognizes servers that aren't for a plain request: Node's debugger and
// ones that only speak HTTPS. Django has the same status for a host it doesn't know,
// and its link can still work.
func refusesUs(body io.Reader) bool {
	b, _ := io.ReadAll(io.LimitReader(body, 4096))
	return strings.Contains(string(b), "WebSockets request was expected") || strings.Contains(string(b), "HTTPS")
}

// Websites returns the listeners that answer most like a website, by port, and
// whether those are pages. It's empty when none of them is a web server.
func Websites(ctx context.Context, ls []Listener) (best []Listener, pages bool) {
	answers := make([]answer, len(ls))
	var wg sync.WaitGroup
	for i, l := range ls {
		wg.Go(func() { answers[i] = ask(ctx, l) })
	}
	wg.Wait()
	top := slices.Max(append(answers, nothing))
	if top == nothing {
		return nil, false
	}
	for i, l := range ls {
		if answers[i] == top {
			best = append(best, l)
		}
	}
	return dropHelpers(best), top == page
}

// RandomPort reports whether the port is one that an operating system hands out
// when a program doesn't care which one it gets.
func (l Listener) RandomPort() bool { return l.Port >= 32768 }

// dropHelpers leaves out the ports a dev server opened for itself. Cloudflare's
// serves the same page on the port it announces and on a random one.
func dropHelpers(ls []Listener) []Listener {
	return slices.DeleteFunc(slices.Clone(ls), func(l Listener) bool {
		return l.RandomPort() && slices.ContainsFunc(ls, func(o Listener) bool {
			return !o.RandomPort() && o.Program == l.Program && o.Dir == l.Dir
		})
	})
}

// merge turns one entry per socket into one per program and port, by port.
func merge(ls []Listener) []Listener {
	type key struct{ pid, port int }
	at := map[key]int{}
	var out []Listener
	for _, l := range ls {
		k := key{l.PID, l.Port}
		if i, ok := at[k]; ok {
			if out[i].Host != l.Host {
				out[i].Host = ""
			}
			continue
		}
		at[k] = len(out)
		out = append(out, l)
	}
	slices.SortStableFunc(out, func(a, b Listener) int { return a.Port - b.Port })
	return out
}

// loopbackHost says how to reach an address someone listens on, and whether this
// computer can reach it on a loopback address at all.
func loopbackHost(ip net.IP) (host string, ok bool) {
	switch {
	case ip == nil || ip.IsUnspecified():
		return "", true
	case ip.Equal(net.ParseIP(ipv4)):
		return ipv4, true
	case ip.Equal(net.IPv6loopback):
		return ipv6, true
	}
	return "", false
}

// lookupTime bounds how long asking the operating system may take.
const lookupTime = 5 * time.Second
