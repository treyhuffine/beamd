//go:build !linux

package localapp

import (
	"context"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// macOS has no files to read this from, but it always has lsof and ps.

func output(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), lookupTime)
	defer cancel()
	// lsof reports failure when it found nothing for one of its filters.
	out, _ := exec.CommandContext(ctx, name, args...).Output()
	return string(out)
}

func listeners() []Listener {
	return parseListeners(output("/usr/sbin/lsof", "-nP", "-a", "-u", strconv.Itoa(os.Getuid()), "-iTCP", "-sTCP:LISTEN", "-Fpcn"))
}

func parseListeners(out string) []Listener {
	var ls []Listener
	var l Listener
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		switch value := line[1:]; line[0] {
		case 'p':
			l = Listener{}
			l.PID, _ = strconv.Atoi(value)
		case 'c':
			l.Program = value
		case 'n':
			addr, port, err := net.SplitHostPort(value)
			if err != nil {
				continue
			}
			var ok bool
			if l.Host, ok = loopbackHost(net.ParseIP(addr)); !ok {
				continue
			}
			if l.Port, err = strconv.Atoi(port); err == nil {
				ls = append(ls, l)
			}
		}
	}
	return merge(ls)
}

func withDirs(ls []Listener) []Listener {
	if len(ls) == 0 {
		return nil
	}
	pids := make([]string, len(ls))
	for i, l := range ls {
		pids[i] = strconv.Itoa(l.PID)
	}
	dirs := parseDirs(output("/usr/sbin/lsof", "-a", "-d", "cwd", "-p", strings.Join(pids, ","), "-Fpn"))
	for i := range ls {
		ls[i].Dir = dirs[ls[i].PID]
	}
	return ls
}

func parseDirs(out string) map[int]string {
	dirs := map[int]string{}
	pid := 0
	for line := range strings.Lines(out) {
		switch line = strings.TrimRight(line, "\n"); {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n/"):
			dirs[pid] = line[1:]
		}
	}
	return dirs
}

func commandOf(pid int) string {
	return output("/bin/ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid))
}

func processes() map[int]process {
	all := map[int]process{}
	for line := range strings.Lines(output("/bin/ps", "-axo", "pid=,ppid=,pgid=")) {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		var p process
		p.parent, _ = strconv.Atoi(f[1])
		p.group, _ = strconv.Atoi(f[2])
		all[pid] = p
	}
	return all
}
