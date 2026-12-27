package localapp

import (
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Linux has all of this in /proc, also in containers without lsof or ps.

type socket struct {
	host string
	port int
}

func listeners() []Listener {
	open := map[string]socket{}
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, _ := os.ReadFile(file)
		readSockets(string(b), open)
	}
	if len(open) == 0 {
		return nil
	}
	var ls []Listener
	for _, pid := range pids() {
		dir := "/proc/" + strconv.Itoa(pid)
		fds, err := os.ReadDir(dir + "/fd")
		if err != nil {
			continue // someone else's
		}
		name, _ := os.ReadFile(dir + "/comm")
		for _, fd := range fds {
			link, _ := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			inode, isSocket := strings.CutPrefix(link, "socket:[")
			if !isSocket {
				continue
			}
			if s, ok := open[strings.TrimSuffix(inode, "]")]; ok {
				ls = append(ls, Listener{PID: pid, Program: strings.TrimSpace(string(name)), Port: s.port, Host: s.host})
			}
		}
	}
	return merge(ls)
}

// readSockets adds the listening sockets in a /proc/net/tcp table, by inode.
func readSockets(table string, open map[string]socket) {
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 10 || f[3] != "0A" { // 0A is LISTEN
			continue
		}
		addr, port, _ := strings.Cut(f[1], ":")
		n, err := strconv.ParseUint(port, 16, 16)
		if err != nil {
			continue
		}
		if host, ok := loopbackHost(parseHexIP(addr)); ok {
			open[f[9]] = socket{host: host, port: int(n)}
		}
	}
}

// parseHexIP reads an address the kernel printed as 32-bit words in the
// computer's own byte order, which is little endian everywhere we run.
func parseHexIP(s string) net.IP {
	b, err := hex.DecodeString(s)
	if err != nil || len(b)%4 != 0 {
		return nil
	}
	for word := range slices.Chunk(b, 4) {
		slices.Reverse(word)
	}
	return net.IP(b)
}

func withDirs(ls []Listener) []Listener {
	for i := range ls {
		ls[i].Dir, _ = os.Readlink("/proc/" + strconv.Itoa(ls[i].PID) + "/cwd")
	}
	return ls
}

func commandOf(pid int) string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return strings.ReplaceAll(string(b), "\x00", " ")
}

func pids() []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func processes() map[int]process {
	all := map[int]process{}
	for _, pid := range pids() {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			continue
		}
		// The name is in parentheses and may hold spaces, or parentheses.
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		if len(f) < 3 {
			continue
		}
		var p process
		p.parent, _ = strconv.Atoi(f[1])
		p.group, _ = strconv.Atoi(f[2])
		all[pid] = p
	}
	return all
}
